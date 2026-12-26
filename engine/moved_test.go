package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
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
