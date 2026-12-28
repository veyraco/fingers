package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
)

// The tests of this file are about a run that grows above its approved size (RC80): the call that runs ends, nothing new
// starts, the run gives up its place and sandbox and waits for its quote, and the question is raised once.

const bound = "5 files"

// orderIs fails the test when the order of the run is not in this state.
func (j *job) orderIs(want core.OrderState) {
	j.r.t.Helper()
	row := must(j.r.db.Connect(core.NewRuntime()).Order(context.Background(), j.rc.Org, j.rc.Order))
	if row.State != want {
		j.r.t.Errorf("the order is %s, want %s", row.State, want)
	}
}

// heardGrown returns how many signals of the kind that says the run grew stand in its journal.
func (j *job) heardGrown() (n int) {
	for _, e := range j.entries() {
		if e.Kind != journal.KindSteer {
			continue
		}
		body := must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Steer)
		for _, s := range body.GetSignals() {
			if uint8(s.GetKind()) == journal.SignalSizeGrew {
				n++
			}
		}
	}
	return n
}

// waitsForQuote fails the test when the run does not wait for its quote: parked, its order not released, its place given back.
func (j *job) waitsForQuote() {
	j.r.t.Helper()
	j.parked(core.ParkQuote)
	j.orderIs(core.OrderNotReleased)
	for _, iv := range j.r.db.Intervals(j.rc.Org, j.rc.Run) {
		if iv.Open() {
			j.r.t.Error("the run waits for its quote and holds its place")
		}
	}
}

// release is the answer of a person to the new quote: the order is released again and the run gets a place.
func (j *job) release() {
	check(j.r.db.MoveOrder(j.rc.Org, j.rc.Order, core.OrderQueued))
	j.resume()
}

func (j *job) grew(id byte) {
	j.send(journal.SignalSizeGrew, id, "")
	j.wake(WakeSignal)
}

func TestARunThatGrowsWaitsForItsQuote(t *testing.T) {
	for name, finishSmaller := range map[string]bool{"the new size is approved": false, "the person keeps the size": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 5*time.Minute, []fake.Tool{sets(2 * time.Second)}, func(r *rig) func() {
				box := &boxed{}
				r.add("a", 1, Hooks{Sandbox: box})
				j := r.place(nil)
				check(r.script.Add(r.says("set>a", "set>b"), r.says(allDone)))
				r.when("call set", 500*time.Millisecond, func() {
					j.grew(1)
					j.grew(2) // a second one is nothing
				})
				rt := r.w.Runtime("test")
				rt.Go("answer", func() {
					rt.Sleep(time.Minute)
					j.waitsForQuote()
					if got := j.kinds(); got != "open answer results steer park" {
						t.Errorf("while it waits the journal is %s", got)
					}
					if got := r.changes(); r.count("call set") != 1 || got["a"] != 1 || len(got) != 1 {
						t.Errorf("%d calls began, the changes are %v", r.count("call set"), got)
					}
					if got := len(j.sent()); got != 1 {
						t.Errorf("%d model requests were made", got)
					}
					if got := strings.Join(box.log, ", "); !strings.HasSuffix(got, "released") {
						t.Errorf("the sandbox was asked for: %s", got)
					}
					j.grew(3) // nor is one that comes while the run waits
					rt.Sleep(time.Minute)
					j.waitsForQuote()
					if finishSmaller {
						j.send(journal.SignalFinishSmaller, 4, bound)
					}
					j.release()
				})
				return func() {
					j.ended(core.OutcomeFinished)
					j.grows() // what the journal is read to is what was sent: a replay gives the same conversation
					if got := r.changes(); got["a"] != 1 || got["b"] != 1 {
						t.Errorf("the changes are %v", got)
					}
					if got := j.heardGrown(); got != 1 || r.count("park quote") != 1 {
						t.Errorf("the journal names %d signals about the size, %d parks for a quote", got, r.count("park quote"))
					}
					want := 0
					if finishSmaller {
						want = 1
					}
					line := "Bring the result to at most " + bound
					sent := j.sent()
					if got := strings.Count(j.texts(), line); got != want {
						t.Errorf("the journal holds the line %d times, want %d:\n%s", got, want, j.texts())
					}
					if got := strings.Count(sent[len(sent)-1], line); got != want {
						t.Errorf("the last request holds the line %d times, want %d:\n%s", got, want, sent[len(sent)-1])
					}
				}
			})
		})
	}
}

// A copy that takes over a run that has its answer does not ask again.
func TestTheQuestionAboutTheSizeSurvivesATakeover(t *testing.T) {
	play(t, 5, 10*time.Minute, []fake.Tool{sets(5 * time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a", "set>b"), r.says(allDone)))
		r.when("call set", time.Second, func() { j.grew(1) })
		r.when("park quote", time.Minute, j.release)
		rt := r.w.Runtime("test")
		rt.Go("takeover", func() {
			for r.count("call set") < 2 {
				rt.Sleep(20 * time.Millisecond)
			}
			rt.Sleep(time.Second)
			r.w.Kill("a")
			r.add("b", 2, Hooks{})
			j.grew(2)
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if got := j.heardGrown(); got != 1 || r.count("park quote") != 1 {
				t.Errorf("the journal names %d signals about the size, %d parks for a quote", got, r.count("park quote"))
			}
		}
	})
}

// dies is a life cycle whose copy dies in front of the first park for a quote.
type dies struct {
	*proving
	died *bool
}

func (d dies) Park(ctx context.Context, r Run, why core.ParkReason, due time.Time, note string) error {
	if why == core.ParkQuote && !*d.died {
		*d.died = true
		d.r.note("dies here")
		d.m.rt.Sleep(time.Hour) // the copy is killed meanwhile
	}
	return d.proving.Park(ctx, r, why, due, note)
}

// The entry that says the run heard of its size is written in front of the park entry. A copy that dies between the two
// leaves the question behind, and the next holder parks the run for it.
func TestACopyDiesInFrontOfThePark(t *testing.T) {
	play(t, 5, 10*time.Minute, []fake.Tool{sets(2 * time.Second)}, func(r *rig) func() {
		died := false
		life := dies{&proving{r: r}, &died}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a", "set>b"), r.says(allDone)))
		r.when("call set", 500*time.Millisecond, func() { j.grew(1) })
		r.when("dies here", time.Second, func() {
			r.w.Kill("a")
			r.add("b", 2, Hooks{})
		})
		return func() {
			j.waitsForQuote()
			if got := j.heardGrown(); got != 1 || r.count("call set") != 1 {
				t.Errorf("the journal names %d signals about the size, %d calls began", got, r.count("call set"))
			}
		}
	})
}

// What the journal says about the size of a run, and what a copy that takes it up does with that.
func TestTheSizeInTheJournal(t *testing.T) {
	steer := func(kind uint8, text string) *journalv1.Steer {
		return &journalv1.Steer{Signals: []*journalv1.AppliedSignal{{SignalId: []byte{15: kind}, Kind: uint32(kind), Text: []byte(text)}}}
	}
	grew := steer(journal.SignalSizeGrew, "")
	park := &journalv1.Park{Reason: uint32(core.ParkQuote)}
	resumed := &journalv1.Open{Reason: journalv1.OpenReason_OPEN_REASON_RESUME}
	takenOver := &journalv1.Open{Reason: journalv1.OpenReason_OPEN_REASON_TAKEOVER}
	entry := func(body proto.Message) journal.Entry {
		kind := journal.KindSteer
		switch body.(type) {
		case *journalv1.Park:
			kind = journal.KindPark
		case *journalv1.Open:
			kind = journal.KindOpen
		}
		return journal.Entry{Kind: kind, Body: must(journal.EncodeBody(kind, body))}
	}
	for name, c := range map[string]struct {
		bodies         []proto.Message
		want           quote
		parks, resumes bool // whether a run whose row is running, and one that was given a place, parks for its quote
	}{
		"nothing":                    {want: quoteNone},
		"heard":                      {bodies: []proto.Message{grew}, want: quoteAsked, parks: true, resumes: true},
		"parked":                     {bodies: []proto.Message{grew, park}, want: quoteWaits, parks: true},
		"taken over while it waited": {bodies: []proto.Message{grew, park, takenOver}, want: quoteWaits, parks: true},
		"gone on":                    {bodies: []proto.Message{grew, park, resumed}, want: quoteAnswered},
		"heard again":                {bodies: []proto.Message{grew, park, resumed, grew}, want: quoteAnswered},
	} {
		var entries []journal.Entry
		for _, b := range c.bodies {
			entries = append(entries, entry(b))
		}
		p := must(history(entries, nil))
		if p.quote != c.want {
			t.Errorf("%s: the question is at %d, want %d", name, p.quote, c.want)
		}
		if len(p.blocks) != 0 {
			t.Errorf("%s: the model is told %d blocks about its size", name, len(p.blocks))
		}
		for placed, want := range map[bool]bool{false: c.parks, true: c.resumes} {
			a := &actor{placed: placed}
			a.box.seen = map[[16]byte]bool{}
			check(a.catchUp(context.Background(), entries, p))
			if a.box.grown != want || a.box.quoted != (c.want != quoteNone) {
				t.Errorf("%s, placed %t: parks %t and asked %t, want parks %t", name, placed, a.box.grown, a.box.quoted, want)
			}
		}
	}

	p := must(history([]journal.Entry{entry(steer(journal.SignalFinishSmaller, bound))}, nil))
	if len(p.blocks) != 1 || p.blocks[0].Kind != dialect.BlockNotice || !strings.Contains(string(p.blocks[0].Text), bound) {
		t.Errorf("the line to finish smaller gives the blocks %v", p.blocks)
	}
}
