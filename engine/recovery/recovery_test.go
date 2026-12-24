package recovery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
)

// after returns the first questions that the model was asked about each run after a time, in their order.
func (r *rig) after(t time.Duration) []question {
	var out []question
	seen := map[core.RunID]bool{}
	for _, q := range r.asked {
		if q.at > t && !seen[q.run] {
			seen[q.run] = true
			out = append(out, q)
		}
	}
	return out
}

func (r *rig) urgency(q question) core.Priority { return r.of[q.run].rc.Priority }

// Runs that a person waits for come first, then ordered work, then background work. All copies together ask models again for
// no more runs a second than the cell may (FG30, FG44).
func TestTakeoverOrder(t *testing.T) {
	const each, rate, atOnce, dies = 20, 20, 4, 5 * time.Second
	play(t, 5, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
		r.config = Config{AsksPerSecond: rate, AtOnce: atOnce}
		r.add("a", 1)
		for range each {
			for _, p := range []core.Priority{core.PriorityBackground, core.PriorityOrdered, core.PriorityPersonWaiting} {
				r.place(p, slow(r.answer("look>1"), time.Hour))
			}
		}
		r.at(dies, func() {
			r.w.Kill("a")
			r.add("b", 2)
			r.add("c", 3)
		})
		return func() error {
			asked := r.after(dies)
			if len(asked) != 3*each {
				return fmt.Errorf("%d of %d runs go on", len(asked), 3*each)
			}
			for i := range asked {
				// Each of the two copies has a slot of its own, and the first slot is free.
				if j := i + rate + 2; j < len(asked) && asked[j].at-asked[i].at < time.Second {
					return fmt.Errorf("%d questions between %v and %v", j-i+1, asked[i].at, asked[j].at)
				}
			}
			if took := asked[len(asked)-1].at - asked[0].at; took > 10*time.Second {
				return fmt.Errorf("the questions took %v", took)
			}
			for _, name := range []string{"b", "c"} {
				for _, p := range []core.Priority{core.PriorityPersonWaiting, core.PriorityOrdered} {
					early, own := 0, slices.DeleteFunc(slices.Clone(asked), func(q question) bool { return q.by != name })
					for i, q := range own {
						if r.urgency(q) == p {
							early = 0
							for _, before := range own[:i] {
								if r.urgency(before) > p {
									early++
								}
							}
						}
					}
					if early > atOnce {
						return fmt.Errorf("%s asks for %d runs before the last one with priority %d", name, early, p)
					}
				}
			}
			return r.sound()
		}
	})
}

// 5,000 runs of a dead copy go on within 30 seconds, and those that a person waits for within 15 (FG30, GT12). The stores
// answer in milliseconds here, not at once.
func TestManyRunsAreTakenOver(t *testing.T) {
	const dies = 8 * time.Second
	runs := 5000
	if raceEnabled {
		runs = 500
	}
	play(t, 1, 45*time.Second, []fake.Tool{looks(0)}, func(r *rig) func() error {
		r.w.StepLimit(20_000_000) // all of them begin in one moment
		r.add("a", 1)
		answer := slow(r.answer("look>1"), time.Hour)
		for i := range runs {
			p := core.PriorityOrdered
			switch {
			case i%10 == 0:
				p = core.PriorityPersonWaiting
			case i%10 > 6:
				p = core.PriorityBackground
			}
			r.place(p, answer)
		}
		r.w.OnPoint("b", "recovery/read", kernel.Delay(20*time.Millisecond))
		r.w.OnPoint("b", "recovery/journal", kernel.Delay(10*time.Millisecond))
		r.w.OnPoint("b", "recovery/state", kernel.Delay(5*time.Millisecond))
		r.at(dies, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		return func() error {
			last := map[bool]time.Duration{}
			asked := r.after(dies)
			for _, q := range asked {
				person := r.urgency(q) == core.PriorityPersonWaiting
				last[person] = max(last[person], q.at-dies)
			}
			t.Logf("%d runs: a person waited for %v at most, all went on after %v", len(asked), last[true], last[false])
			if len(asked) != runs || last[true] > 15*time.Second || last[false] > 30*time.Second {
				return fmt.Errorf("%d of %d runs go on; a person waited for %v at most, the last run went on after %v", len(asked), runs, last[true], last[false])
			}
			return r.sound()
		}
	})
}

// settling is a life cycle that settles runs as a test says.
type settling struct {
	engine.Lifecycle
	settle func(ctx context.Context, f core.Fence, row runstate.RunRow, entries []journal.Entry) (bool, error)
}

func (s settling) Settle(ctx context.Context, f core.Fence, row runstate.RunRow, entries []journal.Entry) (bool, error) {
	return s.settle(ctx, f, row, entries)
}

// The life cycle is asked about every run that is taken over, before the engine gets it. A run that is settled is not handed
// to the engine. An error, or a panic, concerns its own run only.
func TestSettleComesFirst(t *testing.T) {
	const dies = 3 * time.Second
	play(t, 5, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
		var settled, goesOn, refused, broken *job
		asked := map[core.RunID]int{} // how often the life cycle was asked
		var early error
		r.life = func(m *member) engine.Lifecycle {
			return settling{m.life, func(ctx context.Context, f core.Fence, row runstate.RunRow, entries []journal.Entry) (bool, error) {
				j := r.of[row.ID]
				if asked[row.ID]++; asked[row.ID] == 1 {
					for _, q := range r.after(dies) {
						if q.run == row.ID {
							early = errors.New("the engine had a run before the life cycle was asked")
						}
					}
					if len(entries) != 1 || entries[0].Pos.Epoch >= f.Epoch || len(j.stored(row.ID)) != 1 {
						early = fmt.Errorf("the life cycle is asked with the journal %s", j.kinds(row.ID))
					}
				}
				switch {
				case j == settled:
					return true, nil
				case j == refused && asked[row.ID] < 3:
					return false, errors.New("the life cycle has no answer")
				case j == broken:
					panic("a fault of the life cycle")
				}
				return m.life.Settle(ctx, f, row, entries)
			}}
		}
		r.add("a", 1)
		first := slow(r.answer("look>1"), 5*time.Second)
		settled, goesOn, refused, broken = r.place(core.PriorityOrdered, first), r.place(core.PriorityOrdered, first),
			r.place(core.PriorityOrdered, first), r.place(core.PriorityOrdered, first)
		r.at(dies, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		return func() error {
			if early != nil {
				return early
			}
			for _, q := range r.after(dies) {
				if q.run == settled.run() || q.run == broken.run() {
					return errors.New("a run goes on that the engine should not have")
				}
			}
			if len(settled.stored(settled.run())) != 1 {
				return errors.New("something was written for a run that is settled")
			}
			s := r.copies[1].rec.Stats()
			if s.TakenOver != 2 || s.Settled == 0 || s.Panics == 0 || !strings.Contains(s.LastPanic, "a fault of the life cycle") {
				return fmt.Errorf("the numbers of recovery are %+v", s)
			}
			return errors.Join(goesOn.ended(core.OutcomeFinished, core.OrderDone), refused.ended(core.OutcomeFinished, core.OrderDone))
		}
	})
}

// A journal that lost its entries is no reason to change anything twice (FG16, FG58, GT11). The attempt ends, and the next one
// starts from the order: the same call gets the result of the first one, a payment with other words waits for a person, and an
// item with other words is there already, which the model is told once.
func TestLostJournal(t *testing.T) {
	all := func(int) bool { return true }
	const finished, notDone = core.OutcomeFinished, core.OrderNotFinished
	for name, c := range map[string]struct {
		first, again string
		gone         func(n int) bool
		takes        time.Duration // how long a payment takes
		stop         bool
		silent       bool                              // recovery gets no answer from the owner
		owner        func() (port.CloseOutcome, error) // what the owner answers when a key is closed
		attempts     int
		made         []string
		end          func(j *job) error
	}{
		"a payment, the same again": {
			first: "pay>shop:10", again: "pay>shop:10", gone: all, attempts: 2, made: []string{"shop"},
		},
		"a payment, another amount": {
			first: "pay>shop:10", again: "pay>shop:12", gone: all, attempts: 2, made: []string{"shop"},
			end: func(j *job) error { return j.parked(core.ParkEarlierPayment) },
		},
		"a payment to somebody else": { // code cannot know that it is another debt
			first: "pay>shop:10", again: "pay>baker:10", gone: all, attempts: 2, made: []string{"shop"},
			end: func(j *job) error { return j.parked(core.ParkEarlierPayment) },
		},
		"a letter to somebody else": {
			first: "send>shop:10", again: "send>baker:10", gone: all, attempts: 2, made: []string{"baker", "shop"},
		},
		"another letter to the same": {
			first: "send>shop:10", again: "send>shop:12", gone: all, attempts: 2, made: []string{"shop"},
			end: func(j *job) error { return j.parked(core.ParkApproval) },
		},
		"a payment that nobody knows about": {
			first: "pay>shop:10", again: "pay>shop:10", gone: all, takes: 30 * time.Second, attempts: 1, made: []string{"shop"},
			end: func(j *job) error { return j.ended(core.OutcomeFailed, notDone) },
		},
		"an item, the same again": {
			first: "set>item:blue", again: "set>item:blue", gone: all, attempts: 2, made: []string{"item"},
		},
		"an item in other words": {
			first: "set>item:blue", again: "set>item:a blue one", gone: all, attempts: 2, made: []string{"item"},
			end: func(j *job) error {
				note := strings.NewReplacer("{{name}}", "set", "{{target}}", "item").Replace(texts.Get("engine/earlier_change.txt"))
				note = strings.Trim(strconv.Quote(strings.TrimSpace(note)), `"`)
				if n := strings.Count(j.read(), note); n != 1 {
					return fmt.Errorf("the model was told %d times that the item was there, in %s", n, j.read())
				}
				return j.ended(finished, core.OrderDone)
			},
		},
		"an entry in the middle": {
			first: "set>item:blue", again: "set>item:blue", gone: func(n int) bool { return n == 2 }, attempts: 2, made: []string{"item"},
		},
		"the end": { // what is left is a chain, but the change says that there was more
			first: "set>item:blue", again: "set>item:blue", gone: func(n int) bool { return n > 1 }, attempts: 2, made: []string{"item"},
		},
		"the end, and the owner gives no answer": { // so nobody knows whether the call was in the lost answer
			first: "pay>shop:10", again: "pay>shop:10", gone: func(n int) bool { return n > 1 }, takes: 30 * time.Second, silent: true,
			attempts: 1, made: []string{"shop"},
			end: func(j *job) error { return errors.Join(j.ended(core.OutcomeFailed, notDone), j.rows("unknown")) },
		},
		"a payment that is done, without a result": { // the owner knows the key, and not any more what became of the call
			first: "pay>shop:10", again: "pay>shop:10", gone: all, takes: 30 * time.Second,
			owner: func() (port.CloseOutcome, error) {
				return port.CloseOutcome{State: port.CloseDone, Result: port.ToolResult{Status: port.ToolKeyExpired}}, nil
			},
			attempts: 1, made: []string{"shop"},
			end: func(j *job) error { return errors.Join(j.ended(core.OutcomeFailed, notDone), j.rows("unknown")) },
		},
		"a run that was stopped": {
			first: "set>item:blue", again: "set>item:blue", gone: all, stop: true, attempts: 1, made: []string{"item"},
			end: func(j *job) error { return j.ended(core.OutcomeStopped, notDone) },
		},
		"nothing was changed": { // the run just begins once more
			first: "look>1", again: "look>1", gone: all, attempts: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 8*time.Minute, []fake.Tool{looks(0), sets(0), pays(c.takes), sends()}, func(r *rig) func() error {
				r.owner = c.owner
				if c.silent {
					r.w.OnPoint("b", "recovery/close-key", kernel.Fail())
				}
				r.add("a", 1)
				j := r.place(core.PriorityOrdered, r.answer(c.first), slow(r.answer("look>1"), 10*time.Second))
				j.again = []fake.Answer{r.answer(c.again), r.answer("look>1"), r.answer(allDone)}
				j.repeats()
				r.when(func() bool { return len(r.asked) == 2 || c.takes > 0 && len(r.asked) == 1 }, 2*time.Second, func() {
					r.w.Kill("a")
					j.lose(c.gone)
					if c.stop {
						j.stop()
					}
					r.add("b", 2)
				})
				return func() error {
					end := c.end
					if end == nil {
						end = func(j *job) error { return j.ended(finished, core.OrderDone) }
					}
					if err := errors.Join(r.sound(), end(j)); err != nil {
						return err
					}
					var made []string
					for target := range r.made() {
						made = append(made, target)
					}
					if slices.Sort(made); len(j.runs) != c.attempts || !slices.Equal(made, c.made) {
						return fmt.Errorf("%d attempts and the changes %v, want %d and %v", len(j.runs), made, c.attempts, c.made)
					}
					return nil
				}
			})
		})
	}
}

// The owner of a change answers only after everybody has given up asking. The change is made once all the same: the run that
// lost its answer does not go on, and the next attempt gets the result of the first call as soon as the owner gives it (FG58).
func TestOwnerAnswersLate(t *testing.T) {
	const takes = 10 * time.Second
	for name, c := range map[string]struct {
		call     string
		attempts int // so many there are when nobody knows what became of the change
		stands   func(j *job) error
		goesOn   func(j *job)
	}{
		"an item": { // the next attempt begins by itself, makes the same call and parks
			"set>item", 2, func(j *job) error { return j.parked(core.ParkChangeUnknown) }, (*job).resume,
		},
		"a payment": { // no attempt follows by itself, until a person opens the order again
			"pay>shop", 1, func(j *job) error { return j.ended(core.OutcomeFailed, core.OrderNotFinished) }, (*job).reopen,
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 5*time.Minute, []fake.Tool{sets(takes), pays(takes)}, func(r *rig) func() error {
				r.owner = func() (port.CloseOutcome, error) { return port.CloseOutcome{}, errors.New("the owner is away") }
				r.add("a", 1)
				j := r.place(core.PriorityOrdered, r.answer(c.call))
				j.repeats()
				r.when(func() bool { return len(r.asked) == 1 }, 2*time.Second, func() {
					r.w.Kill("a")
					j.lose(func(n int) bool { return n > 1 })
					r.add("b", 2)
				})
				waited := errors.New("the run never waited for the owner")
				r.when(func() bool {
					s := j.row().State
					return len(j.runs) == c.attempts && (s == core.RunParked || s == core.RunEnded)
				}, time.Second, func() {
					if waited = c.stands(j); waited == nil {
						r.owner = nil
						c.goesOn(j)
					}
				})
				return func() error {
					if err := errors.Join(r.sound(), waited, j.ended(core.OutcomeFinished, core.OrderDone)); err != nil {
						return err
					}
					if made := r.made(); len(j.runs) != 2 || len(made) != 1 {
						return fmt.Errorf("%d attempts and the changes %v, want 2 and one change", len(j.runs), made)
					}
					return nil
				}
			})
		})
	}
}

// A change that may be made twice does not end the attempt when its owner gives no answer: the run goes on under its id. The row
// does not say that nothing was made, because nobody said so.
func TestSilentOwnerOfARepeatableChange(t *testing.T) {
	play(t, 5, 2*time.Minute, []fake.Tool{puts(0)}, func(r *rig) func() error {
		r.w.OnPoint("a", "engine/journal", kernel.Delay(time.Minute).OnlyNth(2)) // the answer, whose row is written
		r.w.OnPoint("b", "recovery/close-key", kernel.Fail())
		r.w.OnPoint("b", "engine/close-key", kernel.Fail()) // the engine asks once more
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("put>page"))
		r.when(func() bool { return len(j.changes()) == 1 }, time.Second, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		return func() error {
			if made := r.made(); made["page"] != 1 || len(j.runs) != 1 {
				return fmt.Errorf("%d attempts and the changes %v", len(j.runs), made)
			}
			return errors.Join(j.ended(core.OutcomeFinished, core.OrderDone), j.rows("done", "unknown"))
		}
	})
}

// A run that parked and comes back to a journal that lost entries does not begin again under its own id either, also when no
// other copy ever had it. Where no end can be written behind what is left, the run waits for a person.
func TestResumeWithLostJournal(t *testing.T) {
	price := tool("price", core.EffectRepeatableWithKey, core.ScopeInside, 0)
	price.AskPerson = true
	for name, c := range map[string]struct {
		gone func(n int) bool
		end  func(j *job) error
	}{
		"all of it": {
			func(int) bool { return true },
			func(j *job) error { return errors.Join(j.ended(core.OutcomeFinished, core.OrderDone), j.r.sound()) },
		},
		"one entry": {func(n int) bool { return n == 2 }, func(j *job) error { return j.parked(core.ParkJournalUnavailable) }},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, []fake.Tool{sets(0), price}, func(r *rig) func() error {
				r.add("a", 1)
				j := r.place(core.PriorityOrdered, r.answer("set>item"), r.answer("price>item2"))
				j.again = []fake.Answer{r.answer("set>item"), r.answer(allDone)}
				j.repeats()
				r.when(j.is(core.RunParked), time.Second, func() {
					j.lose(c.gone)
					j.approve(digest("price", "item2"))
				})
				return func() error {
					if made := r.made(); len(made) != 1 || made["item"] != 1 {
						return fmt.Errorf("the changes are %v", made)
					}
					return c.end(j)
				}
			})
		})
	}
}

// A run that parked because a journal did not answer comes back to a journal without the answer that had one of its calls.
// Whatever the change row says by then, the call is not taken for one that was never sent: nobody pays twice (FG58).
func TestResumeWithoutTheAnswer(t *testing.T) {
	const long = 3 * time.Minute // the payment is on its way for as long as anybody asks about it
	nobodyKnows := func(j *job) error {
		return errors.Join(j.ended(core.OutcomeFailed, core.OrderNotFinished), j.rows("unknown"))
	}
	for name, c := range map[string]struct {
		takes    time.Duration // how long a payment takes
		noRead   bool          // until the run is parked, recovery cannot read the journal
		noWrite  bool          // until then it can write no entry
		silent   bool          // until then the owner gives no answer
		always   bool          // and none after it
		attempts int
		end      func(j *job) error
	}{
		"recovery wrote that nobody knows": {takes: long, noWrite: true, silent: true, attempts: 1, end: nobodyKnows},
		"recovery never came to the row":   {takes: long, noRead: true, attempts: 1, end: nobodyKnows},
		"nor does the owner ever answer":   {takes: long, noRead: true, silent: true, always: true, attempts: 1, end: nobodyKnows},
		"the payment is done": { // the copy lives, and cannot write the result
			attempts: 2, end: func(j *job) error {
				return errors.Join(j.ended(core.OutcomeFinished, core.OrderDone), j.rows("done"))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 10*time.Minute, []fake.Tool{pays(c.takes)}, func(r *rig) func() error {
				gone := func(n int) bool { return n > 1 }
				dies := c.noRead || c.noWrite
				if r.noRead, r.noWrite = c.noRead, c.noWrite; c.silent {
					r.owner = func() (port.CloseOutcome, error) { return port.CloseOutcome{}, errAway }
				}
				if !dies {
					for n := 3; n < 25; n++ { // the results, for more than half a minute
						r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
					}
				}
				r.add("a", 1)
				j := r.place(core.PriorityOrdered, r.answer("pay>shop:10"))
				j.repeats()
				if dies {
					r.when(func() bool { return len(r.asked) == 1 }, 2*time.Second, func() {
						r.w.Kill("a")
						j.lose(gone)
						r.add("b", 2)
					})
				}
				parked := errors.New("the run never parked")
				r.when(j.is(core.RunParked), time.Second, func() {
					parked = j.parked(core.ParkJournalUnavailable)
					if r.noRead, r.noWrite = false, false; !c.always {
						r.owner = nil
					}
					if !dies {
						j.lose(gone)
					}
					j.resume()
				})
				return func() error {
					if err := errors.Join(r.sound(), parked, c.end(j)); err != nil {
						return err
					}
					if made := r.made(); len(j.runs) != c.attempts || made["shop"] != 1 {
						return fmt.Errorf("%d attempts and the changes %v, want %d and one payment", len(j.runs), made, c.attempts)
					}
					return nil
				}
			})
		})
	}
}

// When the tool gateway gives no plan, nobody knows whether a call works in the sandbox. An item whose answer was lost is then
// not taken for a command: the run does not go on under its own id, and the next attempt gets the result of the first call.
func TestNoPlanForALostCall(t *testing.T) {
	play(t, 5, 5*time.Minute, []fake.Tool{sets(10 * time.Second)}, func(r *rig) func() error {
		r.w.OnPoint("b", "recovery/plan", kernel.Fail())
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("set>item"))
		j.repeats()
		r.when(func() bool { return len(r.asked) == 1 }, 2*time.Second, func() {
			r.w.Kill("a")
			j.lose(func(n int) bool { return n > 1 })
			r.add("b", 2)
		})
		return func() error {
			if err := errors.Join(r.sound(), j.ended(core.OutcomeFinished, core.OrderDone)); err != nil {
				return err
			}
			if made, first := r.made(), j.rowOf(j.runs[0]); len(j.runs) != 2 || made["item"] != 1 || first.Outcome != core.OutcomeFailed {
				return fmt.Errorf("%d attempts, the first one %s, and the changes %v", len(j.runs), first.Outcome, made)
			}
			return nil
		}
	})
}

// The tool gateway does not know the keys of commands in the sandbox, so it is never asked about one: it would say that a
// command which may have run did not. So nobody says what became of a command whose answer is not there. When the rest of the
// journal is there the run goes on all the same.
func TestCommandInSandbox(t *testing.T) {
	for name, c := range map[string]struct {
		lost bool
		rows []string
	}{
		"the journal is lost":      {true, []string{"done", "unknown"}},
		"the answer never came in": {false, []string{"done", "unknown"}},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 2*time.Minute, []fake.Tool{shell()}, func(r *rig) func() error {
				j := r.place(core.PriorityOrdered, r.answer("shell>x"))
				j.again = []fake.Answer{r.answer("shell>x"), r.answer(allDone)}
				j.repeats()
				ready := func() bool { return r.inBox == 1 }
				if !c.lost { // the row is written, and the answer is still on its way
					r.w.OnPoint("a", "engine/journal", kernel.Delay(time.Minute).OnlyNth(2))
					ready = func() bool { return len(j.changes()) == 1 }
				}
				r.add("a", 1)
				r.when(ready, time.Second, func() {
					r.w.Kill("a")
					if c.lost {
						j.lose(func(int) bool { return true })
					}
					r.add("b", 2)
				})
				return func() error {
					var rows []string
					for _, row := range j.changes() {
						rows = append(rows, row.State.String())
					}
					if slices.Sort(rows); !slices.Equal(rows, c.rows) {
						return fmt.Errorf("the rows are %v, want %v", rows, c.rows)
					}
					return errors.Join(j.ended(core.OutcomeFinished, core.OrderDone), r.sound())
				}
			})
		})
	}
}

// A run comes back, and the tool gateway gives no plan for a command that was planned before, or another one than the first time.
// Then nobody goes on under the first key, and its row says at once what is known: a command that a dead copy may have sent is
// unknown, and one in front of which the run parked was never sent. No row of the run stays planned.
func TestAnotherPlanForACommand(t *testing.T) {
	price := tool("price", core.EffectRepeatableWithKey, core.ScopeInside, 0)
	price.AskPerson = true
	noPlan := func(call port.ToolCall) (port.ToolCall, error) {
		if call.Tool == inSandbox {
			return call, errAway
		}
		return call, nil
	}
	otherPlan := func(call port.ToolCall) (port.ToolCall, error) {
		if call.Tool == inSandbox {
			call.Arguments = []byte(arguments("x:in other words"))
		}
		return call, nil
	}
	for name, c := range map[string]struct {
		parks bool // the run parks and comes back; otherwise its copy dies while the command runs
		plan  func(port.ToolCall) (port.ToolCall, error)
		rows  []string
		ran   int
	}{
		"no plan after a death":     {false, noPlan, []string{"unknown"}, 1},
		"another one after a death": {false, otherPlan, []string{"done", "unknown"}, 2},
		"no plan after a park":      {true, noPlan, []string{"done", "refused"}, 0},
		"another one after a park":  {true, otherPlan, []string{"done", "refused"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 5, 10*time.Minute, []fake.Tool{shell(), price}, func(r *rig) func() error {
				r.add("a", 1)
				if c.parks {
					j := r.place(core.PriorityOrdered, r.answer("price>item", "shell>x"))
					r.when(j.is(core.RunParked), time.Second, func() {
						r.plan = c.plan
						j.approve(digest("price", "item"))
					})
				} else {
					r.place(core.PriorityOrdered, r.answer("shell>x"))
					r.when(func() bool { return r.inBox == 1 }, time.Second, func() {
						r.w.Kill("a")
						r.plan = c.plan
						r.add("b", 2)
					})
				}
				return func() error {
					j := r.jobs[0]
					if r.inBox != c.ran {
						return fmt.Errorf("%d commands ran in the sandbox, want %d", r.inBox, c.ran)
					}
					return errors.Join(j.rows(c.rows...), j.ended(core.OutcomeFinished, core.OrderDone), r.sound())
				}
			})
		})
	}
}

// What a run has read is known to the life cycle also when recovery parks or ends the run: the journal says it (FG51).
func TestFlagsOfARunThatRecoveryHolds(t *testing.T) {
	h := &held{}
	if got := h.Flags(); got.PrivateRead || len(got.Hosts) > 0 {
		t.Errorf("a run without a journal has the flags %+v", got)
	}
	for i, c := range []struct {
		kind    journal.Kind
		body    proto.Message
		private bool
		hosts   []string
	}{
		{journal.KindOpen, &journalv1.Open{Start: &journalv1.StartContext{Hosts: []string{"a.example"}}}, false, []string{"a.example"}},
		{journal.KindOpen, &journalv1.Open{}, false, []string{"a.example"}},
		{journal.KindFlags, &journalv1.Flags{Hosts: []string{"c.example"}}, false, []string{"a.example", "c.example"}},
		{journal.KindResults, &journalv1.Results{PrivateRead: true, Hosts: []string{"a.example"}}, true, []string{"a.example", "c.example"}},
		{journal.KindScriptCalls, &journalv1.ScriptCalls{Hosts: []string{"b.example"}}, true, []string{"a.example", "b.example", "c.example"}},
	} {
		h.entries = append(h.entries, journal.Entry{Kind: c.kind, Body: must(journal.EncodeBody(c.kind, c.body))})
		if got := h.Flags(); got.PrivateRead != c.private || !slices.Equal(got.Hosts, c.hosts) {
			t.Errorf("after entry %d, %s: the flags are %+v, want %t and %v", i+1, c.kind, got, c.private, c.hosts)
		}
	}
}

// A person said yes while the run was parked, and the copy that got the run back died before it did anything. The copy that
// takes the run over knows the yes: nobody is asked twice (GR667).
func TestYesBeforeTheDeath(t *testing.T) {
	price := tool("price", core.EffectRepeatableWithKey, core.ScopeInside, 0)
	price.AskPerson = true
	play(t, 5, 10*time.Minute, []fake.Tool{price}, func(r *rig) func() error {
		r.add("a", 1)
		j := r.place(core.PriorityOrdered, r.answer("price>item"))
		r.when(j.is(core.RunParked), time.Second, func() {
			r.w.OnPoint("a", "runstate/BeginRun/answer", kernel.KillHere())
			j.approve(digest("price", "item"))
			r.add("b", 2)
		})
		return func() error {
			if got := j.kinds(j.run()); got != "open answer park open results answer close" || r.made()["item"] != 1 {
				return fmt.Errorf("the journal is %s, the changes are %v", got, r.made())
			}
			return errors.Join(j.ended(core.OutcomeFinished, core.OrderDone), r.sound())
		}
	})
}

// The clock of a dead copy runs for a run that got its place when nobody could begin it. That time counts for nobody, and the
// engine does not begin the run before it was taken out (FG42).
func TestPlacedRun(t *testing.T) {
	play(t, 5, time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() error {
		r.add("a", 1)
		var j *job
		r.at(2*time.Second, func() {
			r.w.Kill("a")
			r.w.OnPoint("b", "recovery/state", kernel.Delay(3*time.Second))
			r.add("b", 2)
		})
		r.at(4*time.Second, func() { j = r.place(core.PriorityOrdered, r.answer("set>item")) })
		return func() error {
			if list := r.db.Intervals(r.org, j.run()); len(list) != 2 || list[0].Held() != 0 || list[1].Held() > time.Second {
				return fmt.Errorf("the run was held in %+v", list)
			}
			return errors.Join(j.ended(core.OutcomeFinished, core.OrderDone), r.sound())
		}
	})
}

// A copy that has to give its shards away while it still looks after their runs takes no other run over, but ends the held
// time of the dead copy for all of them (FG29, FG42). The next copy does the rest.
func TestLeavesInTheMiddle(t *testing.T) {
	const runs, dies = 30, 3 * time.Second
	play(t, 5, 3*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() error {
		r.config = Config{AsksPerSecond: 1}
		r.add("a", 1)
		for i := range runs {
			r.place(core.PriorityOrdered, slow(r.answer("set>"+strconv.Itoa(i)), 8*time.Second))
		}
		r.at(dies, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		var took time.Duration
		r.when(func() bool { return len(r.after(dies)) > 0 }, 2*time.Second, func() {
			told := r.w.Now()
			r.copies[1].drain(func() { took = r.w.Now() - told })
			r.add("c", 3)
		})
		return func() error {
			// The others are told for 3.5 s, and the runs that went on end their turn of 8 s. The rest would take 20 s more.
			if took == 0 || took > 15*time.Second {
				return fmt.Errorf("the copy gave its shards away in %v", took)
			}
			by := map[string]int{}
			for _, q := range r.after(dies) {
				by[q.by]++
			}
			if by["b"] == 0 || by["c"] == 0 || by["b"]+by["c"] != runs {
				return fmt.Errorf("the runs went on at %v", by)
			}
			for i, j := range r.jobs {
				if err := j.ended(core.OutcomeFinished, core.OrderDone); err != nil {
					return err
				}
				if first := r.db.Intervals(r.org, j.run())[0]; first.EndedAt.Sub(began) > dies {
					return fmt.Errorf("job %d was held by the dead copy until %v", i+1, first.EndedAt.Sub(began))
				}
			}
			return r.sound()
		}
	})
}

// Code makes its calls while a call of the last answer runs (TL18). So a run whose journal ends with them asks no model as soon as
// it goes on, and needs no slot for it.
func TestCallsOfCodeAreNoQuestion(t *testing.T) {
	var entries []journal.Entry
	for i, c := range []struct {
		kind journal.Kind
		asks bool
	}{
		{journal.KindOpen, true}, {journal.KindAnswer, false}, {journal.KindScriptCalls, false}, {journal.KindOpen, false}, {journal.KindResults, true},
	} {
		entries = append(entries, journal.Entry{Pos: journal.Pos{Epoch: 1, Number: core.Number(i + 1)}, Kind: c.kind})
		if got := asks(&runstate.RunRow{}, entries); got != c.asks {
			t.Errorf("after the entry %d, %s: a model is asked at once: %t, want %t", i+1, c.kind, got, c.asks)
		}
	}
}

// When the journals are away the runs park, all of them after the time for one: they do not wait one after the other. No held
// time stays open (FG31).
func TestJournalsAreAway(t *testing.T) {
	const runs = 40
	play(t, 3, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() error {
		r.config = Config{AtOnce: 4, JournalFor: 15 * time.Second}
		r.add("a", 1)
		for range runs {
			r.place(core.PriorityOrdered, slow(r.answer("look>1"), time.Hour))
		}
		r.w.OnPoint("b", "recovery/read", kernel.Fail())
		r.at(3*time.Second, func() {
			r.w.Kill("a")
			r.add("b", 2)
		})
		return func() error {
			for i, j := range r.jobs {
				if err := j.parked(core.ParkJournalUnavailable); err != nil {
					return fmt.Errorf("job %d: %w", i+1, err)
				}
				for _, iv := range r.db.Intervals(r.org, j.run()) {
					if iv.Open() {
						return fmt.Errorf("job %d still has a place", i+1)
					}
				}
			}
			if s := r.copies[1].rec.Stats(); s.Parked != runs {
				return fmt.Errorf("the numbers of recovery are %+v", s)
			}
			return nil
		}
	})
}
