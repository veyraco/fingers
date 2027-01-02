package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/toolcall"
)

// pays returns a tool that moves money.
func pays() fake.Tool {
	t := tool("pay", core.EffectRepeatableWithKey, 0)
	t.Scope, t.Money = core.ScopeOutside, core.MoneyYes
	return t
}

// again places the next attempt of the order of a run that failed.
func (j *job) again() *job {
	r, old, rc := j.r, j.row(), j.rc
	rc.Run = must(r.ids.New())
	check(r.db.MoveOrder(r.org, rc.Order, core.OrderQueued))
	check(r.db.PlaceRun(runstate.RunRow{
		Org: r.org, ID: rc.Run, Order: rc.Order, Loop: old.Loop, Manifest: old.Manifest, ManifestHash: old.ManifestHash,
		JobHandle: rc.Handle,
	}))
	return &job{r: r, rc: rc, ref: journal.Ref{Org: r.org, Run: rc.Run}}
}

// diesAfter places an order whose first attempt makes this call and then breaks. next runs a moment after the second attempt
// was placed; the answers are those of the second attempt.
func (r *rig) diesAfter(first string, answers []fake.Answer, next func(j *job)) {
	j := r.place(nil)
	dies := r.says("I go on.")
	dies.Break = port.ErrHandleRejected{Started: true}
	check(r.script.Add(append([]fake.Answer{r.says(first), dies}, answers...)...))
	r.when("fail", time.Second, func() {
		j.ended(core.OutcomeFailed)
		next(j.again())
	})
}

// parkEntry returns the last park entry of the run.
func (j *job) parkEntry() *journalv1.Park {
	entries := j.entries()
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Kind == journal.KindPark {
			return must(journal.DecodeBody(journal.KindPark, entries[i].Body)).(*journalv1.Park)
		}
	}
	j.r.t.Errorf("the journal is %s, without a park", j.kinds())
	return &journalv1.Park{}
}

// parkedBehind fails the test unless the store of the rows was told, with the last park of the run, of these earlier changes.
func (j *job) parkedBehind(why core.ParkReason, keys ...core.ToolKey) {
	j.r.t.Helper()
	if len(j.r.parks) == 0 {
		j.r.t.Error("the store took no park")
		return
	}
	in := j.r.parks[len(j.r.parks)-1]
	if in.Run != j.rc.Run || in.Reason != why || !slices.Equal(in.Earlier.Keys, keys) || in.Earlier.Count != len(keys) {
		j.r.t.Errorf("the store was told of a park of %s for %s behind %+v, want %s behind %v", in.Run, in.Reason, in.Earlier, why, keys)
	}
}

// until waits until something is in the log n times.
func (r *rig) until(prefix string, n int) {
	rt := r.w.Runtime("test")
	for r.count(prefix) < n {
		rt.Sleep(100 * time.Millisecond)
	}
	rt.Sleep(5 * time.Second)
}

// refusing is a host that hands a person's no to the engine.
type refusing struct {
	noCallHook
	no bool
}

func (h *refusing) Before(ctx context.Context, r Run, c toolcall.Planned) (*Refusal, error) {
	if h.no && c.Plan.Target == "baker" {
		return &Refusal{Text: "No.", Declined: true}, nil
	}
	return h.noCallHook.Before(ctx, r, c)
}

// A call that moves money waits for a person while a payment of an earlier attempt is not repeated (FG58, GT11). The run
// parks at once, so no yes can come before the park reason is known, and only a yes lets the call go: a run that goes on
// without one parks again.
func TestAPaymentAfterAnEarlierOne(t *testing.T) {
	const parks = "park earlier_payment"

	t.Run("no answer, and then a yes", func(t *testing.T) {
		play(t, 3, 40*time.Minute, []fake.Tool{pays()}, func(r *rig) func() {
			yes := false
			life := &proving{r: r, resumed: func(run Run) {
				if yes {
					run.Approve(digest("pay", "baker"))
				}
			}}
			life.m = r.add("a", 1, Hooks{Lifecycle: life})
			var second *job
			r.diesAfter("pay>shop", []fake.Answer{r.says("pay>baker"), r.says(allDone)}, func(j *job) {
				second = j
				r.until(parks, 1)
				j.parked(core.ParkEarlierPayment)
				first := r.host.Owner.Changes()
				if len(first) != 1 || first[0].Target != "shop" {
					t.Errorf("the changes are %+v", first)
					return
				}
				if p := j.parkEntry(); p.GetEarlierCount() != 1 || len(p.GetEarlier()) != 1 || p.GetEarlier()[0] != first[0].Key.String() {
					t.Errorf("the park entry names %q of %d", p.GetEarlier(), p.GetEarlierCount())
				}
				j.parkedBehind(core.ParkEarlierPayment, first[0].Key)
				if places := r.db.Intervals(r.org, j.rc.Run); len(places) != 1 || places[0].Held() > 10*time.Second {
					t.Errorf("the run kept its place: %+v", places)
				}
				if life.m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: digest("pay", "baker")}) {
					t.Error("a yes came in beside the life cycle")
				}
				j.resume()
				r.until(parks, 2)
				j.parked(core.ParkEarlierPayment)
				if len(r.host.Owner.Changes()) != 1 {
					t.Errorf("no answer was taken for a yes: %v", r.changes())
				}
				yes = true
				j.resume()
			})
			return func() {
				second.ended(core.OutcomeFinished)
				changes := r.host.Owner.Changes()
				if len(changes) != 2 || changes[1].Target != "baker" || changes[1].Key.Run != second.rc.Run {
					t.Errorf("the changes are %+v", changes)
				}
				if n := life.m.e.Stats().EarlierPayments; n != 2 || r.count("park") != 2 {
					t.Errorf("%d parks were counted, and there were %d", n, r.count("park"))
				}
			}
		})
	})

	t.Run("a no", func(t *testing.T) {
		play(t, 3, 40*time.Minute, []fake.Tool{pays()}, func(r *rig) func() {
			host := &refusing{}
			r.add("a", 1, Hooks{Calls: host})
			var second *job
			r.diesAfter("pay>shop", []fake.Answer{r.says("pay>baker"), r.says(allDone)}, func(j *job) {
				second = j
				r.until(parks, 1)
				j.parked(core.ParkEarlierPayment)
				host.no = true
				j.resume()
			})
			return func() {
				second.ended(core.OutcomeFinished)
				if got := r.changes(); len(got) != 1 || got["shop"] != 1 {
					t.Errorf("the changes are %v", got)
				}
				told := second.texts()
				if !strings.Contains(told, `[[Note: pay on "baker" was not executed.`) || !strings.Contains(told, "\n- pay on \"shop\", done, ") ||
					strings.Contains(told, "No.") {
					t.Errorf("the model read %q", told)
				}
			}
		})
	})

	// The second attempt repeats the payment and gets the stored result. That is still known after the run was parked for
	// something else, when all there is of it is its journal, so the next payment asks nobody.
	t.Run("repeated before the run parked", func(t *testing.T) {
		play(t, 3, 40*time.Minute, []fake.Tool{pays(), asks()}, func(r *rig) func() {
			life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
			life.m = r.add("a", 1, Hooks{Lifecycle: life})
			var second *job
			r.diesAfter("pay>shop", []fake.Answer{r.says("pay>shop"), r.says("setprice>a"), r.says("pay>baker"), r.says(allDone)}, func(j *job) {
				second = j
				r.until("park approval", 1)
				j.parked(core.ParkApproval)
				if p := j.parkEntry(); len(p.GetEarlier()) != 0 || p.GetEarlierCount() != 0 {
					t.Errorf("the park entry names %q of %d", p.GetEarlier(), p.GetEarlierCount())
				}
				r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
				j.resume()
			})
			return func() {
				second.ended(core.OutcomeFinished)
				if got := r.changes(); len(got) != 3 || got["shop"] != 1 || got["a"] != 1 || got["baker"] != 1 || r.count("park") != 1 {
					t.Errorf("%d parks, and the changes are %v", r.count("park"), got)
				}
			}
		})
	})

	// The second attempt repeats the payment, and then pays the same shop another amount. No payment is left that is not
	// repeated, so the wait is the one for the same target (FG58). It takes no yes beside the life cycle either: that yes could
	// be the one of a rule.
	t.Run("another amount after the repeated one", func(t *testing.T) {
		play(t, 3, 40*time.Minute, []fake.Tool{pays()}, func(r *rig) func() {
			const more = `{"id":"shop","v":1}`
			yes := false
			life := &proving{r: r, resumed: func(run Run) {
				if yes {
					run.Approve(core.DigestOf("pay", []byte(more)))
				}
			}}
			life.m = r.add("a", 1, Hooks{Lifecycle: life})
			amount := r.says()
			amount.Parts = append(amount.Parts, fake.Call("call_more", "pay", more))
			var second *job
			r.diesAfter("pay>shop", []fake.Answer{r.says("pay>shop"), amount, r.says(allDone)}, func(j *job) {
				second = j
				rt := r.w.Runtime("test")
				for !slices.Contains(j.phases(), port.UpdateRequest) {
					rt.Sleep(100 * time.Millisecond)
				}
				rt.Sleep(5 * time.Second)
				if life.m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: core.DigestOf("pay", []byte(more))}) {
					t.Error("a yes came in beside the life cycle")
				}
				rt.Sleep(5 * time.Second)
				first := r.host.Owner.Changes()
				if len(first) != 1 {
					t.Errorf("without the yes of a person the changes are %+v", first)
					return
				}
				j.parked(core.ParkApproval)
				j.parkedBehind(core.ParkApproval, first[0].Key)
				if places := r.db.Intervals(r.org, j.rc.Run); len(places) != 1 || places[0].Held() > 10*time.Second {
					t.Errorf("the run kept its place: %+v", places)
				}
				j.resume()
				r.until("park approval", 2)
				if len(r.host.Owner.Changes()) != 1 {
					t.Errorf("no answer was taken for a yes: %v", r.changes())
				}
				yes = true
				j.resume()
			})
			return func() {
				second.ended(core.OutcomeFinished)
				if got := r.changes(); len(got) != 1 || got["shop"] != 2 || r.count("park") != 2 {
					t.Errorf("%d parks, and the changes are %v", r.count("park"), got)
				}
			}
		})
	})

	// The row of the first attempt keeps the mark of its tool, so a letter holds back no payment.
	t.Run("a letter before", func(t *testing.T) {
		mail := tool("mail", core.EffectRepeatableWithKey, 0)
		mail.Scope, mail.Money = core.ScopeOutside, core.MoneyNo
		play(t, 3, 40*time.Minute, []fake.Tool{pays(), mail}, func(r *rig) func() {
			r.add("a", 1, Hooks{})
			var second *job
			r.diesAfter("mail>shop", []fake.Answer{r.says("pay>baker"), r.says(allDone)}, func(j *job) { second = j })
			return func() {
				second.ended(core.OutcomeFinished)
				if got := r.changes(); len(got) != 2 || got["shop"] != 1 || got["baker"] != 1 || r.count("park") != 0 {
					t.Errorf("%d parks, and the changes are %v", r.count("park"), got)
				}
			}
		})
	})
}
