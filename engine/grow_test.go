package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/runstate"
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

// diesResumed is the run store of a copy that dies when it has begun a run that waited before, and in front of the first
// entry behind it.
type diesResumed struct {
	runstate.Store
	m    *member
	r    *rig
	died *bool
}

func (d diesResumed) BeginRun(ctx context.Context, f core.Fence, org core.OrgID, run core.RunID) (runstate.RunRow, error) {
	row, err := d.Store.BeginRun(ctx, f, org, run)
	if err == nil && row.LastNumber > 0 && !*d.died { // the row noted its park
		*d.died = true
		d.r.note("dies here")
		d.m.rt.Sleep(time.Hour) // the copy is killed meanwhile
	}
	return row, err
}

// A run that was let go on has its answer, also when its copy dies before it wrote that it went on: nobody would answer a
// second question.
func TestACopyDiesBehindTheResume(t *testing.T) {
	play(t, 5, 10*time.Minute, []fake.Tool{sets(2 * time.Second)}, func(r *rig) func() {
		died := false
		m := r.add("a", 1, Hooks{})
		m.e.d.State = diesResumed{m.e.d.State, m, r, &died}
		j := r.place(nil)
		check(r.script.Add(r.says("set>a", "set>b"), r.says(allDone)))
		r.when("call set", 500*time.Millisecond, func() { j.grew(1) })
		r.when("park quote", time.Minute, j.release)
		r.when("dies here", time.Second, func() {
			r.w.Kill("a")
			r.add("b", 2, Hooks{})
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if got := r.count("park quote"); !died || got != 1 {
				t.Errorf("the copy died %t, %d parks for a quote", died, got)
			}
			if got := r.changes(); got["a"] != 1 || got["b"] != 1 {
				t.Errorf("the changes are %v", got)
			}
		}
	})
}

// unsure is the journal of a copy that may never learn that its park entry landed, and that may die behind an entry.
type unsure struct {
	journal.Store
	m *member
	r *rig
	f *mishap
}

type mishap struct {
	lose bool         // the answer to every try of a park entry is lost
	die  journal.Kind // the copy dies behind the next entry of this kind
}

func (u unsure) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	if err := u.Store.Append(ctx, ref, e); err != nil {
		return err
	}
	if u.f.die == e.Kind {
		u.f.die = 0
		u.r.note("dies here")
		u.m.rt.Sleep(time.Hour) // the copy is killed meanwhile
	}
	if u.f.lose && e.Kind == journal.KindPark {
		return errors.New("the answer is lost")
	}
	return nil
}

// A park entry for the quote can stand in the journal while the row did not note it. Nobody was asked then: whoever takes
// the run up parks it for its quote before anything else, also before a second reason to park.
func TestAQuoteThatNobodyWasAskedAbout(t *testing.T) {
	for name, c := range map[string]struct {
		lose    bool         // the copy gives the journal up and parks the run by its row alone; then the run is resumed
		die     journal.Kind // the copy dies behind this entry: of the park, or of the resume
		stopped bool         // an emergency stop holds when the run is taken up again
	}{
		"the copy dies behind the resume":    {lose: true, die: journal.KindOpen},
		"an emergency stop holds":            {lose: true, stopped: true},
		"taken over under an emergency stop": {die: journal.KindPark, stopped: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 10*time.Minute, []fake.Tool{sets(2 * time.Second)}, func(r *rig) func() {
				f := &mishap{lose: c.lose}
				if !c.lose {
					f.die = c.die
				}
				m := r.add("a", 1, Hooks{})
				m.e.d.Journal = unsure{m.e.d.Journal, m, r, f}
				j := r.place(nil)
				check(r.script.Add(r.says("set>a", "set>b"), r.says(allDone)))
				stop := func() {
					if c.stopped {
						r.host.Definitions.Stop(fake.AgentGardener, "it misbehaves")
					}
				}
				r.when("call set", 500*time.Millisecond, func() { j.grew(1) })
				r.when("park journal_unavailable", time.Minute, func() {
					j.parked(core.ParkJournalUnavailable)
					f.lose, f.die = false, c.die
					stop()
					j.resume()
				})
				r.when("dies here", time.Second, func() {
					if !c.lose {
						stop()
					}
					r.w.Kill("a")
					r.add("b", 2, Hooks{})
				})
				return func() {
					j.waitsForQuote()
					if got := j.heardGrown(); got != 1 || r.count("call set") != 1 {
						t.Errorf("the journal names %d signals about the size, %d calls began", got, r.count("call set"))
					}
					if died := r.count("dies here"); (c.die != 0) != (died == 1) {
						t.Errorf("the copy died %d times", died)
					}
				}
			})
		})
	}
}

// sendsBack is a life cycle that sends the run back the first time it is asked whether the job is done, after a while.
type sendsBack struct {
	*proving
	asked *int
}

func (s sendsBack) Finish(ctx context.Context, r Run) (Verdict, error) {
	*s.asked++
	if *s.asked > 1 {
		return s.proving.Finish(ctx, r)
	}
	s.r.note("proof asked")
	s.m.rt.Sleep(2 * time.Second)
	return Continue, r.Inject(dialect.Block{Kind: dialect.BlockNotice, Text: []byte("Not done yet: the records")})
}

// The signal comes while the proof of the last answer is checked, and the proof fails: the run parks before the model read
// why. The entry that names the signal tells the model nothing, so after the resume the proof is asked again, and no request
// ends with the model's own answer.
func TestTheProofIsAskedAgainBehindTheQuote(t *testing.T) {
	play(t, 5, 10*time.Minute, nil, func(r *rig) func() {
		asked := 0
		life := sendsBack{&proving{r: r}, &asked}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		check(r.script.Add(r.says(allDone)))
		r.when("proof asked", 500*time.Millisecond, func() { j.grew(1) })
		r.when("park quote", time.Minute, j.release)
		return func() {
			j.ended(core.OutcomeFinished)
			if got := len(j.sent()); asked != 2 || got != 1 || r.count("park quote") != 1 {
				t.Errorf("the proof was asked %d times, %d model requests, %d parks for a quote", asked, got, r.count("park quote"))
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
		case *journalv1.Answer:
			kind = journal.KindAnswer
		}
		return journal.Entry{Kind: kind, Body: must(journal.EncodeBody(kind, body))}
	}
	journalOf := func(bodies ...proto.Message) (entries []journal.Entry) {
		for i, b := range bodies {
			e := entry(b)
			e.Pos = journal.Pos{Epoch: 1, Number: core.Number(i + 1)}
			entries = append(entries, e)
		}
		return entries
	}
	for name, c := range map[string]struct {
		bodies         []proto.Message
		want           quote
		before, behind bool // whether the run parks when its row notes the first entry, and when it notes the second one
	}{
		"nothing":                    {want: quoteNone},
		"heard":                      {bodies: []proto.Message{grew}, want: quoteAsked, before: true, behind: true},
		"parked":                     {bodies: []proto.Message{grew, park}, want: quoteWaits, before: true},
		"taken over while it waited": {bodies: []proto.Message{grew, park, takenOver}, want: quoteWaits, before: true},
		"gone on":                    {bodies: []proto.Message{grew, park, resumed}, want: quoteAnswered, before: true},
		"heard again":                {bodies: []proto.Message{grew, park, resumed, grew}, want: quoteAnswered, before: true},
	} {
		entries := journalOf(c.bodies...)
		p := must(history(entries, nil))
		if p.quote != c.want {
			t.Errorf("%s: the question is at %d, want %d", name, p.quote, c.want)
		}
		if len(p.blocks) != 0 {
			t.Errorf("%s: the model is told %d blocks about its size", name, len(p.blocks))
		}
		for noted, want := range map[core.Number]bool{1: c.before, 2: c.behind} {
			a := &actor{row: runstate.RunRow{LastEpoch: 1, LastNumber: noted}}
			a.box.seen = map[[16]byte]bool{}
			check(a.catchUp(context.Background(), entries, p))
			if a.box.grown != want || a.box.quoted != (c.want != quoteNone) {
				t.Errorf("%s, the row notes entry %d: parks %t and asked %t, want parks %t", name, noted, a.box.grown, a.box.quoted, want)
			}
		}
	}

	// An entry that tells the model nothing leaves the last answer where it is: the proof of it is asked again.
	last := []proto.Message{&journalv1.Answer{Turn: 1}, grew, park, resumed}
	if p := must(history(journalOf(last...), nil)); p.open() == nil {
		t.Error("the answer in front of the question about the size is not looked at again")
	}
	said := append(last, steer(journal.SignalFinishSmaller, bound))
	if p := must(history(journalOf(said...), nil)); p.open() != nil {
		t.Error("the answer is looked at again although the model has something to read behind it")
	}

	p := must(history([]journal.Entry{entry(steer(journal.SignalFinishSmaller, bound))}, nil))
	if len(p.blocks) != 1 || p.blocks[0].Kind != dialect.BlockNotice || !strings.Contains(string(p.blocks[0].Text), bound) {
		t.Errorf("the line to finish smaller gives the blocks %v", p.blocks)
	}
}
