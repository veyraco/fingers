package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

func movedTo(pool, family string) fake.Answer {
	return fake.Answer{Refuse: port.ErrRouteMoved{Pool: &port.PoolRecord{Pool: pool, Family: family, Window: 100_000, MaxOutput: 4_000}}}
}

// built names, for every step, its model, the family it was built in and the pool it says it was built for.
func (r *rig) built() string {
	var out []string
	for _, q := range r.script.Requests() {
		out = append(out, q.Conn.Model+"/"+q.Family+"/"+q.Pool)
	}
	return strings.Join(out, " ")
}

// A route that moved with a pool record keeps the pair of the manifest and builds for the family of the new pool.
// The reasoning of the other family does not go with it.
func TestRouteMovedBuildsForTheNewPool(t *testing.T) {
	play(t, 2, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil, fake.ModelAnthropic(), fake.ModelOpenAI())
		first := r.says("look>a")
		first.Parts = append([]fake.Part{fake.Thinking("a thought of the first family")}, first.Parts...)
		check(r.script.Add(first, r.says("look>b"), movedTo("pool-b", dialect.OpenAIChat), r.says("look>c"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			a, b := "large-1/"+dialect.AnthropicMessages+"/", "large-1/"+dialect.OpenAIChat+"/pool-b"
			if got, want := r.built(), strings.Join([]string{a, a, a, b, b}, " "); got != want {
				t.Fatalf("the steps were built as %s, want %s", got, want)
			}
			q := r.script.Requests()
			if !strings.Contains(sentBytes(q[2]), "a thought of the first family") {
				t.Errorf("the family that wrote the reasoning does not get it back")
			}
			if strings.Contains(sentBytes(q[3]), "a thought of the first family") {
				t.Errorf("the other family gets the reasoning")
			}
			if got, want := j.answerPools(), `"" "" "pool-b" "pool-b"`; got != want {
				t.Errorf("the journal names the pools %s of the answers, want %s", got, want)
			}
		}
	})
}

func sentBytes(q port.StepRequest) string {
	var out strings.Builder
	for _, section := range q.Content.Sections {
		for _, buffer := range section.Data {
			out.Write(buffer)
		}
	}
	return out.String()
}

// answerPools are the pools that the journal names for the answers, in their order.
func (j *job) answerPools() string {
	var out []string
	for _, e := range j.entries() {
		if e.Kind == journal.KindAnswer {
			out = append(out, strconv.Quote(must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Answer).GetPool()))
		}
	}
	return strings.Join(out, " ")
}

// failures records what the engine asks the hook about.
type failures struct {
	ContextControl
	met []string
}

func (f *failures) OnModelError(ctx context.Context, r ContextRun, err error, try int) (time.Duration, bool, error) {
	_, busy := errors.AsType[port.ErrBusy](err)
	f.met = append(f.met, fmt.Sprintf("%d:%t", try, busy))
	return f.ContextControl.OnModelError(ctx, r, err, try)
}

// The third time that one step is told that the route moved counts as a busy provider.
func TestThreeMovesAreBusy(t *testing.T) {
	play(t, 2, time.Minute, nil, func(r *rig) func() {
		hook := &failures{ContextControl: plainContext{random: rand.Reader}}
		r.add("a", 1, Hooks{Context: hook})
		j := r.place(nil, fake.ModelOpenAI(), fake.ModelAnthropic())
		check(r.script.Add(movedTo("pool-b", dialect.OpenAIChat), movedTo("pool-c", dialect.OpenAIChat),
			movedTo("pool-d", dialect.OpenAIChat), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			a := "small-1/" + dialect.OpenAIChat + "/"
			if got, want := r.built(), strings.Join([]string{a, a + "pool-b", a + "pool-c", a + "pool-d"}, " "); got != want {
				t.Errorf("the steps were built as %s, want %s", got, want)
			}
			if got := strings.Join(hook.met, " "); got != "3:true" {
				t.Errorf("the hook was asked %q, want only about the third, as busy", got)
			}
		}
	})
}

// A record of a family that the engine does not have is as good as none: the next model of the list.
func TestPoolOfAnUnknownFamily(t *testing.T) {
	play(t, 2, time.Minute, nil, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil, fake.ModelOpenAI(), fake.ModelAnthropic())
		check(r.script.Add(movedTo("pool-b", "a family of tomorrow"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.asked(); got != "small-1 large-1" {
				t.Errorf("the steps asked %s", got)
			}
		}
	})
}

// The records that the manifest came with build the first step of a run, and no round trip is needed to learn them.
func TestManifestPoolBuildsTheFirstStep(t *testing.T) {
	play(t, 2, time.Minute, nil, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		r.pools = []port.ManifestPool{{Model: fake.ModelOpenAI(), Pool: port.PoolRecord{
			Pool: "pool-a", Family: dialect.AnthropicMessages, Window: 100_000, MaxOutput: 4_000,
		}}}
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if got, want := r.built(), "small-1/"+dialect.AnthropicMessages+"/pool-a"; got != want {
				t.Errorf("the step was built as %s, want %s", got, want)
			}
		}
	})
}

// A copy remembers a bounded number of records, the oldest goes first, and the record of one organization serves no other.
func TestPoolsAreBoundedAndOfOneOrganization(t *testing.T) {
	var kept pools
	one, other := core.OrgID{1}, core.OrgID{2}
	name := func(n int) string { return "pool-" + strconv.Itoa(n) }
	for n := range poolsKept {
		kept.put(one, port.PoolRecord{Pool: name(n)})
	}
	kept.put(one, port.PoolRecord{Pool: name(0), Window: 7})
	if r, ok := kept.get(one, name(0)); !ok || r.Window != 7 {
		t.Errorf("a record that came again is %+v, %t", r, ok)
	}
	if _, ok := kept.get(other, name(0)); ok {
		t.Errorf("another organization is served the record")
	}
	kept.put(one, port.PoolRecord{Pool: name(poolsKept)})
	_, oldest := kept.get(one, name(0))
	_, second := kept.get(one, name(1))
	_, newest := kept.get(one, name(poolsKept))
	if oldest || !second || !newest || len(kept.kept) != poolsKept {
		t.Errorf("after one more: oldest %t, second %t, newest %t, %d records", oldest, second, newest, len(kept.kept))
	}
}

// A pool lowers the limits of the catalogue and never raises one, and adds no ability.
func TestInPool(t *testing.T) {
	catalogue := dialect.ModelRecord{
		Family: dialect.AnthropicMessages, Window: 200_000, MaxOutput: 8_000, CompactAt: 150_000,
		CacheMarks: true, DeferredTools: true, Lead: true,
	}
	smaller := inPool(catalogue, port.PoolRecord{Family: dialect.OpenAIChat, Window: 100_000, MaxOutput: 16_000, ImagesIn: true})
	want := dialect.ModelRecord{Family: dialect.OpenAIChat, Window: 100_000, MaxOutput: 8_000}
	if smaller != want {
		t.Errorf("in a pool of another family: %+v, want %+v", smaller, want)
	}
	same := inPool(catalogue, port.PoolRecord{Family: dialect.AnthropicMessages, Window: 400_000, MaxOutput: 4_000})
	want = catalogue
	want.MaxOutput = 4_000
	if same != want {
		t.Errorf("in a pool of the same family: %+v, want %+v", same, want)
	}
}

// A run that parked and is taken up by the same copy asks its next step in the pool of its last answer, and is not told a
// second time that the route moved.
func TestParkedRunGoesOnInItsPool(t *testing.T) {
	play(t, 2, 20*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil, fake.ModelOpenAI())
		check(r.script.Add(movedTo("pool-b", dialect.AnthropicMessages), r.says("setprice>a"), r.says(allDone)))
		r.when("park approval", time.Minute, func() {
			j.parked(core.ParkApproval)
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			b := "small-1/" + dialect.AnthropicMessages + "/pool-b"
			if got, want := r.built(), strings.Join([]string{"small-1/" + dialect.OpenAIChat + "/", b, b}, " "); got != want {
				t.Errorf("the steps were built as %s, want %s", got, want)
			}
		}
	})
}

// definitions is a catalogue with one answer for every pair.
type definitions struct {
	port.Definitions
	model string
	err   error
}

func (d definitions) Model(context.Context, port.ManifestRef, port.ConnectionRef) (dialect.ModelRecord, error) {
	return dialect.ModelRecord{Model: d.model}, d.err
}

// The pool of the last answer belongs to the pair that gave it. When that pair is not found, the pair that the run is
// taken up with stays as the manifest says.
func TestResumePoolOfAPairThatIsNotFound(t *testing.T) {
	first := fake.ModelOpenAI()
	for name, c := range map[string]struct {
		defs definitions
		want string
	}{
		"found":               {definitions{model: first.Model}, "pool-b"},
		"not in the manifest": {definitions{model: "another"}, ""},
		"the catalogue fails": {definitions{model: first.Model, err: errors.New("broken")}, ""},
		"the record is gone":  {definitions{model: first.Model, err: port.ErrUnreadable{}}, ""},
	} {
		e := &Engine{d: Deps{Defs: c.defs}}
		a := &actor{e: e, ref: journal.Ref{Org: core.OrgID{1}}, conn: first}
		a.rc.Manifest.Doc = &port.Manifest{Models: []port.ConnectionRef{first}}
		e.pools.put(a.ref.Org, port.PoolRecord{Pool: "pool-b"})
		p := &past{pool: "pool-b"}
		p.model.Connection, p.model.Model = first.Connection, first.Model
		got, err := a.resumeLast(context.Background(), p)
		if got != first || a.Pool(first) != c.want || undefined(err) != undefined(c.defs.err) {
			t.Errorf("%s: taken up with %s in the pool %q (%v), want the pool %q", name, got.Model, a.Pool(first), err, c.want)
		}
	}
}

// A run that is taken up goes on in the pool of its last answer when this copy has the record of it, and a record that
// nothing can be built for is not taken.
func TestResumePool(t *testing.T) {
	model := fake.ModelOpenAI()
	record := port.PoolRecord{Pool: "pool-b", Family: dialect.OpenAIChat, Window: 100_000, MaxOutput: 4_000}
	e := &Engine{d: Deps{Families: map[string]dialect.Family{dialect.OpenAIChat: nil}}}
	a := &actor{e: e, ref: journal.Ref{Org: core.OrgID{1}}}
	a.resumePool(model, "pool-b")
	if got := a.Pool(model); got != "" {
		t.Errorf("without the record the run is in the pool %q", got)
	}
	e.pools.put(a.ref.Org, record)
	a.resumePool(model, "pool-b")
	if got := a.Pool(model); got != "pool-b" {
		t.Errorf("with the record the run is in the pool %q", got)
	}
	if e.usable(record) {
		t.Errorf("a record of a family without its code is usable")
	}
}
