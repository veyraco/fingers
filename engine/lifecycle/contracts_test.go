package lifecycle

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	statemem "github.com/veyraco/fingers/runstate/mem"
	"github.com/veyraco/fingers/sim/kernel"
)

// closing returns the close entry of the run.
func closing(j *job) *journalv1.Close {
	var out []*journalv1.Close
	for _, e := range j.entries() {
		if e.Kind == journal.KindClose {
			out = append(out, must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Close))
		}
	}
	if len(out) != 1 {
		j.r.t.Errorf("the journal has %d close entries: %s", len(out), j.kinds())
		return &journalv1.Close{}
	}
	return out[0]
}

// changes returns the states of the change rows of the order.
func (j *job) changes() (states []core.ChangeState) {
	for _, row := range must(j.r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order)) {
		states = append(states, row.State)
	}
	return states
}

// looks returns a reading tool whose result brings private data from a host.
func looks() fake.Tool {
	t := tool("look", core.EffectReads)
	t.Do = func([]byte) port.ToolResult {
		return port.ToolResult{Body: []byte("the list"), Private: true, Hosts: []string{"example.com"}}
	}
	return t
}

// Every write of an end can be broken off and made again by another copy. The rows are then what the close entry says, also
// the due time, which is not counted again (FG27, RC70, FG14, FG16, FG51).
func TestAnEndThatIsBrokenOffGivesTheSameRows(t *testing.T) {
	const week = 7 * 24 * 60 * 60
	broken := func(r *rig) fake.Answer {
		a := r.says("I look.")
		a.Break = port.ErrProviderDown{Started: true}
		return a
	}
	for name, c := range map[string]struct {
		last    func(r *rig) fake.Answer // the answer behind the one that looks
		proof   port.ProofResult
		close   int // the number of the close entry
		outcome core.Outcome
		order   core.OrderState
	}{
		"done": {
			last: func(r *rig) fake.Answer { return r.says(allDone) }, proof: proved(core.ProofDraftAcceptance, "the draft"),
			close: 5, outcome: core.OutcomeFinished, order: core.OrderDone,
		},
		"waiting for proof": {
			last: func(r *rig) fake.Answer { return r.says(allDone) }, proof: later(core.ProofDraftAcceptance, time.Time{}),
			close: 5, outcome: core.OutcomeWaitingForProof, order: core.OrderWaitingForProof,
		},
		"failed": {last: broken, close: 4, outcome: core.OutcomeFailed, order: core.OrderNotFinished},
	} {
		for _, point := range []string{"engine/journaled", "runstate/EndRun", "runstate/EndRun/answer"} {
			t.Run(name+" at "+point, func(t *testing.T) {
				play(t, 3, 10*time.Minute, []fake.Tool{looks()}, func(r *rig) func() {
					r.add("a", 1)
					nth := 1
					if point == "engine/journaled" {
						nth = c.close
					}
					r.w.OnPoint("a", point, kernel.KillHere().OnlyNth(nth))
					r.addAfterDeath("b", 2)
					j := r.place(core.LoopEngine, func(o *runstate.OrderRow) {
						o.ProofKind, o.AcceptWithinSeconds, o.AttemptsAllowed = core.ProofDraftAcceptance, week, 1
					})
					if c.proof.State != 0 { // an attempt that fails asks no check
						check(r.host.Proofs.Set("done", c.proof))
					}
					check(r.script.Add(r.says("look>a"), c.last(r)))
					return func() {
						if !r.w.Killed("a") {
							t.Fatal("the first copy lives")
						}
						if row := j.row(); row.State != core.RunEnded || row.Outcome != c.outcome {
							t.Fatalf("the run is %s with the outcome %s; the journal is %s", row.State, row.Outcome, j.kinds())
						}
						entry, o := closing(j), j.order()
						if o.State != c.order || o.State != core.OrderState(entry.GetOrderState()) {
							t.Errorf("the order is %s, the entry says %s", o.State, core.OrderState(entry.GetOrderState()))
						}
						if !o.Flags.PrivateRead || len(o.Flags.Hosts) != 1 || o.Flags.Hosts[0] != "example.com" {
							t.Errorf("the order has the flags %+v", o.Flags)
						}
						switch c.outcome {
						case core.OutcomeFinished:
							want := `{"kind":3,"id":"the draft","digest":"0102` + strings.Repeat("0", 60) + `"}`
							if string(o.Evidence) != want {
								t.Errorf("the evidence is %s, want %s", o.Evidence, want)
							}
						case core.OutcomeWaitingForProof:
							due := entry.GetDueAt()
							if due == nil || !o.DueAt.Equal(due.AsTime()) || o.DueKind != core.DueSilentAcceptance {
								t.Errorf("the order waits until %v for %s, the entry says %v", o.DueAt, o.DueKind, due)
							}
						case core.OutcomeFailed:
							if f := entry.GetFailureFingerprint(); f == "" || len(o.Failures) != 1 || o.Failures[0] != f {
								t.Errorf("the order has the failures %q, the entry says %q", o.Failures, f)
							}
						}
					}
				})
			})
		}
	}
}

// An entry that does not say the state of the order was written before the entries did, and is read as it was then.
func TestAnOlderCloseEntry(t *testing.T) {
	order := runstate.OrderRow{ProofKind: core.ProofOutsideEvent, DeadlineAt: time.Date(2032, 5, 1, 12, 0, 0, 0, time.UTC)}
	for outcome, want := range map[core.Outcome]core.OrderState{
		core.OutcomeFinished: core.OrderDone, core.OutcomeWaitingForProof: core.OrderWaitingForProof,
		core.OutcomeSuperseded: core.OrderQueued, core.OutcomeFailed: core.OrderNotFinished,
		core.OutcomeStopped: core.OrderNotFinished, core.OutcomeLimit: core.OrderNotFinished,
	} {
		m := &journalv1.Close{Outcome: uint32(outcome), EvidenceRef: "the reply"}
		e := older(proto.CloneOf(m), order)
		if e.state != want || e.outcome != outcome {
			t.Errorf("%s gives the order %s, want %s", outcome, e.state, want)
		}
		if outcome == core.OutcomeWaitingForProof && (!e.due.Equal(order.DeadlineAt) || e.dueKind != core.DueProofDeadline) {
			t.Errorf("a waiting order is due %v for %s", e.due, e.dueKind)
		}
		if outcome == core.OutcomeFinished && (e.evidence.ID != "the reply" || e.evidence.Kind != core.ProofOutsideEvent) {
			t.Errorf("a done order has the evidence %+v", e.evidence)
		}
	}
}

// mute is a check that does not answer before a time and says afterwards that the job is done.
type mute struct {
	clock core.Clock
	until time.Time
}

func (m *mute) Check(context.Context, port.RunContext, port.DoneRule) (port.ProofResult, error) {
	if m.clock.Now().Before(m.until) {
		return port.ProofResult{}, errors.New("the service does not answer")
	}
	return proved(core.ProofOutsideEvent, "the reply"), nil
}

// silent sets a check up that does not answer for this long.
func (r *rig) silent(long time.Duration) {
	clock := r.w.Runtime("proof")
	r.proof = &mute{clock: clock, until: clock.Now().Add(long)}
}

// wakes gives the run its place again when its due time has come, as the platform does.
func (j *job) wakes(every time.Duration) {
	rt := j.r.w.Runtime("test")
	rt.Go("wakes", func() {
		for {
			rt.Sleep(every)
			if row := j.row(); row.State == core.RunParked && !row.DueAt.IsZero() && !rt.Now().Before(row.DueAt) {
				j.resume()
			}
		}
	})
}

// A check that is silent for a moment parks the run, which holds no place while it waits and leaves what it has read at its
// order. The run that goes on asks the check again without a call to the model (FG12, FG50, FG51).
func TestACheckThatIsSilentForAMoment(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{looks()}, func(r *rig) func() {
		r.silent(40 * time.Second)
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		j.wakes(time.Second)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		r.when(j.is(core.RunParked), time.Second, func() {
			if f := j.order().Flags; !f.PrivateRead || len(f.Hosts) != 1 {
				t.Errorf("the order of the parked run has the flags %+v", f)
			}
		})
		return func() {
			j.ended(core.OutcomeFinished, core.OrderDone, "open answer results answer park open close")
			if n := len(r.script.Requests()); n != 2 {
				t.Errorf("%d requests to the model, want two", n)
			}
			if held := j.held(); len(held) != 2 || held[0]+held[1] > time.Minute {
				t.Errorf("the run had its place for %v", held)
			}
		}
	})
}

// A copy that dies while a run waits for a silent check loses no count: the next one takes the run up at the due time, reads the
// tries from the journal, and asks the check without a call to the model (FG12, FG50).
func TestACopyThatDiesWhileTheCheckIsSilent(t *testing.T) {
	play(t, 3, 40*time.Minute, nil, func(r *rig) func() {
		r.silent(8 * time.Minute)
		r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		j.wakes(time.Second)
		check(r.script.Add(r.says(allDone)))
		r.when(j.is(core.RunParked), time.Minute, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		return func() {
			j.ended(core.OutcomeFinished, core.OrderDone, "open answer park open park open close")
			if n := len(r.script.Requests()); n != 1 {
				t.Errorf("%d requests to the model, want one", n)
			}
			var pauses []time.Duration
			for _, e := range j.entries() {
				if e.Kind == journal.KindPark {
					m := must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Park)
					if why := core.ParkReason(m.GetReason()); why != core.ParkServiceDown {
						t.Errorf("the run parked for %s", why)
					}
					pauses = append(pauses, m.GetDueAt().AsTime().Sub(e.At).Round(time.Minute))
				}
			}
			if len(pauses) != 2 || pauses[0] != 5*time.Minute || pauses[1] != 10*time.Minute {
				t.Errorf("the pauses are %v, want 5 and 10 minutes", pauses)
			}
		}
	})
}

// A check that stays silent is asked again after pauses that grow from 5 minutes to an hour. After the last of them the
// attempt fails, and no other attempt begins (FG12, FG16).
func TestACheckThatIsSilentForADay(t *testing.T) {
	play(t, 1, 26*time.Hour, nil, func(r *rig) func() {
		r.sweeps = time.Minute // a whole day is played here
		r.silent(48 * time.Hour)
		r.add("a", 1)
		j := r.place(core.LoopEngine, func(o *runstate.OrderRow) { o.AttemptsAllowed = 3 })
		j.wakes(time.Minute)
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFailed, core.OrderNotFinished, "open answer"+strings.Repeat(" park open", checkTries-1)+" close")
			if n := j.order().AttemptsUsed; n != 1 {
				t.Errorf("%d attempts, want one", n)
			}
			var parked []time.Time
			for _, e := range j.entries() {
				if e.Kind != journal.KindPark {
					continue
				}
				m := must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Park)
				if why := core.ParkReason(m.GetReason()); why != core.ParkServiceDown {
					t.Errorf("the run parked for %s", why)
				}
				parked = append(parked, e.At)
			}
			for i, want := 1, 5*time.Minute; i < len(parked); i, want = i+1, min(2*want, time.Hour) {
				if gap := parked[i].Sub(parked[i-1]); gap < want || gap > want+3*time.Minute {
					t.Errorf("pause %d was %s, want %s", i, gap, want)
				}
			}
		}
	})
}

// A record whose writing was lost with its copy is written by the sweep of another one, and only then does the journal go
// (FG34). That holds as well when the journal store refuses to list the journal at first.
func TestTheSweepPacksWhatWasLost(t *testing.T) {
	for name, refusals := range map[string]int{"listed at once": 0, "listed at the second try": 1} {
		t.Run(name, func(t *testing.T) { sweepPacks(t, refusals) })
	}
}

// refusing is a journal store that does not list a journal the first times.
type refusing struct {
	journal.Store
	left int
}

func (s *refusing) Close(ctx context.Context, ref journal.Ref, at time.Time) error {
	if s.left > 0 {
		s.left--
		return errors.New("the journal store does not answer")
	}
	return s.Store.Close(ctx, ref, at)
}

func sweepPacks(t *testing.T, refusals int) {
	play(t, 3, 10*time.Minute, nil, func(r *rig) func() {
		r.journal = &refusing{Store: r.kept, left: refusals}
		r.add("a", 1)
		r.w.OnPoint("a", "objects/Put", kernel.KillHere())
		check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says(allDone)))
		dropped := 0
		r.when(func() bool { return r.w.Killed("a") }, 0, func() {
			if j.record() != "" {
				t.Error("the run has a record already")
			}
			r.add("b", 2)
			m := r.copies[len(r.copies)-1]
			sweeper := journal.Sweeper{Store: r.kept, Clock: m.rt, Keep: time.Nanosecond, Ready: m.life.Ready}
			m.rt.Go("journals", func() {
				for {
					m.rt.Sleep(10 * time.Second)
					before := j.record()
					n, _ := sweeper.Sweep(context.Background()) // the next pass does what this one could not
					if n > 0 && before == "" {
						t.Error("the sweeper dropped a journal that had no record")
					}
					dropped += n
				}
			})
		})
		return func() {
			j.ended(core.OutcomeFinished, core.OrderDone, "")
			if j.record() == "" || j.listed() || dropped != 1 {
				t.Errorf("%d journals were dropped, and the record is %q", dropped, j.record())
			}
			// A copy that does not hold the shard of the run leaves its journal alone.
			other := New(Deps{Lease: nobody{}, Shards: shards})
			if ready, err := other.Ready(context.Background(), j.ref); ready || err != nil {
				t.Errorf("another copy says %t and %v", ready, err)
			}
		}
	})
}

// hanging is an object store in which one kind of call does not answer before its context ends.
type hanging struct {
	port.Objects
	rt  core.Runtime
	put bool // Put hangs, and Get finds nothing; else Get hangs
}

func (o hanging) hang(ctx context.Context) error {
	for ctx.Err() == nil {
		o.rt.Sleep(time.Second)
	}
	return ctx.Err()
}

func (o hanging) Get(ctx context.Context, _ core.OrgID, _ string) (io.ReadCloser, error) {
	if o.put {
		return nil, port.ErrNoObject
	}
	return nil, o.hang(ctx)
}

func (o hanging) Put(ctx context.Context, _ core.OrgID, _ string, _ io.Reader) error {
	return o.hang(ctx)
}

// An object store that hangs does not stop the sweep: Ready gives up after a while and lets the journal stay (FG34).
func TestReadyDoesNotHang(t *testing.T) {
	for name, put := range map[string]bool{"looking for the record": false, "writing the record": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, 10*time.Minute, nil, func(r *rig) func() {
				m := r.add("a", 1)
				check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
				j := r.place(core.LoopEngine, nil)
				check(r.script.Add(r.says(allDone)))
				answered := false
				r.when(j.is(core.RunEnded), time.Minute, func() {
					d := m.life.d
					d.Objects = hanging{Objects: d.Objects, rt: m.rt, put: put}
					m.rt.Go("look", func() {
						ready, err := New(d).Ready(context.Background(), j.ref)
						if answered = true; ready || err == nil {
							t.Errorf("Ready says %t and %v", ready, err)
						}
					})
				})
				return func() {
					if !answered {
						t.Error("Ready still waits for the object store")
					}
				}
			})
		})
	}
}

// nobody is the lease of a copy that holds no shard.
type nobody struct{ engine.LeaseView }

func (nobody) Fence(core.RunShard) (core.Fence, bool) { return core.Fence{}, false }

// The model is told when a check finds that the job is not done, at most as often as the limit says, also when its notices
// are of the older kind.
func TestReturnsAreCountedByTheirKind(t *testing.T) {
	missing := texts.Get("engine/proof_missing.txt") + "\n- the report"
	notice := func(kind journalv1.NoticeKind, text string) *journalv1.Notice {
		return &journalv1.Notice{Kind: kind, Text: []byte(text)}
	}
	entry := journal.Entry{Kind: journal.KindResults, Body: must(journal.EncodeBody(journal.KindResults, &journalv1.Results{
		Notices: []*journalv1.Notice{
			notice(journalv1.NoticeKind_NOTICE_KIND_PROOF_MISSING, "worded in another way"),
			notice(journalv1.NoticeKind_NOTICE_KIND_OTHER, missing),
			notice(journalv1.NoticeKind_NOTICE_KIND_OTHER, "something else"),
			notice(journalv1.NoticeKind_NOTICE_KIND_SUB_JOB_ENDED, missing),
		},
	}))}
	if n, err := returns([]journal.Entry{entry}); n != 2 || err != nil {
		t.Errorf("%d returns and %v, want 2", n, err)
	}
}

// The journal store refuses the listing at the end of the run and all through the packing. The row of the run then leads a
// sweep to the journal, so no journal stays that no list names (FG34).
func TestAJournalThatNoListNamesIsFound(t *testing.T) {
	play(t, 3, 30*time.Minute, nil, func(r *rig) func() {
		away := &refusing{Store: r.kept, left: 1 << 30}
		r.journal = away
		m := r.add("a", 1)
		check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says(allDone)))
		dropped := 0
		r.when(func() bool { return m.life.Stats().NotPacked == 1 }, time.Second, func() {
			ctx, rt := context.Background(), r.w.Runtime("test")
			if !j.row().JournalNotListed || j.listed() {
				t.Errorf("the row has the mark: %v; the journal is listed: %v", j.row().JournalNotListed, j.listed())
			}
			sweeper := journal.Sweeper{Store: r.kept, Clock: m.rt, Keep: time.Nanosecond, Ready: m.life.Ready, Relist: m.life.Relist}
			if n, err := sweeper.Sweep(ctx); n != 0 || err == nil || !j.row().JournalNotListed {
				t.Errorf("a sweep that cannot list dropped %d journals and gave %v; the mark: %v", n, err, j.row().JournalNotListed)
			}
			away.left = 0
			if n := must(sweeper.Sweep(ctx)); n != 0 || j.row().JournalNotListed || !j.listed() {
				t.Errorf("the next sweep dropped %d; the mark: %v; listed: %v", n, j.row().JournalNotListed, j.listed())
			}
			rt.Sleep(time.Second)
			dropped = must(sweeper.Sweep(ctx))
		})
		return func() {
			j.ended(core.OutcomeFinished, core.OrderDone, "")
			if j.record() == "" || dropped != 1 || j.listed() || len(j.stored()) != 0 {
				t.Errorf("%d journals were dropped, %d entries are left, the record is %q", dropped, len(j.stored()), j.record())
			}
		}
	})
}

// An end whose journal was listed, also at a later try, leaves no mark.
func TestAListedJournalLeavesNoMark(t *testing.T) {
	for _, refusals := range []int{0, 1} {
		play(t, 1, 5*time.Minute, nil, func(r *rig) func() {
			r.journal = &refusing{Store: r.kept, left: refusals}
			r.add("a", 1)
			check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
			j := r.place(core.LoopEngine, nil)
			check(r.script.Add(r.says(allDone)))
			return func() {
				j.ended(core.OutcomeFinished, core.OrderDone, "")
				if j.row().JournalNotListed {
					t.Errorf("after %d refusals the row has the mark", refusals)
				}
			}
		})
	}
}

// watching is a journal store that shows each listing to a test, which may refuse it.
type watching struct {
	journal.Store
	list func(ref journal.Ref) error
}

func (s watching) Close(ctx context.Context, ref journal.Ref, at time.Time) error {
	if err := s.list(ref); err != nil {
		return err
	}
	return s.Store.Close(ctx, ref, at)
}

// fences is the lease of a copy that holds these shards.
type fences map[core.RunShard]core.Fence

func (fences) Valid() bool { return true }

func (h fences) Fence(s core.RunShard) (core.Fence, bool) {
	f, ok := h[s]
	return f, ok
}

// marks is a run store with ended runs whose journals were not listed, and a copy that holds all shards.
type marks struct {
	rt   core.Runtime
	db   *statemem.Database
	st   runstate.Store
	org  core.OrgID
	held fences
	runs []core.RunID
}

func newMarks(many int) *marks {
	ctx, me := context.Background(), core.CopyID{1}
	w := &marks{rt: core.NewRuntime(), org: core.OrgID{1}, held: fences{}}
	w.db = statemem.New(w.rt, shards)
	w.st = w.db.Connect(w.rt)
	_, _, err := w.st.RenewLease(ctx, runstate.LeaseInput{Copy: me, Length: time.Hour})
	check(err)
	for _, g := range must(w.st.ClaimShards(ctx, me, shards)) {
		w.held[g.Shard] = core.Fence{Shard: g.Shard, Copy: me, Epoch: g.Epoch}
	}
	for n := range many {
		run, order := core.RunID{byte(n >> 8), byte(n), 1}, core.OrderID{byte(n >> 8), byte(n), 1}
		check(w.db.AddOrder(runstate.OrderRow{Org: w.org, ID: order, State: core.OrderQueued}))
		check(w.db.PlaceRun(runstate.RunRow{Org: w.org, ID: run, Order: order, Loop: core.LoopEngine}))
		f := w.held[core.ShardOf(run, shards)]
		must(w.st.BeginRun(ctx, f, w.org, run))
		must(w.st.EndRun(ctx, f, runstate.EndInput{
			Org: w.org, Run: run, Order: order, Outcome: core.OutcomeFailed, OrderState: core.OrderNotFinished, JournalNotListed: true,
		}))
		w.runs = append(w.runs, run)
	}
	return w
}

func (w *marks) marked(run core.RunID) bool {
	row, _ := w.db.Run(w.org, run)
	return row.JournalNotListed
}

// life returns the life cycle of a copy with this lease and this runtime. answer is the answer of the journal store to each
// listing.
func (w *marks) life(t *testing.T, rt core.Runtime, lease fences, answer func(run core.RunID) error) *Lifecycle {
	kept := watching{Store: journalmem.New(w.rt), list: func(ref journal.Ref) error {
		if !w.marked(ref.Run) {
			t.Errorf("run %s had no mark any more when its journal was listed", ref.Run)
		}
		return answer(ref.Run)
	}}
	return New(Deps{RT: rt, Lease: lease, State: w.st, Journal: kept, Shards: shards})
}

// pass is one Relist of a copy with this lease. The journal store refuses the journal of one run; the zero run is none.
func (w *marks) pass(t *testing.T, lease fences, refused core.RunID) error {
	return w.life(t, w.rt, lease, func(run core.RunID) error {
		if run == refused {
			return errRefused
		}
		return nil
	}).Relist(context.Background())
}

// late is a runtime whose steady clock a test moves on.
type late struct {
	core.Runtime
	by time.Duration
}

func (r *late) Steady() time.Duration { return r.Runtime.Steady() + r.by }

// want checks which runs still have the mark.
func (w *marks) want(t *testing.T, marked func(run core.RunID) bool) {
	t.Helper()
	more, fewer := 0, 0
	for _, run := range w.runs {
		switch has, want := w.marked(run), marked(run); {
		case has && !want:
			more++
		case want && !has:
			fewer++
		}
	}
	if more+fewer > 0 {
		t.Errorf("of %d runs %d still have the mark, and %d lost it that should have it", len(w.runs), more, fewer)
	}
}

var errRefused = errors.New("the journal store refuses")

// Relist goes over all marked runs of the shards that the copy holds, however many there are. It lists a journal before it takes
// the mark away, one that is refused holds up no other, and a copy that lost the shard takes no mark away.
func TestRelist(t *testing.T) {
	all, none := func(core.RunID) bool { return true }, func(core.RunID) bool { return false }
	t.Run("a copy that lost its shards", func(t *testing.T) {
		w, late := newMarks(9), fences{}
		for s, f := range w.held {
			f.Epoch--
			late[s] = f
		}
		if err := w.pass(t, late, core.RunID{}); err != nil {
			t.Error(err)
		}
		w.want(t, all)
	})
	t.Run("a shard of another copy", func(t *testing.T) {
		w := newMarks(9)
		foreign := core.ShardOf(w.runs[0], shards)
		delete(w.held, foreign)
		if err := w.pass(t, w.held, core.RunID{}); err != nil {
			t.Error(err)
		}
		w.want(t, func(run core.RunID) bool { return core.ShardOf(run, shards) == foreign })
	})
	t.Run("one is refused", func(t *testing.T) {
		w := newMarks(9)
		if err := w.pass(t, w.held, w.runs[0]); !errors.Is(err, errRefused) {
			t.Errorf("the pass gave %v, want the refusal", err)
		}
		w.want(t, func(run core.RunID) bool { return run == w.runs[0] })
		if err := w.pass(t, w.held, core.RunID{}); err != nil {
			t.Error(err)
		}
		w.want(t, none)
	})
	t.Run("more than one page", func(t *testing.T) {
		w := newMarks(2*relistPage + 30)
		if err := w.pass(t, w.held, core.RunID{}); err != nil {
			t.Error(err)
		}
		w.want(t, none)
	})
}

// Listings that hang until their time is over use up a pass. The next pass goes on behind them, so they do not keep the
// others from their turn, and it comes to each journal once.
func TestRelistGoesOnWhereAPassBrokeOff(t *testing.T) {
	for _, rule := range []string{"none", "place", "stop", "time", "front"} {
		t.Run("broken: "+rule, func(t *testing.T) {
			brokenRule = rule
			defer func() { brokenRule = "" }()
			goesOn(t)
		})
	}
}

func goesOn(t *testing.T) {
	const inOnePass = int(relistFor / callFor)
	w := newMarks(inOnePass + 6)
	rt, hanging := &late{Runtime: w.rt}, w.runs[:inOnePass]
	refused := w.runs[inOnePass+1]
	var asked []core.RunID
	life := w.life(t, rt, w.held, func(run core.RunID) error {
		asked = append(asked, run)
		if slices.Contains(hanging, run) {
			rt.by += callFor
			return context.DeadlineExceeded
		}
		if run == refused {
			return errRefused
		}
		return nil
	})
	pass := func(name string, cause error, order ...[]core.RunID) {
		t.Helper()
		asked = nil
		if err := life.Relist(context.Background()); !errors.Is(err, cause) {
			t.Errorf("%s gave %v, want %v", name, err, cause)
		}
		if want := slices.Concat(order...); !slices.Equal(asked, want) {
			t.Errorf("%s asked for %d journals: %v; want %d: %v", name, len(asked), asked, len(want), want)
		}
	}

	pass("a pass whose listings hang", errRelist, hanging)
	w.want(t, func(core.RunID) bool { return true })

	hanging = hanging[:2]
	pass("the next pass", errRefused, w.runs[inOnePass:], w.runs[:inOnePass])
	w.want(t, func(run core.RunID) bool { return run == refused || slices.Contains(hanging, run) })

	hanging, refused = nil, core.RunID{}
	pass("a pass after a whole one", nil, w.runs[:2], w.runs[inOnePass+1:inOnePass+2])
	w.want(t, func(core.RunID) bool { return false })
}
