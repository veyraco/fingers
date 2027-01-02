package lifecycle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// A job whose proof is a delivery on time closes in one write: the run, the order and the evidence (FG13, FG15). With six
// changes the whole run makes at most 14 writes (FG28). Its record is packed afterwards, and the sweeper may drop the
// journal only then (FG34).
func TestDeliveryOnTime(t *testing.T) {
	play(t, 3, 5*time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1)
		j := r.place(core.LoopEngine, func(o *runstate.OrderRow) { o.ProofKind = core.ProofDeliveryOnTime })
		before := r.db.Writes().Steps
		check(r.host.Proofs.Set("done", proved(core.ProofDeliveryOnTime, "delivery-7")))
		check(r.script.Add(r.says("set>1", "set>2", "set>3"), r.says("set>4", "set>5", "set>6"), r.says(allDone)))
		swept := 0
		r.when(func() bool { return m.life.Stats().Packed == 1 }, 2*time.Minute, func() {
			if j.record() == "" || !j.listed() {
				t.Error("the run has no record, or the sweeper does not know its journal")
			}
			if got := j.kinds(); got != "open answer results answer results answer close" {
				t.Errorf("the journal is %s", got)
			}
			stored := must(r.host.Objects.Connect(core.NewRuntime()).Get(context.Background(), j.rc.Org, RecordKey(j.ref)))
			if head := must(io.ReadAll(stored)); !bytes.HasPrefix(head, []byte("\x28\xb5\x2f\xfd")) {
				t.Errorf("the record is stored as %q...", head[:min(len(head), 40)])
			}
			swept = must(journal.Sweeper{Store: r.kept, Clock: m.rt, Keep: time.Minute, Ready: m.life.Ready}.Sweep(context.Background()))
			record := j.record()
			check(m.life.Pack(context.Background(), j.ref)) // once more, when the journal is gone
			if j.record() != record {
				t.Error("packing again changed the record")
			}
		})
		return func() {
			j.ended(core.OutcomeFinished, core.OrderDone, "")
			want := `{"kind":2,"id":"delivery-7","digest":"0102` + strings.Repeat("0", 60) + `"}`
			if got := string(j.order().Evidence); got != want {
				t.Errorf("the evidence is %s, want %s", got, want)
			}
			if n := r.db.Writes().Steps - before; n > 14 {
				t.Errorf("%d writes for six changes, want at most 14", n)
			}
			if swept != 1 || j.listed() {
				t.Errorf("the sweeper dropped %d journals, want one", swept)
			}
		}
	})
}

// A job whose proof comes later gives its place back and waits without a clock (FG14).
func TestWaitingForProof(t *testing.T) {
	named, ordered := time.Date(2031, 5, 1, 12, 0, 0, 0, time.UTC), time.Date(2032, 5, 1, 12, 0, 0, 0, time.UTC)
	const week = 7 * 24 * 60 * 60
	for name, c := range map[string]struct {
		kind    core.ProofKind
		named   time.Time
		due     time.Time
		dueKind core.DueKind
		within  int32         // the days in which a silent person accepts, as the order has them
		after   time.Duration // the due time counted from the end of the run, in place of due
		unasked bool          // the order has no check
	}{
		"a draft until a day":                  {kind: core.ProofDraftAcceptance, named: named, due: named, dueKind: core.DueSilentAcceptance},
		"a draft without a day":                {kind: core.ProofDraftAcceptance},
		"a draft that its order gives a week":  {kind: core.ProofDraftAcceptance, within: week, after: week * time.Second, dueKind: core.DueSilentAcceptance},
		"a named day goes before the week":     {kind: core.ProofDraftAcceptance, named: named, due: named, dueKind: core.DueSilentAcceptance, within: week},
		"an event until a day":                 {kind: core.ProofOutsideEvent, named: named, due: named, dueKind: core.DueProofDeadline},
		"an event until the order is too late": {kind: core.ProofOutsideEvent, due: ordered, dueKind: core.DueProofDeadline, within: week},
		"an event without a check":             {kind: core.ProofOutsideEvent, due: ordered, dueKind: core.DueProofDeadline, unasked: true},
		"a draft without a check":              {kind: core.ProofDraftAcceptance, unasked: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, time.Minute, nil, func(r *rig) func() {
				r.add("a", 1)
				j := r.place(core.LoopEngine, func(o *runstate.OrderRow) {
					o.ProofKind, o.DeadlineAt, o.AcceptWithinSeconds = c.kind, ordered, c.within
					if c.unasked { // a check that is asked all the same says that the job is done
						o.DoneCheck = ""
					}
				})
				answer := later(c.kind, c.named)
				if c.unasked {
					answer = proved(c.kind, "asked all the same")
				}
				check(r.host.Proofs.Set("done", answer))
				check(r.script.Add(r.says(allDone)))
				return func() {
					j.ended(core.OutcomeWaitingForProof, core.OrderWaitingForProof, "open answer close")
					o, due := j.order(), c.due
					if c.after != 0 { // counted from the moment of the decision, which stands in the close entry
						due = closing(j).GetDueAt().AsTime()
						if off := due.Sub(j.row().EndedAt) - c.after; off.Abs() > time.Minute {
							t.Errorf("the order waits until %v, want %s after the end of the run", due, c.after)
						}
					}
					if !o.DueAt.Equal(due) || o.DueKind != c.dueKind || len(o.Evidence) != 0 {
						t.Errorf("the order waits until %v for %s with the evidence %q", o.DueAt, o.DueKind, o.Evidence)
					}
					if held := j.held(); len(held) != 1 || held[0] > 5*time.Second {
						t.Errorf("the run had its place for %v", held)
					}
					check(r.db.MoveOrder(j.rc.Org, j.rc.Order, core.OrderDone)) // the proof came
				}
			})
		})
	}
}

// Half an answer is not a delivery that somebody could accept.
func TestDraftThatWasCutOff(t *testing.T) {
	for name, ends := range map[string][2]func(a *fake.Answer){
		"by its stop reason": {
			func(a *fake.Answer) { a.Stop = dialect.StopMaxOutput }, func(a *fake.Answer) { a.Stop = dialect.StopRefused },
		},
		"by a limit on the way": {
			func(a *fake.Answer) { a.Break = port.ErrCut{Started: true} }, func(a *fake.Answer) { a.Break = port.ErrCut{Started: true} },
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, time.Minute, nil, func(r *rig) func() {
				r.add("a", 1)
				j := r.place(core.LoopEngine, func(o *runstate.OrderRow) { o.ProofKind = core.ProofDraftAcceptance })
				check(r.host.Proofs.Set("done", later(core.ProofDraftAcceptance, time.Time{})))
				first, second := r.says("Dear sir or"), r.says("I would rather")
				ends[0](&first)
				ends[1](&second)
				check(r.script.Add(first, second, r.says("Dear sir or madam, thank you.")))
				return func() {
					j.ended(core.OutcomeWaitingForProof, core.OrderWaitingForProof, "open answer answer answer close")
					if n := strings.Count(r.lastRequest(), texts.Get("engine/answer_unfinished.txt")); n != 2 {
						t.Errorf("the model was told %d times that its answer did not come to its end, want twice", n)
					}
				}
			})
		})
	}
}

// lastRequest returns the conversation of the last request.
func (r *rig) lastRequest() string {
	var out strings.Builder
	all := r.script.Requests()
	for _, s := range all[len(all)-1].Content.Sections {
		if s.Name == dialect.SectionMessages {
			for _, piece := range s.Data {
				out.Write(piece)
			}
		}
	}
	return out.String()
}

// The points that a check misses go back to the model twice in one attempt, whichever copy runs it. Then the order ends as
// not finished, and never as done (FG12).
func TestMissingPoints(t *testing.T) {
	for name, c := range map[string]struct {
		proofs  []port.ProofResult
		dies    bool // the copy dies after the first return
		outcome core.Outcome
		order   core.OrderState
	}{
		"found at last":          {[]port.ProofResult{missing("the total"), missing("the date", "the name"), proved(1, "the reply")}, false, core.OutcomeFinished, core.OrderDone},
		"never found":            {[]port.ProofResult{missing("the total")}, false, core.OutcomeLimit, core.OrderNotFinished},
		"never found, by two":    {[]port.ProofResult{missing("the total")}, true, core.OutcomeLimit, core.OrderNotFinished},
		"found at last, by two ": {[]port.ProofResult{missing("the total"), missing("the date"), proved(1, "the reply")}, true, core.OutcomeFinished, core.OrderDone},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 3*time.Minute, nil, func(r *rig) func() {
				r.add("a", 1)
				if c.dies { // behind the entry with the second answer, which also has the first notice
					r.w.OnPoint("a", "engine/journaled", kernel.KillHere().OnlyNth(3))
					r.addAfterDeath("b", 2)
				}
				j := r.place(core.LoopEngine, nil)
				check(r.host.Proofs.Set("done", c.proofs...))
				check(r.script.Add(r.says(allDone), r.says(allDone), r.says(allDone)))
				return func() {
					j.ended(c.outcome, c.order, "")
					if n := len(r.script.Requests()); n != 3 {
						t.Errorf("%d requests, want 3", n)
					}
					if last := r.lastRequest(); strings.Count(last, "found that something is missing") != 2 || !strings.Contains(last, "- the total") {
						t.Errorf("the last request is %s", last)
					}
					if c.dies != r.w.Killed("a") {
						t.Error("the first copy should have died, or should live")
					}
					if j.order().AttemptsUsed != 1 {
						t.Error("the order had another attempt")
					}
					// The numbers of the end are those of the whole attempt, whichever copy wrote which answer.
					end := r.ends[len(r.ends)-1]
					if end.Totals == nil || end.Totals.Turns != 3 || len(end.ModelUse) != 1 {
						t.Fatalf("the end hands over %+v and %+v", end.Totals, end.ModelUse)
					}
					if use := end.ModelUse[0]; use.Calls != 3 || use.Input != 300 || use.Output != 30 || use.Estimated {
						t.Errorf("the use of the model is %+v", use)
					}
					want := runstate.LimitKind(0)
					if c.outcome == core.OutcomeLimit {
						want = runstate.LimitKindReturns
					}
					if end.Limit != want || end.Failure != nil {
						t.Errorf("the limit is %d and the failure %+v, want %d and none", end.Limit, end.Failure, want)
					}
				}
			})
		})
	}
}

// odd is a check with a fault.
type odd struct{ port.ProofResult }

func (o odd) Check(context.Context, port.RunContext, port.DoneRule) (port.ProofResult, error) {
	return o.ProofResult, nil
}

// Nothing is done by an answer of a check that contradicts the order or itself (FG12, FG13).
func TestFaultyCheck(t *testing.T) {
	for name, c := range map[string]struct {
		kind core.ProofKind
		odd  port.ProofResult
	}{
		"no answer":                      {core.ProofOutsideEvent, port.ProofResult{}},
		"evidence without an id":         {core.ProofOutsideEvent, proved(core.ProofOutsideEvent, "")},
		"evidence of another kind":       {core.ProofOutsideEvent, proved(core.ProofDeliveryOnTime, "delivery-7")},
		"nothing named that is missing":  {core.ProofOutsideEvent, missing()},
		"waiting for another kind":       {core.ProofOutsideEvent, later(core.ProofDraftAcceptance, time.Time{})},
		"waiting for a delivery on time": {core.ProofDeliveryOnTime, later(core.ProofDeliveryOnTime, time.Time{})},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, time.Minute, nil, func(r *rig) func() {
				r.proof = odd{c.odd}
				r.add("a", 1)
				j := r.place(core.LoopEngine, func(o *runstate.OrderRow) { o.ProofKind = c.kind })
				check(r.script.Add(r.says(allDone)))
				return func() { j.ended(core.OutcomeFailed, core.OrderNotFinished, "open answer close") }
			})
		})
	}
}

// yes gives each approval once.
type yes struct{ given []port.Yes }

func (y *yes) Approved(context.Context, port.RunContext) ([]port.Yes, error) {
	out := y.given
	y.given = nil
	return out, nil
}

// A job parks for the yes of a person and finishes after it (FG50, W140). The time in between counts for nobody, and a
// message that came while the run was parked is applied after the resume (S-072). Without a source of approvals the run
// asks again.
func TestParkForApproval(t *testing.T) {
	for name, known := range map[string]bool{"the yes is known": true, "the yes is not known": false} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 40*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
				answers := &yes{}
				if known {
					r.approvals = answers
				}
				r.add("a", 1)
				j := r.place(core.LoopEngine, nil)
				check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
				check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
				r.when(j.is(core.RunParked), 10*time.Minute, func() {
					if row, o := j.row(), j.order(); row.ParkReason != core.ParkApproval || o.State != core.OrderParked || len(j.held()) != 1 {
						t.Errorf("the run is parked for %s, its order is %s", row.ParkReason, o.State)
					}
					j.send(journal.SignalSteer, 1, "Take the blue ones.")
					rt := r.w.Runtime("test")
					rt.Sleep(time.Minute)
					if got := j.kinds(); got != "open answer park" {
						t.Errorf("the journal of the parked run is %s", got)
					}
					r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
					answers.given = []port.Yes{{Digest: digest("setprice", "a")}}
					j.resume()
				})
				return func() {
					if !known {
						if row := j.row(); row.State != core.RunParked || j.kinds() != "open answer park open park" || len(j.held()) != 2 {
							t.Errorf("the run is %s with the journal %s", row.State, j.kinds())
						}
						return
					}
					j.ended(core.OutcomeFinished, core.OrderDone, "open answer park open results steer answer close")
					if held := j.held(); len(held) != 2 || held[0] > 4*time.Minute || held[1] > 5*time.Second {
						t.Errorf("the run had its place for %v", held)
					}
					if !strings.Contains(r.lastRequest(), "Take the blue ones.") || len(r.host.Owner.Changes()) != 1 {
						t.Error("the model never read the message, or the change was not made once")
					}
				}
			})
		})
	}
}

// endless is a life cycle whose runs cannot hold the end of a yes: they are no engine.YesRun.
type endless struct{ engine.Lifecycle }

func (l endless) Resume(ctx context.Context, r engine.Run) error {
	return l.Lifecycle.Resume(ctx, struct{ engine.Run }{r})
}

// The yes of a person comes back from the host after a service was away, with its end, and the call runs once (GR667). A run that
// cannot hold the end gets only a yes without one.
func TestAYesComesBackAfterAService(t *testing.T) {
	for name, c := range map[string]struct {
		lives time.Duration // 0: the yes has no end
		old   bool          // the run cannot hold an end
		made  int
	}{
		"no end":                         {made: 1},
		"an end to come":                 {lives: 20 * time.Minute, made: 1},
		"an end that came":               {lives: 30 * time.Second},
		"no end, and a run without ends": {old: true, made: 1},
		"an end, and a run without ends": {lives: 20 * time.Minute, old: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 40*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
				list := fake.NewApprovals()
				r.approvals = list
				if c.old {
					r.wrap = func(l engine.Lifecycle) engine.Lifecycle { return endless{l} }
				}
				r.add("a", 1)
				j := r.place(core.LoopEngine, nil)
				check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
				check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
				r.when(j.is(core.RunParked), time.Minute, func() {
					list.Parked(j.rc.Org, j.rc.Run, j.row().ParkReason)
					yes := port.Yes{Digest: digest("setprice", "a")}
					if c.lives > 0 {
						yes.Until = r.w.Runtime("test").Now().Add(c.lives)
					}
					list.Say(j.rc, yes)
					r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: yes.Digest})
					r.host.Access.Force(port.RightsNotKnown)
					j.resume()
					r.when(j.is(core.RunParked), time.Minute, func() {
						list.Parked(j.rc.Org, j.rc.Run, j.row().ParkReason)
						r.host.Access.Unforce()
						j.resume()
					})
				})
				return func() {
					var why []core.ParkReason
					for _, p := range r.parks {
						why = append(why, p.Reason)
					}
					want := []core.ParkReason{core.ParkApproval, core.ParkServiceDown, core.ParkApproval}[:3-c.made]
					if made := len(r.host.Owner.Changes()); made != c.made || !slices.Equal(why, want) {
						t.Errorf("%d changes were made, want %d; the run parked for %v, want %v", made, c.made, why, want)
					}
				}
			})
		})
	}
}

// A stop closes a parked run without a place and without held time (FP5), and its order gets no other attempt.
func TestStopOfParkedRun(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		m := r.add("a", 1)
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says("setprice>a")))
		r.when(j.is(core.RunParked), time.Minute, func() {
			// A journal that is listed too early stays while its run has not ended (FG34).
			check(r.kept.Close(context.Background(), j.ref, m.rt.Now().Add(-time.Minute)))
			sweeper := journal.Sweeper{Store: r.kept, Clock: m.rt, Keep: time.Nanosecond, Ready: m.life.Ready}
			if n := must(sweeper.Sweep(context.Background())); n != 0 || j.record() != "" {
				t.Errorf("the sweeper dropped %d journals of a parked run, and packed it as %q", n, j.record())
			}
			j.send(journal.SignalStop, 1, "")
		})
		return func() {
			j.ended(core.OutcomeStopped, core.OrderNotFinished, "open answer park steer close")
			if len(j.held()) != 1 || len(r.host.Owner.Changes()) != 0 {
				t.Errorf("the run had its place for %v and made %d changes", j.held(), len(r.host.Owner.Changes()))
			}
			if rows := j.changes(); len(rows) != 1 || rows[0] != core.ChangeRefused { // the call was never sent
				t.Errorf("the change rows of the ended run are %v, want one that is refused", rows)
			}
			if m.life.Stats().Packed != 1 || j.record() == "" {
				t.Error("the run was not packed")
			}
		}
	})
}

// A person's stop never waits for a journal, nor for an object that belongs to it. A parked run whose journal has a gap, lost its
// last entry, cannot be read or takes no entry ends by its row alone, and nothing is written in the place of what is gone. Without a stop it stays parked.
func TestStopOfParkedRunWithoutAJournal(t *testing.T) {
	for name, c := range map[string]struct {
		breaks func(j *job)
		large  bool // a result of the run is too large for its entry
		broken bool // the journal cannot be packed whole
		record string
		unread int // the entries that cannot be read
	}{
		"it has a gap": {broken: true, record: "open park", breaks: func(j *job) {
			ctx, all := context.Background(), j.stored()
			check(j.r.kept.Drop(ctx, j.ref))
			for i, e := range all {
				if i != 1 {
					check(j.r.kept.Append(ctx, j.ref, e))
				}
			}
		}},
		"an entry was damaged": {broken: true, record: "open park", unread: 1, breaks: func(j *job) {
			ctx, all := context.Background(), j.stored()
			check(j.r.kept.Drop(ctx, j.ref))
			for i, e := range all {
				if i == 1 {
					e.Body = bytes.Clone(e.Body)
					e.Body[len(e.Body)-1] ^= 1
				}
				check(j.r.kept.Append(ctx, j.ref, e))
			}
		}},
		"a key version does not exist": {broken: true, record: "open park", unread: 1, breaks: func(j *job) {
			ctx, all := context.Background(), j.stored()
			check(j.r.kept.Drop(ctx, j.ref))
			for i, e := range all {
				if i == 1 {
					e.Body = bytes.Clone(e.Body)
					binary.BigEndian.PutUint32(e.Body[1:], 99) // the version in the envelope of the body
				}
				check(j.r.kept.Append(ctx, j.ref, e))
			}
		}},
		"its last entry is lost": {broken: true, record: "open answer", breaks: func(j *job) {
			ctx, all := context.Background(), j.stored()
			check(j.r.kept.Drop(ctx, j.ref))
			for _, e := range all[:len(all)-1] {
				check(j.r.kept.Append(ctx, j.ref, e))
			}
		}},
		"it cannot be read":   {record: "open answer park", breaks: func(j *job) { j.r.w.OnPoint("a", "engine/read", kernel.Fail()) }},
		"it takes no entries": {record: "open answer park", breaks: func(j *job) { j.r.w.OnPoint("a", "engine/journal", kernel.Fail()) }},
		"a result in an object cannot be read": {large: true, record: "open answer results answer park", breaks: func(j *job) {
			if keys := j.r.host.Objects.Keys(j.r.org); len(keys) != 1 {
				j.r.t.Errorf("the objects are %q, want one result", keys)
			}
			j.r.w.OnPoint("a", "engine/object", kernel.Fail())
		}},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 20*time.Minute, []fake.Tool{asks(), looksAtMuch()}, func(r *rig) func() {
				m := r.add("a", 1)
				j := r.place(core.LoopEngine, nil)
				if c.large {
					check(r.script.Add(r.says("look>a", "look>b")))
				}
				check(r.script.Add(r.says("setprice>a")))
				var parked runstate.RunRow
				entries := 0
				r.when(j.is(core.RunParked), time.Minute, func() {
					c.breaks(j)
					parked, entries = j.row(), len(j.stored())
					j.send(journal.SignalSteer, 1, "Take the blue ones.")
					r.w.Runtime("test").Sleep(3 * time.Minute)
					if row := j.row(); row.State != core.RunParked {
						t.Errorf("a message ended the run: it is %s", row.State)
					}
					j.send(journal.SignalStop, 2, "")
				})
				return func() {
					row, order := j.row(), j.order()
					if row.State != core.RunEnded || row.Outcome != core.OutcomeStopped || order.State != core.OrderNotFinished {
						t.Errorf("the run is %s with the outcome %s, its order is %s", row.State, row.Outcome, order.State)
					}
					if row.LastEpoch != parked.LastEpoch || row.LastNumber != parked.LastNumber || len(j.stored()) != entries {
						t.Errorf("the row was %+v and is %+v, the journal had %d entries and has %d", parked, row, entries, len(j.stored()))
					}
					if s := m.e.Stats(); s.StopsApplied != 1 || len(j.held()) != 1 {
						t.Errorf("the engine counted %+v", s)
					}
					before := j.stored()
					if got := j.recorded(); got != c.record || !j.listed() {
						t.Errorf("the record holds %q, want %q; the journal is listed: %v", got, c.record, j.listed())
					}
					unread := j.unread()
					if c.broken != (len(unread) > 0) || c.broken && len(unread) != 1+c.unread {
						t.Errorf("the second object has the lines %q", unread)
					}
					for _, line := range unread[min(1, len(unread)):] {
						if sealed := base64.StdEncoding.EncodeToString(before[1].Body); !strings.Contains(line, `"body":"`+sealed+`"`) {
							t.Errorf("the damaged entry was not kept byte for byte: %s", line)
						}
					}
					if s := m.life.Stats(); s.Packed != 1 || c.broken != (s.Unreadable == 1) || c.broken != strings.Contains(s.LastUnreadable, j.ref.Run.String()) {
						t.Errorf("the life cycle counted %+v", s)
					}
				}
			})
		})
	}
}

// Only the row of the run says that a journal lost its last entries. While the row cannot be read nothing is stored and nothing
// is counted, and the journal stays on the list.
func TestNoRecordWithoutTheRow(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		m := r.add("a", 1)
		r.rowsAway = true
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says("setprice>a")))
		r.when(j.is(core.RunParked), time.Minute, func() {
			ctx, all := context.Background(), j.stored()
			check(r.kept.Drop(ctx, j.ref))
			for _, e := range all[:len(all)-1] {
				check(r.kept.Append(ctx, j.ref, e))
			}
			j.send(journal.SignalStop, 1, "")
		})
		r.when(j.is(core.RunEnded), time.Minute, func() {
			if s := m.life.Stats(); s.Packing != 1 || s.Packed != 0 || s.Unreadable != 0 {
				t.Errorf("without the row the life cycle counted %+v", s)
			}
			if j.record() != "" || len(j.unread()) != 0 || !j.listed() {
				t.Errorf("without the row the record is %q, the second object %q; the journal is listed: %v", j.record(), j.unread(), j.listed())
			}
			r.rowsAway = false
		})
		return func() {
			if got := j.recorded(); got != "open answer" || len(j.unread()) != 1 {
				t.Errorf("the record holds %q, the second object has the lines %q", got, j.unread())
			}
			if s := m.life.Stats(); s.Packing != 0 || s.Packed != 1 || s.Unreadable != 1 {
				t.Errorf("the life cycle counted %+v", s)
			}
		}
	})
}

// The second object is written before the record, so a journal goes only when both are there, also when a copy dies between the
// two: the sweep of the next one packs it again. A journal of which nothing is left goes too.
func TestABrokenJournalIsSwept(t *testing.T) {
	for name, all := range map[string]bool{"one entry is lost": false, "all entries are lost": true} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 30*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
				r.add("a", 1)
				j := r.place(core.LoopEngine, nil)
				check(r.script.Add(r.says("setprice>a")))
				r.when(j.is(core.RunParked), time.Minute, func() {
					ctx, stored := context.Background(), j.stored()
					check(r.kept.Drop(ctx, j.ref))
					for i, e := range stored {
						if i != 1 && !all {
							check(r.kept.Append(ctx, j.ref, e))
						}
					}
					r.w.OnPoint("a", "objects/Put", kernel.KillHere().OnlyNth(2))
					j.send(journal.SignalStop, 1, "")
				})
				r.when(j.is(core.RunEnded), time.Minute, func() {
					if r.w.Killed("a") == all || j.record() != "" || (len(j.unread()) == 0) != all {
						t.Errorf("the first copy is dead: %v; the record is %q, the second object %q", r.w.Killed("a"), j.record(), j.unread())
					}
					b := r.copies[0]
					if !all {
						b = r.add("b", 2)
						r.w.Runtime("test").Sleep(5 * time.Minute)
					}
					sweeper := journal.Sweeper{Store: r.kept, Clock: b.rt, Keep: time.Nanosecond, Ready: b.life.Ready}
					if !all {
						if n := must(sweeper.Sweep(context.Background())); n != 0 || j.recorded() != "open park" {
							t.Errorf("the first sweep dropped %d journals, the record holds %q", n, j.recorded())
						}
					}
					r.w.Runtime("test").Sleep(time.Second)
					if n := must(sweeper.Sweep(context.Background())); n != 1 || len(j.stored()) != 0 || j.listed() {
						t.Errorf("the last sweep dropped %d journals, %d entries are left", n, len(j.stored()))
					}
					if s := b.life.Stats(); s.Unreadable != 1 {
						t.Errorf("the life cycle counted %+v", s)
					}
				})
				return func() {
					if row := j.row(); row.State != core.RunEnded || row.Outcome != core.OutcomeStopped {
						t.Errorf("the run is %s with the outcome %s", row.State, row.Outcome)
					}
				}
			})
		})
	}
}

// looksAtMuch returns a reading tool of which two results do not fit into one entry, because nothing makes them small.
func looksAtMuch() fake.Tool {
	t := tool("look", core.EffectReads)
	t.Limit.MaxResultBytes = 900 << 10
	t.Do = func(arguments []byte) port.ToolResult {
		random, body := rand.New(rand.NewChaCha8(sha256.Sum256(arguments))), make([]byte, 800<<10)
		for i := range body {
			body[i] = byte('#' + random.IntN(56))
		}
		return port.ToolResult{Body: body}
	}
	return t
}

// session stands for the sandbox session of a run.
type session struct {
	name     string
	released int
}

func (s *session) Release(context.Context, engine.Run) (string, error) {
	s.released++
	return s.name, nil
}

// The close entry is there and the row is not. The end that is made again names the files that the session names (FG39).
func TestRepeatedEndNamesTheFiles(t *testing.T) {
	for name, again := range map[string]func(l *Lifecycle, run engine.Run) (engine.Verdict, error){
		"finish": func(l *Lifecycle, run engine.Run) (engine.Verdict, error) { return l.Finish(context.Background(), run) },
		"fail": func(l *Lifecycle, run engine.Run) (engine.Verdict, error) {
			return l.Fail(context.Background(), run, engine.Cause{Kind: engine.CauseError, Err: errors.New("late")})
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, time.Minute, nil, func(r *rig) func() {
				files, released := &session{name: "files-7"}, -1
				r.sandbox = files
				r.atFinish(func(l *Lifecycle, run engine.Run) (engine.Verdict, error) {
					must(appendEntry(run, journal.KindClose, &journalv1.Close{Outcome: uint32(core.OutcomeFinished), EvidenceRef: "the reply"}))
					v, err := again(l, run)
					released = files.released
					return v, err
				})
				r.add("a", 1)
				j := r.place(core.LoopEngine, nil)
				check(r.script.Add(r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished, core.OrderDone, "open answer close")
					if row := j.row(); row.CheckpointRef != "files-7" || released != 1 {
						t.Errorf("the row names %q, and the sandbox was given back %d times", row.CheckpointRef, released)
					}
				}
			})
		})
	}
}

// Every reason of FG50 parks a run: the entry, the row, the order, the due time, and no place. All of them go on after a
// resume. A journal that is not written or not read gets no entry.
func TestParkReasons(t *testing.T) {
	due := time.Date(2031, 5, 1, 12, 0, 0, 0, time.UTC)
	kinds := map[core.ParkReason]core.DueKind{
		core.ParkApproval: core.DueApprovalDeadline, core.ParkNeedsApprovalAgain: core.DueApprovalDeadline, core.ParkAnswer: core.DueReminder,
		core.ParkEarlierPayment: core.DueApprovalDeadline,
	}
	for why := core.ParkApproval; why.Valid(); why++ {
		t.Run(why.String(), func(t *testing.T) {
			play(t, 1, time.Minute, nil, func(r *rig) func() {
				parked := false
				r.atFinish(func(l *Lifecycle, run engine.Run) (engine.Verdict, error) {
					if parked {
						return l.Finish(context.Background(), run)
					}
					parked = true
					return engine.Parked, l.Park(context.Background(), run, why, due, "a test")
				})
				r.add("a", 1)
				check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
				j := r.place(core.LoopEngine, nil)
				check(r.script.Add(r.says(allDone)))
				if why == core.ParkSubJob { // without an open sub-job the run is due at once
					check(r.db.AddOrder(runstate.OrderRow{
						Org: r.org, ID: core.OrderID{9}, State: core.OrderQueued, ParentOrder: j.rc.Order, ParentRun: j.rc.Run,
						RootOrder: j.rc.Order, Depth: 1,
					}))
				}
				want := "open answer park open close" // the answer is in the journal: nobody asks again
				if why == core.ParkJournalUnavailable || why == core.ParkNoProgress || why == core.ParkHandleUnavailable {
					want = "open answer open close"
				}
				r.when(j.is(core.RunParked), 10*time.Second, func() {
					row, o := j.row(), j.order()
					state := core.OrderParked
					if why == core.ParkQuote { // released again when the new quote is approved (RC80)
						state = core.OrderNotReleased
					}
					if row.ParkReason != why || !row.DueAt.Equal(due) || o.State != state || o.DueKind != kinds[why] || len(j.held()) != 1 {
						t.Errorf("the run is parked for %s until %v, the order is %s and due for %s", row.ParkReason, row.DueAt, o.State, o.DueKind)
					}
					if why == core.ParkNoProgress { // only the answer of a person ends this wait
						j.goOn()
						return
					}
					if why == core.ParkQuote {
						check(r.db.MoveOrder(r.org, j.rc.Order, core.OrderQueued))
					}
					j.resume()
				})
				return func() { j.ended(core.OutcomeFinished, core.OrderDone, want) }
			})
		})
	}
}

// While a sub-job runs its parent is parked and holds no place; the end of the sub-job brings it back (FG49).
func TestSubJob(t *testing.T) {
	play(t, 3, 5*time.Minute, nil, func(r *rig) func() {
		var parent, child *job
		r.atFinish(func(l *Lifecycle, run engine.Run) (engine.Verdict, error) {
			if child != nil {
				return l.Finish(context.Background(), run)
			}
			child = r.place(core.LoopEngine, func(o *runstate.OrderRow) {
				o.ParentOrder, o.ParentRun, o.RootOrder, o.Depth = parent.rc.Order, parent.rc.Run, parent.rc.Order, 1
			})
			return engine.Parked, l.Park(context.Background(), run, core.ParkSubJob, time.Time{}, "a sub-job runs")
		})
		r.add("a", 1)
		check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
		slow := r.says("set>a")
		slow.Wait = 30 * time.Second
		// The parent says that it is done, and then its sub-job does its two turns.
		check(r.script.Add(r.says(allDone), slow, r.says(allDone)))
		parent = r.place(core.LoopEngine, nil)
		r.when(func() bool { return child != nil && child.is(core.RunEnded)() }, 0, func() {
			if row := parent.row(); row.State != core.RunParked || row.ParkReason != core.ParkSubJob {
				t.Errorf("the parent is %s for %s while its sub-job runs", row.State, row.ParkReason)
			}
			parent.resume()
		})
		return func() {
			child.ended(core.OutcomeFinished, core.OrderDone, "open answer results answer close")
			parent.ended(core.OutcomeFinished, core.OrderDone, "open answer park open close")
			if held := parent.held(); len(held) != 2 || held[0]+held[1] > 10*time.Second {
				t.Errorf("the parent had its place for %v", held)
			}
		}
	})
}

// Another attempt begins by itself only after a failure of the platform or a provider, as often as the job definition says,
// never after the same error, and never while nobody knows whether a change was made that must not be made twice (FG16,
// FG33, W63).
func TestAttempts(t *testing.T) {
	// Errors that end an attempt inside an answer and may pass by the next one. A fault of the connection or of the provider
	// is asked again within the attempt.
	down := error(port.ErrHandleRejected{Started: true})
	dead := fmt.Errorf("the line is dead: %w", down)
	breaks := func(err error) func(r *rig) fake.Answer {
		return func(r *rig) fake.Answer {
			a := r.says("I look.")
			a.Break = err
			return a
		}
	}
	refuses := func(err error) func(r *rig) fake.Answer {
		return func(*rig) fake.Answer { return fake.Answer{Refuse: err} }
	}
	unknown := func(e core.EffectKind) []runstate.ChangeRow {
		return []runstate.ChangeRow{{Tool: "send", Target: "a", Effect: e, State: core.ChangeUnknown}}
	}
	for name, c := range map[string]struct {
		allowed  int16
		doubt    []runstate.ChangeRow
		script   []func(r *rig) fake.Answer
		attempts int16
		done     bool
	}{
		"the second one is done":        {script: []func(*rig) fake.Answer{breaks(down)}, attempts: 2, done: true},
		"two when nothing is said":      {script: []func(*rig) fake.Answer{breaks(down), breaks(dead)}, attempts: 2},
		"one is allowed":                {allowed: 1, script: []func(*rig) fake.Answer{breaks(down)}, attempts: 1},
		"three, other errors":           {allowed: 3, script: []func(*rig) fake.Answer{breaks(down), breaks(dead)}, attempts: 3, done: true},
		"three, the same error":         {allowed: 3, script: []func(*rig) fake.Answer{breaks(down), breaks(down)}, attempts: 2},
		"the request was refused":       {allowed: 3, script: []func(*rig) fake.Answer{refuses(port.ErrBadRequest{Detail: "too many tools"})}, attempts: 1},
		"the answer was cut at once":    {allowed: 3, script: []func(*rig) fake.Answer{refuses(port.ErrCut{})}, attempts: 1},
		"a change is in doubt":          {doubt: unknown(core.EffectNotRepeatable), script: []func(*rig) fake.Answer{breaks(down)}, attempts: 1},
		"a change that can be repeated": {doubt: unknown(core.EffectRepeatable), script: []func(*rig) fake.Answer{breaks(down)}, attempts: 2, done: true},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 2*time.Minute, nil, func(r *rig) func() {
				r.doubt = c.doubt
				r.add("a", 1)
				j := r.place(core.LoopEngine, func(o *runstate.OrderRow) { o.AttemptsAllowed = c.allowed })
				j.repeats()
				check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
				for _, answer := range c.script {
					check(r.script.Add(answer(r)))
				}
				check(r.script.Add(r.says(allDone)))
				return func() {
					if c.done {
						j.ended(core.OutcomeFinished, core.OrderDone, "open answer close")
					} else {
						j.ended(core.OutcomeFailed, core.OrderNotFinished, "open close")
					}
					if n := j.order().AttemptsUsed; n != c.attempts {
						t.Errorf("%d attempts, want %d", n, c.attempts)
					}
				}
			})
		})
	}
}

// The entry comes before the row. Wherever a copy dies between the two, the next one finds the entry and makes the state
// write that is missing: the run ends or parks once, with one entry, and what is asked of the order does not change (FG27,
// RC70).
func TestDeathBetweenEntryAndRow(t *testing.T) {
	deadline := time.Date(2032, 5, 1, 12, 0, 0, 0, time.UTC)
	broken := func(r *rig) fake.Answer {
		a := r.says("I look.")
		a.Break = port.ErrHandleRejected{Started: true}
		return a
	}
	for name, c := range map[string]struct {
		entry   int // the number of the entry behind which the copy dies
		answer  func(r *rig) fake.Answer
		proof   port.ProofResult
		outcome core.Outcome // zero: the run parks
		order   core.OrderState
		kinds   string
	}{
		"done": {
			entry: 3, answer: func(r *rig) fake.Answer { return r.says(allDone) }, proof: proved(core.ProofOutsideEvent, "the reply"),
			outcome: core.OutcomeFinished, order: core.OrderDone, kinds: "open answer close",
		},
		"waiting for proof": {
			entry: 3, answer: func(r *rig) fake.Answer { return r.says(allDone) }, proof: later(core.ProofOutsideEvent, time.Time{}),
			outcome: core.OutcomeWaitingForProof, order: core.OrderWaitingForProof, kinds: "open answer close",
		},
		// The entry says that another attempt follows, so the repeat queues the order as the first write would have (FG16).
		"failed": {
			entry: 2, answer: broken, proof: proved(core.ProofOutsideEvent, "the reply"),
			outcome: core.OutcomeFailed, order: core.OrderQueued, kinds: "open close",
		},
		"parked": {
			entry: 3, answer: func(r *rig) fake.Answer { return r.says("setprice>a") }, proof: proved(core.ProofOutsideEvent, "the reply"),
			order: core.OrderParked, kinds: "open answer park",
		},
	} {
		for _, point := range []string{"engine/journaled", "runstate/EndRun", "runstate/Park"} {
			if c.outcome == 0 && point == "runstate/EndRun" || c.outcome != 0 && point == "runstate/Park" {
				continue
			}
			t.Run(name+" at "+point, func(t *testing.T) {
				play(t, 3, 10*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
					r.add("a", 1)
					nth := 1
					if point == "engine/journaled" {
						nth = c.entry
					}
					r.w.OnPoint("a", point, kernel.KillHere().OnlyNth(nth))
					r.addAfterDeath("b", 2)
					j := r.place(core.LoopEngine, func(o *runstate.OrderRow) { o.DeadlineAt = deadline })
					check(r.host.Proofs.Set("done", c.proof))
					check(r.script.Add(c.answer(r)))
					return func() {
						if !r.w.Killed("a") {
							t.Fatal("the first copy lives")
						}
						if c.outcome == 0 {
							if row, o := j.row(), j.order(); row.State != core.RunParked || row.ParkReason != core.ParkApproval || o.State != c.order || j.kinds() != c.kinds {
								t.Errorf("the run is %s for %s, the order is %s, the journal is %s", row.State, row.ParkReason, o.State, j.kinds())
							}
							j.held()
							return
						}
						j.ended(c.outcome, c.order, c.kinds)
						switch o := j.order(); {
						case c.outcome == core.OutcomeFinished && string(o.Evidence) != `{"kind":1,"id":"the reply","digest":"0102`+strings.Repeat("0", 60)+`"}`:
							t.Errorf("the evidence is %s", o.Evidence)
						case c.outcome == core.OutcomeWaitingForProof && (!o.DueAt.Equal(deadline) || o.DueKind != core.DueProofDeadline):
							t.Errorf("the order waits until %v for %s", o.DueAt, o.DueKind)
						}
						if j.record() == "" || !j.listed() {
							t.Error("the run was not packed")
						}
					}
				})
			})
		}
	}
}

// A repeated park names the earlier payments that the entry names (FG58). An entry from before the field names none, and
// one that a newer engine wrote in another way still parks the run: what cannot be read is counted.
func TestEarlierOfAParkEntry(t *testing.T) {
	var keys []core.ToolKey
	for i := range runstate.MaxEarlier + 5 {
		keys = append(keys, core.ToolKey{Org: core.OrgID{1}, Run: core.RunID{7}, Epoch: 1, Turn: core.Turn(i + 1), Call: 1})
	}
	texts := func(keys []core.ToolKey) []string { return runstate.EarlierChanges{Keys: keys}.Texts() }
	for name, c := range map[string]struct {
		entry *journalv1.Park
		keys  []core.ToolKey
		count int
	}{
		"as written":            {&journalv1.Park{Earlier: texts(keys[:20]), EarlierCount: 25}, keys[:20], 25},
		"without the field":     {&journalv1.Park{}, nil, 0},
		"a key nobody can read": {&journalv1.Park{Earlier: []string{"?", texts(keys)[0]}, EarlierCount: 2}, keys[:1], 2},
		"more than a row names": {&journalv1.Park{Earlier: texts(keys)}, keys[:20], 25},
	} {
		got := earlierOf(c.entry)
		if !slices.Equal(got.Keys, c.keys) || got.Count != c.count {
			t.Errorf("%s: %+v", name, got)
		}
		in := runstate.ParkInput{
			Org: core.OrgID{1}, Run: core.RunID{8}, Order: core.OrderID{9}, Reason: core.ParkEarlierPayment, OrderState: core.OrderParked, Earlier: got,
		}
		if err := runstate.CheckPark(in); err != nil {
			t.Errorf("%s: the row refuses it: %v", name, err)
		}
	}
}

// The store of the rows is told which earlier payments a run waits behind, the newest first, because the request to the person
// is made from them (FG58): with the park of the life cycle, and with the one that the next copy makes when the first one died
// between the entry and the row.
func TestTheStoreHearsOfEarlierPayments(t *testing.T) {
	for name, dies := range map[string]bool{"a park": false, "a death between entry and row": true} {
		t.Run(name, func(t *testing.T) {
			pay := tool("pay", core.EffectRepeatableWithKey)
			pay.Scope, pay.Money = core.ScopeOutside, core.MoneyYes
			play(t, 3, 10*time.Minute, []fake.Tool{pay}, func(r *rig) func() {
				var keys []core.ToolKey
				for i := range runstate.MaxEarlier + 2 {
					key := core.ToolKey{Org: r.org, Run: core.RunID{7}, Epoch: 1, Turn: core.Turn(i + 1), Call: 1}
					r.doubt = append(r.doubt, runstate.ChangeRow{
						Key: key, Tool: "pay", Target: "shop", Digest: core.Digest{byte(i + 1)}, Effect: core.EffectRepeatableWithKey,
						Scope: core.ScopeOutside, Money: core.MoneyYes, State: core.ChangeDone,
						CreatedAt: time.Date(2026, 5, 4, 3, i, 0, 0, time.UTC),
					})
					keys = append([]core.ToolKey{key}, keys...)
				}
				r.add("a", 1)
				if dies {
					r.w.OnPoint("a", "runstate/Park", kernel.KillHere())
					r.addAfterDeath("b", 2)
				}
				j := r.place(core.LoopEngine, nil)
				check(r.script.Add(r.says("pay>baker")))
				return func() {
					if r.w.Killed("a") != dies || j.kinds() != "open answer park" || j.row().ParkReason != core.ParkEarlierPayment {
						t.Fatalf("the first copy died: %v, the journal is %s, the run is parked for %s", r.w.Killed("a"), j.kinds(), j.row().ParkReason)
					}
					if len(r.parks) != 1 || !slices.Equal(r.parks[0].Earlier.Keys, keys[:runstate.MaxEarlier]) || r.parks[0].Earlier.Count != len(keys) {
						t.Errorf("the store was told of %+v", r.parks)
					}
				}
			})
		})
	}
}

// A run that got its place back is running again before anything new stands in its journal. When its copy dies in that
// moment, the next one finds a row at work and the old park entry at the end of the journal. The row knows that entry
// already, so the run goes on: nobody would wake it a second time (FG27, FG50).
func TestDeathAfterResume(t *testing.T) {
	play(t, 3, 10*time.Minute, nil, func(r *rig) func() {
		parked := false
		r.atFinish(func(l *Lifecycle, run engine.Run) (engine.Verdict, error) {
			if parked {
				return l.Finish(context.Background(), run)
			}
			parked = true
			return engine.Parked, l.Park(context.Background(), run, core.ParkApproval, time.Time{}, "a test")
		})
		r.add("a", 1)
		r.w.OnPoint("a", "runstate/BeginRun/answer", kernel.KillHere().OnlyNth(2)) // the first one is the start
		r.addAfterDeath("b", 2)
		check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says(allDone)))
		r.when(j.is(core.RunParked), 10*time.Second, func() {
			if got := j.kinds(); got != "open answer park" {
				t.Errorf("the journal of the parked run is %s", got)
			}
			j.resume()
		})
		return func() {
			if !r.w.Killed("a") {
				t.Fatal("the first copy lives")
			}
			j.ended(core.OutcomeFinished, core.OrderDone, "open answer park open close")
		}
	})
}

// Once a run is closed its first end stands: another end writes no entry, changes no row and closes no order (FG15, RC70).
func TestSecondEnd(t *testing.T) {
	play(t, 3, time.Minute, nil, func(r *rig) func() {
		var j *job
		r.atFinish(func(l *Lifecycle, run engine.Run) (engine.Verdict, error) {
			ctx := context.Background()
			if v, err := l.Finish(ctx, run); v != engine.Ended || err != nil {
				t.Errorf("the run ended with %d and %v", v, err)
			}
			first, order, kinds, writes := j.row(), j.order(), j.kinds(), r.db.Writes()
			for _, end := range []func() (engine.Verdict, error){
				func() (engine.Verdict, error) { return l.Finish(ctx, run) },
				func() (engine.Verdict, error) { return l.Fail(ctx, run, engine.Cause{Kind: engine.CauseStop}) },
				func() (engine.Verdict, error) {
					return l.Fail(ctx, run, engine.Cause{Kind: engine.CauseError, Err: errors.New("late")})
				},
				func() (engine.Verdict, error) { // an end that did not see the entry of the first one
					stop := ending{outcome: core.OutcomeStopped, state: core.OrderNotFinished}
					return l.end(ctx, run.Fence(), run.Row(), stop, runstate.Flags{}, journal.Pos{}, 0)
				},
			} {
				if v, err := end(); v != engine.Ended || err != nil {
					t.Errorf("the second end is %d and %v", v, err)
				}
			}
			if row := j.row(); row.Outcome != first.Outcome || !row.EndedAt.Equal(first.EndedAt) || row.LastNumber != first.LastNumber {
				t.Errorf("the row was %+v and is %+v", first, row)
			}
			if now := j.order(); string(now.Evidence) != string(order.Evidence) || now.State != order.State || j.kinds() != kinds || r.db.Writes() != writes {
				t.Error("the second end changed something")
			}
			return engine.Ended, nil
		})
		r.add("a", 1)
		check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
		j = r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says(allDone)))
		return func() { j.ended(core.OutcomeFinished, core.OrderDone, "open answer close") }
	})
}

// The record is written after the run gave its place back, and tried again while the objects are away. The sweeper hears of
// the journal only when the record is there (FG34).
func TestPackingWaitsForNobody(t *testing.T) {
	play(t, 3, 5*time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1)
		for n := 1; n <= 4; n++ {
			r.w.OnPoint("a", "objects/Put", kernel.Fail().OnlyNth(n))
		}
		check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
		j := r.place(core.LoopEngine, nil)
		check(r.script.Add(r.says(allDone)))
		r.when(j.is(core.RunEnded), 5*time.Second, func() {
			if s := m.life.Stats(); s.Packing != 1 || s.Packed != 0 || j.record() != "" {
				t.Errorf("packing before the objects are back: %+v", s)
			}
			sweeper := journal.Sweeper{Store: r.kept, Clock: m.rt, Keep: time.Nanosecond, Ready: m.life.Ready}
			if n, _ := sweeper.Sweep(context.Background()); n != 0 {
				t.Error("the sweeper dropped the journal of a run that has no record")
			}
		})
		return func() {
			j.ended(core.OutcomeFinished, core.OrderDone, "open answer close")
			if s := m.life.Stats(); s.Packing != 0 || s.Packed != 1 || s.NotPacked != 0 || j.record() == "" || !j.listed() {
				t.Errorf("packing after the objects are back: %+v", s)
			}
			if held := j.held(); len(held) != 1 || held[0] > 5*time.Second {
				t.Errorf("the run had its place for %v", held)
			}
		}
	})
}

// Many runs that end together are packed a few at a time, and none is forgotten.
func TestManyRunsArePacked(t *testing.T) {
	play(t, 3, 2*time.Minute, nil, func(r *rig) func() {
		m := r.add("a", 1)
		check(r.host.Proofs.Set("done", proved(core.ProofOutsideEvent, "the reply")))
		var jobs []*job
		for range 5 * packAtOnce {
			jobs = append(jobs, r.place(core.LoopEngine, nil))
			check(r.script.Add(r.says(allDone)))
		}
		return func() {
			for _, j := range jobs {
				if j.record() == "" || !j.listed() {
					t.Fatalf("a run was not packed: %+v", m.life.Stats())
				}
			}
			if s := m.life.Stats(); s.Packing != 0 || s.Packed != uint64(len(jobs)) {
				t.Errorf("packing ended with %+v", s)
			}
		}
	})
}

// The same failure has the same name whatever numbers and names stand in its message, and another failure has another one
// (W63).
func TestFingerprint(t *testing.T) {
	first := Fingerprint(fmt.Errorf("engine: the prefix: %w", errors.New(`object "a/1" of run 17 is missing`)))
	for name, c := range map[string]struct {
		err  error
		same bool
	}{
		"other parameters": {fmt.Errorf("engine: the prefix: %w", errors.New(`object "b/2 c" of run 18 is missing`)), true},
		"other words":      {fmt.Errorf("engine: the prefix: %w", errors.New(`object "a/1" of run 17 is broken`)), false},
		"another class":    {fmt.Errorf("engine: the prefix: %w", port.ErrBadRequest{Detail: "x"}), false},
	} {
		if got := Fingerprint(c.err) == first; got != c.same {
			t.Errorf("%s: the same name is %t, want %t", name, got, c.same)
		}
	}
	joined := Fingerprint(fmt.Errorf("%w: %w", engine.ErrNotBuilt, port.ErrProviderDown{}))
	if joined == Fingerprint(fmt.Errorf("%w: %w", engine.ErrNotBuilt, port.ErrRouteMoved{})) || joined != Fingerprint(fmt.Errorf("%w: %w", engine.ErrNotBuilt, port.ErrProviderDown{})) {
		t.Error("an error with two causes has the wrong name")
	}
}

// A change in doubt is one that must not be made twice and that nobody can speak for.
func TestInDoubt(t *testing.T) {
	var got []string
	for effect := core.EffectReads; effect.Valid(); effect++ {
		for state := core.ChangePlanned; state <= core.ChangeRefused; state++ {
			if inDoubt(runstate.ChangeRow{Effect: effect, State: state}) {
				got = append(got, fmt.Sprintf("%d %s", effect, state))
			}
			if inDoubt(runstate.ChangeRow{Effect: effect, State: state, Sandbox: true}) {
				t.Errorf("the command of a sandbox with the effect %d that is %s is in doubt", effect, state)
			}
		}
	}
	want := []string{fmt.Sprintf("%d planned", core.EffectNotRepeatable), fmt.Sprintf("%d unknown", core.EffectNotRepeatable)}
	if !slices.Equal(got, want) {
		t.Errorf("in doubt are %v, want %v", got, want)
	}
}

// The end of a journal says what the row must become. A takeover changes nothing about it, a resume does.
func TestFate(t *testing.T) {
	open := func(why journalv1.OpenReason) journal.Entry {
		return journal.Entry{Kind: journal.KindOpen, Body: must(journal.EncodeBody(journal.KindOpen, &journalv1.Open{Reason: why}))}
	}
	entry := func(kind journal.Kind) journal.Entry { return journal.Entry{Kind: kind} }
	park := journal.Entry{Kind: journal.KindPark, Body: must(journal.EncodeBody(journal.KindPark, &journalv1.Park{Reason: 1}))}
	shut := journal.Entry{Kind: journal.KindClose, Body: must(journal.EncodeBody(journal.KindClose, &journalv1.Close{Outcome: 1}))}
	start, takeover, resume := open(journalv1.OpenReason_OPEN_REASON_START), open(journalv1.OpenReason_OPEN_REASON_TAKEOVER), open(journalv1.OpenReason_OPEN_REASON_RESUME)
	for name, c := range map[string]struct {
		entries        []journal.Entry
		closed, parked bool
	}{
		"nothing":               {},
		"at work":               {entries: []journal.Entry{start, entry(journal.KindAnswer)}},
		"parked":                {entries: []journal.Entry{start, park}, parked: true},
		"parked and taken over": {entries: []journal.Entry{start, park, takeover, takeover}, parked: true},
		"resumed":               {entries: []journal.Entry{start, park, resume}},
		"stopped while parked":  {entries: []journal.Entry{start, park, entry(journal.KindSteer)}},
		"closed":                {entries: []journal.Entry{start, shut}, closed: true},
		"closed and taken over": {entries: []journal.Entry{start, shut, takeover, entry(journal.KindSteer)}, closed: true},
	} {
		closed, parked, _, err := fate(c.entries)
		if err != nil || (closed != nil) != c.closed || (parked != nil) != c.parked {
			t.Errorf("%s: closed %t, parked %t, %v", name, closed != nil, parked != nil, err)
		}
	}
}
