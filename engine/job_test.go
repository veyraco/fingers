package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
	"github.com/veyraco/fingers/toolcall"
)

// allDone is what the model says when it is done.
const allDone = "Everything agrees now."

func looks(takes time.Duration) fake.Tool { return tool("look", core.EffectReads, takes) }

func sets(takes time.Duration) fake.Tool {
	return tool("set", core.EffectRepeatableWithKey, takes)
}

// asks returns a changing tool that needs the yes of a person.
func asks() fake.Tool {
	t := tool("setprice", core.EffectRepeatableWithKey, 0)
	t.AskPerson = true
	return t
}

// A job order runs from its place to its close: context, turns, tools, journal, proof (M1).
func TestJobOfTwentyTurns(t *testing.T) {
	play(t, 5, 5*time.Minute, []fake.Tool{looks(200 * time.Millisecond), sets(100 * time.Millisecond)}, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		r.host.Memory.Set(r.org, fake.AgentGardener, []byte("The shop closes at six."))
		j := r.place(nil)
		want := 0
		for i := range 19 {
			id := strconv.Itoa(i)
			parts := []string{"look>a" + id, "look>b" + id}
			switch i % 3 {
			case 1:
				parts = []string{"set>a" + id}
			case 2:
				parts = []string{"look>a" + id, "set>a" + id, "look>b" + id, "set>b" + id}
			}
			for _, p := range parts {
				if strings.HasPrefix(p, "set") {
					want++
				}
			}
			check(r.script.Add(r.says(parts...)))
		}
		check(r.script.Add(r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			j.grows()
			r.ordered()
			if got := r.changes(); len(got) != want || len(r.host.Owner.Changes()) != want {
				t.Errorf("%d changes of %d targets, want %d", len(r.host.Owner.Changes()), len(got), want)
			}
			if sent := j.sent(); len(sent) != 20 || !strings.Contains(sent[0], "closes at six") || !strings.Contains(sent[0], "spring season") {
				t.Errorf("%d requests; the first is %q", len(sent), sent[0])
			}
			if s := m.e.Stats(); s.Started != 1 || s.Ended != 1 || s.Turns != 20 || s.Panics != 0 || s.Dropped != 0 || s.Unsettled != 0 {
				t.Errorf("the engine counted %+v", s)
			}
			if n := len(r.host.Updates.Of(r.org, j.rc.Task)); n != 2*want {
				t.Errorf("%d entries on the task, want a start and a result for each of %d changes", n, want)
			}
			if n := len(r.host.Records.Timings()); n != 20 {
				t.Errorf("%d timing records, want one for each turn", n)
			}
			if held := r.db.Intervals(r.org, j.rc.Run); len(held) != 1 || held[0].EndedAt.IsZero() {
				t.Errorf("the run held its place in %+v", held)
			}
			entries := j.entries()
			last := must(journal.DecodeBody(journal.KindClose, entries[len(entries)-1].Body)).(*journalv1.Close)
			if got := last.GetTotals(); got.GetTurns() != 20 || int(got.GetChanges()) != want {
				t.Errorf("the close entry says %v", got)
			}
		}
	})
}

// A sweep can meet a run that ended after its row was read. It leaves the run alone.
func TestOldRow(t *testing.T) {
	play(t, 3, time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		old := j.row()
		check(r.script.Add(r.says("set>a"), r.says(allDone)))
		r.when("journal close", time.Second, func() { m.e.take(m.e.shard(old.RunShard), old) })
		return func() {
			j.ended(core.OutcomeFinished)
			if s := m.e.Stats(); j.kinds() != "open answer results answer close" || s.Started != 1 || s.Ended != 1 || s.Lost != 0 {
				t.Errorf("the journal is %s, and the engine counted %+v", j.kinds(), s)
			}
		}
	})
}

// The writes of a run are few (FG28): one step for the place, two for each change, one for the end.
func TestSixChangesAreFourteenWrites(t *testing.T) {
	play(t, 3, 2*time.Minute, []fake.Tool{looks(0), sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		before := r.db.Writes().Steps
		check(r.script.Add(r.says("set>1", "set>2"), r.says("look>1", "set>3"), r.says("set>4", "set>5", "set>6"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if n := r.db.Writes().Steps - before; n > 14 {
				t.Errorf("%d writes for six changes, want at most 14", n)
			}
		}
	})
}

// After a stop nothing starts, the results that are there are written, and the attempt closes (FG54, DV-02).
func TestStopBeforeTheNextTool(t *testing.T) {
	play(t, 5, time.Minute, []fake.Tool{sets(3 * time.Second)}, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a", "set>b")))
		r.when("call set", time.Second, func() {
			j.send(journal.SignalStop, 1, "")
			j.wake(WakeSignal)
		})
		return func() {
			j.ended(core.OutcomeStopped)
			if n := r.count("call"); n != 1 {
				t.Errorf("%d calls ran, want one", n)
			}
			if got := j.kinds(); got != "open answer results steer close" {
				t.Errorf("the journal is %s", got)
			}
			if n := strings.Count(j.texts(), texts.Get("loop/aborted.txt")); n != 2 {
				t.Errorf("%d results say that the call was aborted, want 2:\n%s", n, j.texts())
			}
			for _, row := range must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), r.org, j.rc.Order)) {
				if row.State != core.ChangeRefused {
					t.Errorf("the change of %s is %s", row.Target, row.State)
				}
			}
			if s := m.e.Stats(); s.StopsApplied != 1 || s.LongestStop > 3*time.Second {
				t.Errorf("%d stops, the longest took %v", s.StopsApplied, s.LongestStop)
			}
		}
	})
}

// counting is a context hook that does nothing and counts how often it is asked.
type counting struct {
	plainContext
	asked int
}

func (c *counting) BeforeStep(context.Context, ContextRun) error {
	c.asked++
	return nil
}

func (c *counting) OnModelError(context.Context, ContextRun, error, int) (time.Duration, bool, error) {
	c.asked++
	return 0, true, nil
}

// After a stop no compaction starts, not even for an answer that was cut because the window was full (DV-02).
func TestNoCompactionAfterStop(t *testing.T) {
	play(t, 3, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		hook := &counting{}
		r.add("a", 1, Hooks{Context: hook})
		j := r.place(nil)
		full := r.says("look>a")
		full.Stop = dialect.StopMaxOutput
		check(r.script.Add(full))
		r.w.OnPoint("a", "engine/answer", kernel.Delay(2*time.Second)) // the answer is read, and nothing is written yet
		r.when("model", time.Second, func() {
			j.send(journal.SignalStop, 1, "")
			j.wake(WakeSignal)
		})
		return func() {
			j.ended(core.OutcomeStopped)
			if got := j.kinds(); got != "open answer results steer close" || hook.asked != 1 {
				t.Errorf("the journal is %s, and the hook was asked %d times, want once before the request", got, hook.asked)
			}
		}
	})
}

// A tool that is in the middle of a change when the stop comes may finish it. Its answer counts for two seconds; after that
// the owner is asked, and the row never says that nothing was done only because the run was stopped (GR685).
func TestAnswerAfterStop(t *testing.T) {
	outside := tool("send", core.EffectNotRepeatable, 6*time.Second)
	outside.Scope = core.ScopeOutside
	for name, c := range map[string]struct {
		tool    fake.Tool
		result  string
		state   core.ChangeState
		changes int
	}{
		"within two seconds": {tool("send", core.EffectRepeatableWithKey, 2*time.Second), "[ok]", core.ChangeDone, 1},
		"later, inside":      {tool("send", core.EffectRepeatableWithKey, 6*time.Second), "[" + texts.Get("loop/aborted.txt") + "]", core.ChangeRefused, 0},
		"later, outside":     {outside, "[" + texts.Get("loop/aborted.txt") + "]", core.ChangeUnknown, 1},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, time.Minute, []fake.Tool{c.tool}, func(r *rig) func() {
				r.deaf = true
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("send>a")))
				r.when("call send", time.Second, func() {
					j.send(journal.SignalStop, 1, "")
					j.wake(WakeSignal)
				})
				return func() {
					j.ended(core.OutcomeStopped)
					if !strings.Contains(j.texts(), c.result) {
						t.Errorf("the conversation has no result %s:\n%s", c.result, j.texts())
					}
					rows := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), r.org, j.rc.Order))
					if len(rows) != 1 || rows[0].State != c.state {
						t.Errorf("the change rows are %+v, want one that is %s", rows, c.state)
					}
					if n := len(r.host.Owner.Changes()); n != c.changes {
						t.Errorf("%d changes, want %d", n, c.changes)
					}
				}
			})
		})
	}
}

// quitting is a context hook that waits the same time before each try and gives the model up at the try it names.
type quitting struct {
	plainContext
	wait time.Duration
	at   int
}

func (q quitting) OnModelError(_ context.Context, _ ContextRun, _ error, try int) (time.Duration, bool, error) {
	return q.wait, try >= q.at, nil
}

// brokenAnswer is an answer that ends with a lost line behind its parts.
func (r *rig) brokenAnswer(parts ...string) fake.Answer {
	a := r.says(parts...)
	a.Break = errors.New("the line is dead")
	return a
}

// withdrawn collects the ends of messages that take an answer back. It is set before a copy is added.
func (r *rig) withdrawn() *int {
	n := new(int)
	r.watch = func(_ core.RunID, e Event) {
		if e.Stop == dialect.StopWindow && e.Err != "" {
			*n++
		}
	}
	return n
}

// A model step that fails is asked again, before its answer and inside it. A broken answer is thrown away: its message is
// withdrawn, none of its calls runs, and neither the journal nor a later request holds it (FG31).
func TestBrokenStream(t *testing.T) {
	t.Run("behind a sign of life only", func(t *testing.T) {
		play(t, 3, 2*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
			ends := r.withdrawn()
			m := r.add("a", 1, Hooks{})
			j := r.place(nil)
			alive := fake.Answer{Parts: []fake.Part{{Kind: fake.PartRaw, Text: `{"type":"ping"}`}}, Break: errors.New("the line is dead")}
			check(r.script.Add(alive, r.says(allDone)))
			return func() {
				j.ended(core.OutcomeFinished)
				if s := m.e.Stats(); s.ModelRetries != 1 || *ends != 0 || r.count("model") != 2 {
					t.Errorf("%d tries again, %d answers withdrawn, %d steps", s.ModelRetries, *ends, r.count("model"))
				}
				if sent := j.sent(); len(sent) != 2 || sent[1] != sent[0] {
					t.Errorf("the requests are %q, want the same one twice", sent)
				}
			}
		})
	})
	play(t, 3, 2*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(
			fake.Answer{Refuse: port.ErrBusy{RetryAfter: 2 * time.Second}}, fake.Answer{Break: errors.New("the line is dead")},
			r.says("set>a"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if s := m.e.Stats(); s.ModelRetries != 2 || r.count("model") != 4 || len(r.changes()) != 1 {
				t.Errorf("%d tries again, %d steps, changes %v", s.ModelRetries, r.count("model"), r.changes())
			}
		}
	})
	for name, parts := range map[string][]string{
		"behind the first text":     {"Half an answer"},
		"inside the call of a tool": {"I change it.", "set>a"},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 2*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				ends := r.withdrawn()
				m := r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.brokenAnswer(parts...), r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if s := m.e.Stats(); s.ModelRetries != 1 || *ends != 1 {
						t.Errorf("%d tries again, %d answers withdrawn", s.ModelRetries, *ends)
					}
					if r.count("call") != 0 || r.count("row") != 0 || r.count("journal answer") != 1 {
						t.Errorf("something of the broken answer was used: %q", r.log)
					}
					if sent := j.sent(); len(sent) != 2 || sent[1] != sent[0] {
						t.Errorf("the requests are %q, want the same one twice", sent)
					}
					if got := j.texts(); strings.Contains(got, parts[0]) {
						t.Errorf("the conversation holds the broken answer:\n%s", got)
					}
				}
			})
		})
	}
	t.Run("three times, and another model is there", func(t *testing.T) {
		play(t, 3, 2*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
			ends := r.withdrawn()
			r.add("a", 1, Hooks{Context: quitting{wait: time.Second, at: 3}})
			j := r.place(nil, fake.ModelOpenAI(), fake.ModelAnthropic())
			check(r.script.Add(r.brokenAnswer("set>a"), r.brokenAnswer("set>b"), r.brokenAnswer("Half"), r.says(allDone)))
			return func() {
				j.ended(core.OutcomeFinished)
				if got := r.asked(); got != "small-1 small-1 small-1 large-1" || *ends != 3 {
					t.Errorf("the steps asked %s, %d answers withdrawn", got, *ends)
				}
				if r.count("call") != 0 {
					t.Errorf("a call of a broken answer ran: %q", r.log)
				}
			}
		})
	})
	t.Run("three times, and no other model", func(t *testing.T) {
		play(t, 3, 2*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
			ends := r.withdrawn()
			r.add("a", 1, Hooks{Context: quitting{wait: time.Second, at: 3}})
			j := r.place(nil)
			check(r.script.Add(r.brokenAnswer("set>a"), r.brokenAnswer("set>b"), r.brokenAnswer("Half")))
			return func() {
				j.parked(core.ParkProviderDown)
				if r.count("model") != 3 || *ends != 3 || r.count("call") != 0 || r.count("journal answer") != 0 {
					t.Errorf("%d answers withdrawn: %q", *ends, r.log)
				}
			}
		})
	})
	t.Run("a person stops the run in the wait", func(t *testing.T) {
		play(t, 3, 5*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
			ends := r.withdrawn()
			r.add("a", 1, Hooks{Context: quitting{wait: time.Minute, at: 5}})
			j := r.place(nil)
			check(r.script.Add(r.brokenAnswer("set>a")))
			r.when("model", 5*time.Second, func() {
				j.send(journal.SignalStop, 1, "")
				j.wake(WakeSignal)
			})
			return func() {
				j.ended(core.OutcomeStopped)
				if r.count("model") != 1 || *ends != 1 || r.count("call") != 0 {
					t.Errorf("%d answers withdrawn: %q", *ends, r.log)
				}
			}
		})
	})
	t.Run("the account is used up", func(t *testing.T) {
		play(t, 2, time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
			ends := r.withdrawn()
			r.add("a", 1, Hooks{})
			j := r.place(nil)
			broken := r.says("Half", "set>a")
			broken.Break = port.ErrCapReached{Started: true}
			check(r.script.Add(broken))
			return func() {
				j.parked(core.ParkModelConnection)
				if *ends != 1 || r.count("call") != 0 || r.count("journal answer") != 0 {
					t.Errorf("%d answers withdrawn: %q", *ends, r.log)
				}
			}
		})
	})
	t.Run("the thrown away tokens use up the budget", func(t *testing.T) {
		play(t, 3, 2*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
			check(r.limits.Set(r.org, port.LimitTokens, 100, 1, 1)) // 110 for each answer
			ends := r.withdrawn()
			r.add("a", 1, Hooks{})
			j := r.place(nil)
			check(r.script.Add(r.brokenAnswer("Half", "set>a"), r.says(allDone)))
			return func() {
				j.ended(core.OutcomeLimit)
				if n := len(j.sent()); n != 2 || *ends != 1 || r.count("call") != 0 || r.script.Left() != 1 {
					t.Errorf("%d requests, %d answers withdrawn: %q", n, *ends, r.log)
				}
			}
		})
	})
}

// What a run used up ends it at the end of a turn, and the model is told once at 80 percent (FG45).
func TestLimits(t *testing.T) {
	for name, set := range map[string]func(r *rig){
		"turns":  func(r *rig) { r.config.Turns = 10 },
		"tokens": func(r *rig) { check(r.limits.Set(r.org, port.LimitTokens, 1000, 1, 1)) }, // 110 for each answer
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 2*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
				set(r)
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				for i := range 12 {
					check(r.script.Add(r.says("look>" + strconv.Itoa(i))))
				}
				return func() {
					j.ended(core.OutcomeLimit)
					limit := prompt.TurnLimit
					if name == "tokens" {
						limit = prompt.TokenLimit
					}
					notice := string(prompt.LimitNotice(limit, 80).Text)
					sent := j.sent()
					if len(sent) != 10 {
						t.Fatalf("%d turns, want 10", len(sent))
					}
					if n := strings.Count(j.texts(), notice); n != 1 {
						t.Errorf("the notice stands there %d times", n)
					}
					if strings.Contains(sent[7], notice[:20]) || !strings.Contains(sent[8], notice[:20]) {
						t.Error("the notice is not in the ninth request, or came earlier")
					}
					j.grows()
				}
			})
		})
	}
}

// The same call with the same result: a warning at the third, the end at the fifth (FG47).
func TestRepeatedCall(t *testing.T) {
	play(t, 2, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		for range 6 {
			check(r.script.Add(r.says("look>same")))
		}
		return func() {
			j.ended(core.OutcomeLimit)
			if n := r.count("call look"); n != 5 || !strings.Contains(j.texts(), "3 in a row to look") {
				t.Errorf("%d calls:\n%s", n, j.texts())
			}
		}
	})
}

// The held time runs from the place to its end. Calls that run together count once (FG41).
func TestHeldTime(t *testing.T) {
	play(t, 3, 2*time.Minute, []fake.Tool{looks(5 * time.Second), sets(5 * time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		slow := r.says("look>a", "look>b", "look>c", "set>d")
		slow.Wait = 10 * time.Second
		check(r.script.Add(slow, r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			held := r.db.Intervals(r.org, j.rc.Run)
			if len(held) != 1 || held[0].Held() < 20*time.Second || held[0].Held() > 24*time.Second {
				t.Errorf("the place was held for %+v, want 20 s and a little", held)
			}
			first := r.host.Records.Timings()[0]
			if first.ModelMillis < 10_000 || first.ModelMillis > 11_000 || first.ToolMillis < 10_000 || first.ToolMillis > 11_500 {
				t.Errorf("the first turn: %d ms of the model, %d ms of tools; want 10 s and 10 s", first.ModelMillis, first.ToolMillis)
			}
		}
	})
}

// A run that asks a person keeps its place for three minutes or a tenth of the time it has left, and then parks. The yes
// runs the call in the same turn, whenever it comes (S-101, U18).
func TestApproval(t *testing.T) {
	for name, c := range map[string]struct {
		limit int32
		hold  time.Duration
	}{"a tenth of the time": {600, time.Minute}, "three minutes": {7200, 3 * time.Minute}} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 40*time.Minute, []fake.Tool{looks(0), asks()}, func(r *rig) func() {
				life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
				life.m = r.add("a", 1, Hooks{Lifecycle: life})
				j := r.place(func(o *runstate.OrderRow) { o.CapActiveSeconds = c.limit })
				check(r.script.Add(r.says("look>a", "setprice>a", "look>b"), r.says(allDone)))
				r.when("park approval", 20*time.Minute, func() {
					j.parked(core.ParkApproval)
					r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
					j.resume()
				})
				return func() {
					j.ended(core.OutcomeFinished)
					j.grows()
					if got := j.kinds(); got != "open answer results park open results answer close" {
						t.Errorf("the journal is %s", got)
					}
					held := r.db.Intervals(r.org, j.rc.Run)
					if len(held) != 2 {
						t.Fatalf("the place was held in %+v", held)
					}
					if d := held[0].Held() - c.hold; d < -3*time.Second || d > 3*time.Second {
						t.Errorf("the run kept its place for %v, want %v", held[0].Held(), c.hold)
					}
					if held[1].Held() > 5*time.Second {
						t.Errorf("the second stretch took %v", held[1].Held())
					}
					if r.count("model") != 2 || r.changes()["a"] != 1 {
						t.Errorf("%d model steps, changes %v", r.count("model"), r.changes())
					}
				}
			})
		})
	}
	t.Run("a quick yes", func(t *testing.T) {
		play(t, 3, 10*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
			m := r.add("a", 1, Hooks{})
			j := r.place(nil)
			check(r.script.Add(r.says("setprice>a", "setprice>b"), r.says(allDone)))
			yes := func(id string) {
				r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", id)})
				if m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: digest("setprice", "other")}) || !m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: digest("setprice", id)}) {
					t.Errorf("the run does not ask about %s", id)
				}
			}
			r.when("journal answer", 30*time.Second, func() { yes("a") })
			r.when("call setprice", 30*time.Second, func() { yes("b") })
			return func() {
				j.ended(core.OutcomeFinished)
				if r.count("park") != 0 || len(r.changes()) != 2 || len(r.host.Owner.Changes()) != 2 {
					t.Errorf("%d parks, changes %v", r.count("park"), r.changes())
				}
			}
		})
	})
}

// A parked run that is stopped closes without a place; a message to it is applied when it goes on (S-072).
func TestSignalsOfParkedRun(t *testing.T) {
	play(t, 3, 20*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("setprice>a")))
		r.when("park approval", time.Minute, func() { j.send(journal.SignalStop, 1, "") }) // no wake: a sweep finds it
		return func() {
			j.ended(core.OutcomeStopped)
			if got := j.kinds(); got != "open answer park steer close" {
				t.Errorf("the journal is %s", got)
			}
			if n := len(r.db.Intervals(r.org, j.rc.Run)); n != 1 {
				t.Errorf("the run held a place %d times, want once", n)
			}
			if len(r.changes()) != 0 {
				t.Error("the change was made")
			}
		}
	})
	play(t, 3, 40*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		check(r.script.Add(r.says("setprice>a"), r.says(allDone)))
		r.when("park approval", time.Minute, func() {
			j.send(journal.SignalSteer, 1, "Take the blue ones.")
			j.wake(WakeSignal)
		})
		r.when("park approval", 5*time.Minute, func() {
			j.parked(core.ParkApproval)
			if r.count("journal steer") != 0 {
				t.Error("the message was applied while the run was parked")
			}
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			j.grows()
			if got := j.kinds(); got != "open answer park open results steer answer close" {
				t.Errorf("the journal is %s", got)
			}
			if sent := j.sent(); !strings.Contains(sent[len(sent)-1], "Take the blue ones.") {
				t.Error("the model never read the message")
			}
			if row := j.row(); row.SignalApplied != 1 {
				t.Errorf("the row says that %d signals were applied", row.SignalApplied)
			}
		}
	})
}

// A run that is stopped while it is parked still says what it has read. It never gets a place again, so only its journal
// knows (FG51).
func TestFlagsOfParkedRunThatIsStopped(t *testing.T) {
	look := looks(0)
	look.Do = func([]byte) port.ToolResult {
		return port.ToolResult{Body: []byte("the list"), Private: true, Hosts: []string{"example.com"}}
	}
	play(t, 3, 20*time.Minute, []fake.Tool{look, asks()}, func(r *rig) func() {
		var seen []runstate.Flags
		life := &proving{r: r, failed: func(run Run) { seen = append(seen, run.Flags()) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a"), r.says("setprice>a")))
		r.when("park approval", time.Minute, func() { j.send(journal.SignalStop, 1, "") })
		return func() {
			j.ended(core.OutcomeStopped)
			if len(seen) != 1 || !seen[0].PrivateRead || !slices.Equal(seen[0].Hosts, []string{"example.com"}) {
				t.Errorf("the life cycle reads the flags %+v, want private data and example.com once", seen)
			}
		}
	})
}

// A message to a run at work stands behind the results of the turn in which it came.
func TestSteer(t *testing.T) {
	play(t, 5, time.Minute, []fake.Tool{sets(3 * time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a", "set>b"), r.says(allDone)))
		r.when("call set", time.Second, func() {
			j.send(journal.SignalSteer, 1, "Take the blue ones.")
			j.wake(WakeSignal)
		})
		return func() {
			j.ended(core.OutcomeFinished)
			j.grows()
			if got := j.kinds(); got != "open answer results steer answer close" || len(r.changes()) != 2 {
				t.Errorf("the journal is %s, changes %v", got, r.changes())
			}
		}
	})
}

// A message that was applied is not applied again: not when the next message brings the whole list back to a run that was
// parked or went to another copy, and not when a sweep lists it while the run still reads its journal (S-072).
func TestMessageIsAppliedOnce(t *testing.T) {
	const first, second = "Take the blue ones.", "Leave the red ones."
	tools := []fake.Tool{sets(3 * time.Second), looks(3 * time.Second), tool("wait", core.EffectReads, 3*time.Second), asks()}
	for name, c := range map[string]struct{ parks, slow bool }{
		"after a park":                      {parks: true},
		"a sweep while the journal is read": {parks: true, slow: true},
		"on another copy":                   {},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 20*time.Minute, tools, func(r *rig) func() {
				life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "x")) }}
				life.m = r.add("a", 1, Hooks{Lifecycle: life})
				between := "wait>x"
				if c.parks {
					between = "setprice>x"
				}
				j := r.place(nil)
				check(r.script.Add(r.says("set>a"), r.says(between), r.says("look>b"), r.says(allDone)))
				r.when("call set", time.Second, func() {
					j.send(journal.SignalSteer, 1, first)
					j.wake(WakeSignal)
				})
				if c.parks {
					r.when("park approval", time.Minute, func() {
						if c.slow {
							r.w.OnPoint("a", "engine/read", kernel.Delay(5*time.Second))
						}
						r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "x")})
						j.resume()
					})
				} else {
					r.when("call wait", time.Second, func() {
						r.w.Kill("a")
						r.add("b", 2, Hooks{})
					})
				}
				r.when("call look", time.Second, func() {
					j.send(journal.SignalSteer, 2, second)
					j.wake(WakeSignal)
				})
				return func() {
					j.ended(core.OutcomeFinished)
					j.grows()
					sent := j.sent()
					for _, text := range []string{first, second} {
						if kept, read := strings.Count(j.texts(), text), strings.Count(sent[len(sent)-1], text); kept != 1 || read != 1 {
							t.Errorf("%q stands %d times in the journal and %d times in the last request, want once", text, kept, read)
						}
					}
					if n := r.count("journal steer"); n != 2 {
						t.Errorf("%d steer entries, want one for each message", n)
					}
					if row := j.row(); row.SignalApplied != 2 {
						t.Errorf("the row says that %d signals were applied", row.SignalApplied)
					}
				}
			})
		})
	}
}

// A stop that comes while the run store is away ends the write of the plan too. The run closes as stopped once the store is
// back, and does not try for ever in a context that has ended (FG54).
func TestStopWhileStoreIsAway(t *testing.T) {
	play(t, 3, 5*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a")))
		for n := 4; n <= 10; n++ { // the run begins with three steps, and then no step works for about five seconds
			r.w.OnPoint("a", "engine/state", kernel.Fail().OnlyNth(n))
		}
		r.when("journal answer", time.Second, func() {
			j.send(journal.SignalStop, 1, "")
			j.wake(WakeSignal)
		})
		return func() {
			j.ended(core.OutcomeStopped)
			if got := j.kinds(); got != "open answer results steer close" {
				t.Errorf("the journal is %s", got)
			}
			if r.count("row set planned") != 0 || r.count("call") != 0 {
				t.Errorf("the plan was written, or a call ran without it: %q", r.log)
			}
			if n := strings.Count(j.texts(), texts.Get("loop/aborted.txt")); n != 1 {
				t.Errorf("%d results say that the call was aborted, want one", n)
			}
			if s := m.e.Stats(); s.StopsApplied != 1 || s.LongestStop > 10*time.Second {
				t.Errorf("%d stops, the longest took %v", s.StopsApplied, s.LongestStop)
			}
		}
	})
}

// A stop of a parked run is not lost with the copy that carries it out: wherever that copy dies, another one ends the run, and
// the journal is closed once (F-13).
func TestStopOfParkedRunOutlivesItsCopy(t *testing.T) {
	for name, c := range map[string]struct {
		point string
		nth   int
		kinds string
		lives bool
	}{
		"after the stop entry": {point: "engine/journaled", nth: 1, kinds: "open answer park steer open close"},
		// The row never says that the stop was applied. If it did, nobody would look at the run after this point.
		"after the acknowledgement": {point: "runstate/AckSignals/answer", nth: 1, kinds: "open answer park steer close", lives: true},
		"after the close entry":     {point: "engine/journaled", nth: 2, kinds: "open answer park steer close"},
		"before the end":            {point: "runstate/EndRun", nth: 1, kinds: "open answer park steer close"},
		"after the end":             {point: "runstate/EndRun/answer", nth: 1, kinds: "open answer park steer close"},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 10*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("setprice>a")))
				r.when("park approval", time.Minute, func() {
					r.w.OnPoint("a", c.point, kernel.KillHere().OnlyNth(c.nth)) // counted from now on
					j.send(journal.SignalStop, 1, "")                           // no wake: a sweep finds it
				})
				r.when("park approval", 2*time.Minute, func() { r.add("b", 2, Hooks{}) })
				return func() {
					j.ended(core.OutcomeStopped)
					if got := j.kinds(); got != c.kinds {
						t.Errorf("the journal is %s, want %s", got, c.kinds)
					}
					if r.w.Killed("a") == c.lives {
						t.Errorf("the first copy lives: %t, want %t", !c.lives, c.lives)
					}
					if n := len(r.db.Intervals(r.org, j.rc.Run)); n != 1 || len(r.changes()) != 0 {
						t.Errorf("the run held a place %d times and made the changes %v", n, r.changes())
					}
				}
			})
		})
	}
}

// Runs that are no real work change nothing and write nothing on a task (RC73, S-047).
func TestNoRealWork(t *testing.T) {
	for name, change := range map[string]func(*runstate.OrderRow){
		"eval":       func(o *runstate.OrderRow) { o.RunKind = core.RunKindEval },
		"playground": func(o *runstate.OrderRow) { o.RunKind = core.RunKindPlayground },
		"trial":      func(o *runstate.OrderRow) { o.Kind = core.OrderKindTrial },
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(change)
				check(r.script.Add(r.says("set>a"), r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if len(r.host.Owner.Changes()) != 0 || len(r.host.Tools.StandIns()) != 1 {
						t.Errorf("%d changes, %d stand-ins", len(r.host.Owner.Changes()), len(r.host.Tools.StandIns()))
					}
					if n := len(r.host.Updates.Of(r.org, j.rc.Task)); n != 0 {
						t.Errorf("%d entries on the task", n)
					}
				}
			})
		})
	}
}

// Whatever happens to the copy that runs a job, the job ends, and every change was made once (FG29, FG30, FG59).
func TestAnotherCopyGoesOn(t *testing.T) {
	seeds := 60
	if testing.Short() {
		seeds = 10
	}
	moved := 0
	play(t, seeds, 6*time.Minute, []fake.Tool{looks(300 * time.Millisecond), sets(400 * time.Millisecond)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		r.add("b", 2, Hooks{})
		j := r.place(nil)
		for i := range 5 {
			id := strconv.Itoa(i)
			check(r.script.AddFor(j.rc.Run, r.says("set>a"+id, "look>"+id, "set>b"+id)))
		}
		// A step whose answer was lost with its copy is asked again, so there are answers left for it.
		check(r.script.AddFor(j.rc.Run, r.says(allDone), r.says(allDone), r.says(allDone)))
		what, later := r.w.Rand().IntN(3), time.Duration(r.w.Rand().IntN(8000))*time.Millisecond
		r.when("model", later, func() {
			for _, m := range r.copies {
				if _, holds := m.k.Fence(j.row().RunShard); !holds {
					continue
				}
				switch what {
				case 0:
					r.w.Kill(m.name)
				case 1:
					r.w.Freeze(m.name, 15*time.Second)
				case 2:
					m.drain()
				}
			}
		})
		return func() {
			j.ended(core.OutcomeFinished)
			j.grows()
			for target, n := range r.changes() {
				if n != 1 {
					t.Errorf("%s was changed %d times", target, n)
				}
			}
			if last := j.row().LastEpoch; last > 1 {
				moved++
			}
		}
	})
	if moved < seeds/3 {
		t.Errorf("only %d of %d runs changed their copy", moved, seeds)
	}
}

// The yes that a person gave while the run was parked is not lost with the copy that got the run back: the next one reads it
// again. It counts once: when a call used it, no second call passes on it because it looks the same (GR667).
func TestYesAfterTakeover(t *testing.T) {
	for name, c := range map[string]struct {
		answers [][]string
		yes     []string // what the person said yes to
		looked  bool     // the first copy dies in the call that looks, and not when it gets the run
		parks   int
		kinds   string
	}{
		"nothing was done with it": {
			answers: [][]string{{"setprice>a"}}, yes: []string{"a"}, parks: 1, kinds: "open answer park open results answer close",
		},
		"a call used it": {
			answers: [][]string{{"setprice>a", "look>b", "setprice>a"}}, yes: []string{"a"}, looked: true, parks: 2,
			kinds: "open answer park open open results results park",
		},
		"the turn before used it": {
			answers: [][]string{{"setprice>a"}, {"look>b", "setprice>a"}}, yes: []string{"a"}, looked: true, parks: 2,
			kinds: "open answer park open results answer open results park",
		},
		"the next turn has one of its own": {
			answers: [][]string{{"setprice>a"}, {"look>b", "setprice>b"}}, yes: []string{"a", "b"}, looked: true, parks: 1,
			kinds: "open answer park open results answer open results answer close",
		},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, 15*time.Minute, []fake.Tool{asks(), looks(5 * time.Second)}, func(r *rig) func() {
				var said []core.Digest
				for _, id := range c.yes {
					said = append(said, digest("setprice", id))
				}
				yes := func(run Run) { run.Approve(said...) }
				one, two := &proving{r: r, resumed: yes}, &proving{r: r, resumed: yes}
				one.m = r.add("a", 1, Hooks{Lifecycle: one})
				j := r.place(nil)
				for _, parts := range c.answers {
					check(r.script.Add(r.says(parts...)))
				}
				check(r.script.Add(r.says(allDone)))
				r.when("park approval", time.Minute, func() {
					if !c.looked {
						r.w.OnPoint("a", "runstate/BeginRun/answer", kernel.KillHere())
					}
					for _, d := range said {
						r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: d})
					}
					j.resume()
				})
				if c.looked {
					r.when("call look", 2*time.Second, func() { r.w.Kill("a") })
				}
				test := r.w.Runtime("test")
				test.Go("next", func() {
					for !r.w.Killed("a") {
						test.Sleep(time.Second)
					}
					two.m = r.add("b", 2, Hooks{Lifecycle: two})
				})
				return func() {
					if got := j.kinds(); got != c.kinds || r.count("park") != c.parks || !maps.Equal(r.changes(), once(c.yes)) {
						t.Errorf("the journal is %s after %d parks, and the changes are %v", got, r.count("park"), r.changes())
					}
				}
			})
		})
	}
}

// once has every id one time.
func once(ids []string) map[string]int {
	out := map[string]int{}
	for _, id := range ids {
		out[id] = 1
	}
	return out
}

// A run whose journal lost confirmed entries does not go on, and does not begin again as if it were new. Without somebody
// who can end it, it parks once more (FG27, FG58).
func TestJournalWithoutItsEntries(t *testing.T) {
	for name, gone := range map[string]func(i int) bool{
		"all of them": func(int) bool { return true },
		"the middle":  func(i int) bool { return i == 1 },
		"the end":     func(i int) bool { return i > 0 },
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 2, 10*time.Minute, []fake.Tool{asks()}, func(r *rig) func() {
				r.add("a", 1, Hooks{Recovery: noRecovery{}})
				j := r.place(nil)
				check(r.script.Add(r.says("setprice>a"), r.says("setprice>a")))
				r.when("park approval", time.Minute, func() {
					ctx := context.Background()
					var all []journal.Entry
					check(r.kept.Read(ctx, j.ref, journal.Pos{}, func(e journal.Entry) error {
						all = append(all, e)
						return nil
					}))
					check(r.kept.Drop(ctx, j.ref))
					for i, e := range all {
						if !gone(i) {
							check(r.kept.Append(ctx, j.ref, e))
						}
					}
					j.resume()
				})
				return func() {
					j.parked(core.ParkJournalUnavailable)
					if r.count("model") != 1 || r.count("call") != 0 {
						t.Errorf("the run went on: %q", r.log)
					}
				}
			})
		})
	}
}

// panicking is a hook with a fault.
type panicking struct {
	noCallHook
	at core.RunID
}

func (p *panicking) Before(ctx context.Context, r Run, c toolcall.Planned) (*Refusal, error) {
	if r.Context().Run == p.at {
		panic("a fault of the hook")
	}
	return p.noCallHook.Before(ctx, r, c)
}

// A panic ends the attempt of its run, and no other run notices it. In a tool or in a listener it does not even end that
// (DV-10, DV-11, DV-13).
func TestPanicEndsOneRun(t *testing.T) {
	broken := tool("broken", core.EffectReads, 0)
	broken.Do = func([]byte) port.ToolResult { panic("a fault of the tool") }
	play(t, 3, time.Minute, []fake.Tool{looks(0), sets(0), broken}, func(r *rig) func() {
		hook := &panicking{}
		var bad, good, loud *job
		r.watch = func(run core.RunID, e Event) {
			if run == loud.rc.Run && e.Kind == EventToolEnd {
				panic("a fault of the listener")
			}
		}
		r.panics = 4
		m := r.add("a", 1, Hooks{Calls: hook})
		bad, good, loud = r.place(nil), r.place(nil), r.place(nil)
		hook.at = bad.rc.Run
		check(r.script.AddFor(bad.rc.Run, r.says("set>a"), r.says(allDone)))
		check(r.script.AddFor(good.rc.Run, r.says("set>a", "broken>a"), r.says(allDone)))
		check(r.script.AddFor(loud.rc.Run, r.says("look>a", "look>b"), r.says(allDone)))
		return func() {
			bad.ended(core.OutcomeFailed)
			good.ended(core.OutcomeFinished)
			loud.ended(core.OutcomeFinished)
			if s := m.e.Stats(); s.Panics != r.panics { // one in the hook, one in the tool, two in the listener
				t.Errorf("%d panics counted, the last one was %s", s.Panics, s.LastPanic)
			}
		}
	})
}

// Results that are too large for one entry move into objects, and whoever reads the journal gets the same conversation (GR670).
func TestLargeResults(t *testing.T) {
	large := looks(0)
	large.Limit.MaxResultBytes = 900 << 10
	large.Do = func(arguments []byte) port.ToolResult { // nothing that a compression makes small
		random, body := rand.New(rand.NewChaCha8(sha256.Sum256(arguments))), make([]byte, 800<<10)
		for i := range body {
			body[i] = byte(' ' + 3 + random.IntN(56)) // no quote, and nothing that JSON writes in another way
		}
		return port.ToolResult{Body: append(body, arguments...)}
	}
	play(t, 1, 40*time.Minute, []fake.Tool{large, asks()}, func(r *rig) func() {
		life := &proving{r: r, resumed: func(run Run) { run.Approve(digest("setprice", "a")) }}
		life.m = r.add("a", 1, Hooks{Lifecycle: life})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a", "look>b"), r.says("setprice>a"), r.says(allDone)))
		r.when("park approval", time.Minute, func() {
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			j.grows()
			if keys := r.host.Objects.Keys(r.org); len(keys) != 1 || !strings.HasSuffix(keys[0], "/results/1-1") {
				t.Errorf("the objects are %q", keys)
			}
			if text := j.texts(); !strings.Contains(text, arguments("a")) || !strings.Contains(text, arguments("b")) {
				t.Error("a result is missing")
			}
		}
	})
}

// A job does not wait for its memory. The model is told once, and the record says it (FG25).
func TestLateMemory(t *testing.T) {
	play(t, 2, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		r.host.Memory.Set(r.org, fake.AgentGardener, []byte("The shop closes at six."))
		r.host.Memory.Late(5 * time.Second)
		j := r.place(nil)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			j.grows()
			start := must(journal.DecodeBody(journal.KindOpen, j.entries()[0].Body)).(*journalv1.Open).GetStart()
			if !start.GetMemoryLate() || len(start.GetMemoryCore()) != 0 {
				t.Errorf("the start says late %t with a core of %d bytes", start.GetMemoryLate(), len(start.GetMemoryCore()))
			}
			if n := strings.Count(j.texts(), string(prompt.MemoryLate().Text)); n != 1 {
				t.Errorf("the model was told %d times", n)
			}
			if held := r.db.Intervals(r.org, j.rc.Run)[0].Held(); held > 3*time.Second {
				t.Errorf("the run took %v", held)
			}
		}
	})
}

// When memory is short a run that waits for long gives up its conversation, and reads it again when it goes on (FG55).
func TestConversationIsDropped(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{looks(0), asks()}, func(r *rig) func() {
		used := 0.1
		r.config.Memory = func() float64 { return used }
		m := r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a"), r.says("setprice>a"), r.says(allDone)))
		has := func(want bool) {
			if a := m.e.actors()[0]; (a.pieces != nil) != want {
				t.Errorf("the conversation is there: %t, want %t", a.pieces != nil, want)
			}
		}
		r.when("row setprice", 10*time.Second, func() { used = 0.9 })
		r.when("row setprice", 50*time.Second, func() { has(true) })
		r.when("row setprice", 70*time.Second, func() {
			has(false)
			r.host.Tools.Approve(j.rc, port.ToolPlan{Digest: digest("setprice", "a")})
			m.e.Approve(r.org, j.rc.Run, port.Yes{Digest: digest("setprice", "a")})
		})
		return func() {
			j.ended(core.OutcomeFinished)
			j.grows()
			if len(j.sent()) != 3 || len(r.changes()) != 1 {
				t.Errorf("%d requests, changes %v", len(j.sent()), r.changes())
			}
		}
	})
}

// A run whose journal takes no entry parks: nothing that is not recorded goes on (FG27).
func TestJournalUnavailable(t *testing.T) {
	play(t, 2, 10*time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("set>a"), r.says("set>a"), r.says(allDone)))
		for n := 2; n < 24; n++ { // the first entry is written, and then none for more than half a minute
			r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
		}
		r.when("park journal_unavailable", time.Minute, func() {
			j.parked(core.ParkJournalUnavailable)
			if r.count("call") != 0 {
				t.Error("a call ran without its record")
			}
			j.resume()
		})
		return func() {
			j.ended(core.OutcomeFinished)
			if n := len(r.host.Owner.Changes()); n != 1 {
				t.Errorf("%d changes, want one", n)
			}
		}
	})
}

// rows returns the states of the change rows of the order, oldest first.
func (j *job) rows() (states []core.ChangeState) {
	for _, row := range must(j.r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), j.rc.Org, j.rc.Order)) {
		states = append(states, row.State)
	}
	return states
}

// A copy parks a run in front of a call that a dead copy had sent. Its park entry does not say that the call was never sent:
// the owner is asked before the call is made under another key (FG33, FG59).
func TestParkOfAnotherCopy(t *testing.T) {
	pay := tool("pay", core.EffectNotRepeatable, 2*time.Minute)
	pay.Scope = core.ScopeOutside
	play(t, 3, 6*time.Minute, []fake.Tool{pay}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("pay>shop"), r.says(allDone)))
		r.when("call pay", time.Second, func() {
			r.w.Kill("a")
			r.add("b", 2, Hooks{Recovery: noRecovery{}})
		})
		r.when("park", time.Second, j.resume)
		return func() {
			j.parked(core.ParkChangeUnknown)
			if made, rows := r.changes(), j.rows(); r.count("call") != 1 || made["shop"] != 1 || !slices.Equal(rows, []core.ChangeState{core.ChangeUnknown}) {
				t.Errorf("%d calls, the changes are %v and the rows %v", r.count("call"), made, rows)
			}
		}
	})
}

// A dead copy had made a change and written nothing of it. The next copy learns the result from the owner. The row of a change
// outside keeps it, so that a further attempt does not make the change once more (FG58); a row inside keeps none.
func TestARowKeepsWhatTheOwnerSays(t *testing.T) {
	for scope, kept := range map[core.Scope]bool{core.ScopeInside: false, core.ScopeOutside: true} {
		t.Run(scope.String(), func(t *testing.T) {
			send := tool("send", core.EffectRepeatableWithKey, 0)
			send.Scope = scope
			play(t, 3, 5*time.Minute, []fake.Tool{send}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil)
				check(r.script.Add(r.says("send>a"), r.says(allDone)))
				r.w.OnPoint("a", "toolcall/ended", kernel.KillHere())
				r.when("call send", time.Second, func() { r.add("b", 2, Hooks{}) })
				return func() {
					j.ended(core.OutcomeFinished)
					if n := r.count("call"); n != 1 || r.changes()["a"] != 1 {
						t.Errorf("%d calls, and the changes are %v", n, r.changes())
					}
					rows := must(r.db.Connect(core.NewRuntime()).ChangesOfOrder(context.Background(), r.org, j.rc.Order))
					if len(rows) != 1 || rows[0].State != core.ChangeDone || strings.Contains(rows[0].ResultRef, `"text":"ok"`) != kept {
						t.Errorf("the change rows are %+v; the result is kept there: want %t", rows, kept)
					}
				}
			})
		})
	}
}

// A stop that comes before a call starts again does not say that the first try of it changed nothing: what nobody knew before
// the run parked, nobody knows after it (GR685).
func TestStopBeforeAnUnknownCall(t *testing.T) {
	send := tool("send", core.EffectRepeatable, 0)
	send.Scope = core.ScopeOutside
	play(t, 3, 5*time.Minute, []fake.Tool{send}, func(r *rig) func() {
		r.host.Owner.Silence("send", fake.SilentChanged)
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("send>a")))
		for n := 3; n < 25; n++ { // the results, for more than half a minute
			r.w.OnPoint("a", "engine/journal", kernel.Fail().OnlyNth(n))
		}
		r.when("park journal_unavailable", time.Second, func() {
			r.w.OnPoint("a", "toolcall/planned", kernel.Delay(3*time.Second))
			j.resume()
		})
		r.when("park journal_unavailable", 3*time.Second, func() {
			j.send(journal.SignalStop, 1, "")
			j.wake(WakeSignal)
		})
		return func() {
			j.ended(core.OutcomeStopped)
			if rows := j.rows(); r.count("call") != 1 || !slices.Equal(rows, []core.ChangeState{core.ChangeUnknown}) {
				t.Errorf("%d calls, and the rows are %v", r.count("call"), rows)
			}
		}
	})
}

// What stops a run from outside, and how it waits then.
func TestReasonsToPark(t *testing.T) {
	both := []port.ConnectionRef{fake.ModelOpenAI(), fake.ModelAnthropic()}
	for name, c := range map[string]struct {
		do     func(r *rig, j *job)
		refuse error
		models []port.ConnectionRef
		why    core.ParkReason
		note   string // what the park entry tells a person
	}{
		"emergency stop":     {do: func(r *rig, _ *job) { r.host.Definitions.Stop(fake.AgentGardener, "it misbehaves") }, why: core.ParkEmergencyStop},
		"access":             {do: func(r *rig, j *job) { r.host.Access.TakeAway(j.rc.Run, "the owner left") }, why: core.ParkNeedsApprovalAgain},
		"connection removed": {refuse: port.ErrConnectionRemoved{}, why: core.ParkConnectionRemoved},
		"provider off":       {refuse: port.ErrProviderOff{}, why: core.ParkProviderDown},
		// Only a person can help with these three. The run has another model, and does not take its work and cost there.
		"cap reached":    {refuse: port.ErrCapReached{}, models: both, why: core.ParkModelConnection, note: "used up"},
		"sign-in failed": {refuse: port.ErrAuthFailed{}, models: both, why: core.ParkModelConnection, note: "credential"},
		"unknown model":  {refuse: port.ErrUnknownModel{}, models: both, why: core.ParkModelConnection, note: "does not know the model"},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 1, time.Minute, []fake.Tool{looks(2 * time.Second)}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil, c.models...)
				check(r.script.Add(r.says("look>a"), fake.Answer{Refuse: c.refuse, Parts: orElse(c.refuse == nil, fake.Text(allDone))}))
				if c.do != nil {
					r.when("call look", time.Second, func() { c.do(r, j) })
				}
				return func() {
					j.parked(c.why)
					if got := j.kinds(); got != "open answer results park" {
						t.Fatalf("the journal is %s", got)
					}
					if n := r.count("model"); c.refuse != nil && n != 2 {
						t.Errorf("%d model steps (%s), want none after the one that was refused", n, r.asked())
					}
					last := must(journal.DecodeBody(journal.KindPark, j.entries()[3].Body)).(*journalv1.Park)
					if !strings.Contains(last.GetNote(), c.note) {
						t.Errorf("the note is %q, want one with %q", last.GetNote(), c.note)
					}
				}
			})
		})
	}
}

func orElse(ok bool, p fake.Part) []fake.Part {
	if ok {
		return []fake.Part{p}
	}
	return nil
}

// asked names the models of the steps, in their order.
func (r *rig) asked() string {
	var models []string
	for _, req := range r.script.Requests() {
		models = append(models, req.Conn.Model)
	}
	return strings.Join(models, " ")
}

// A provider that is switched off, a route that moved and a connection that is gone are asked once, and then the next model
// of the manifest at once. The conversation goes over to its family (RC74, U81).
func TestNextModel(t *testing.T) {
	for _, refuse := range []error{port.ErrProviderOff{}, port.ErrRouteMoved{}, port.ErrConnectionRemoved{}} {
		t.Run(fmt.Sprintf("%T", refuse), func(t *testing.T) {
			play(t, 2, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil, fake.ModelOpenAI(), fake.ModelAnthropic())
				check(r.script.Add(r.says("look>a"), fake.Answer{Refuse: refuse}, r.says("look>b"), r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if got := r.asked(); got != "small-1 small-1 large-1 large-1" {
						t.Errorf("the steps asked %s", got)
					}
				}
			})
		})
	}
}

// An answer that a limit cut is no finished answer and no broken one: its text and its count stay, none of its calls runs,
// the model is told, and the same request is not sent again (GR314, GR670).
func TestCutAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		model port.ConnectionRef
		text  string // what the model is told
		kinds string
	}{
		"in the middle of a call": {fake.ModelOpenAI(), "engine/output_limit_notice.txt", "open answer answer close"},
		"behind a whole call":     {fake.ModelAnthropic(), "loop/output_limit_skipped.txt", "open answer results answer close"},
	} {
		t.Run(name, func(t *testing.T) {
			play(t, 3, time.Minute, []fake.Tool{sets(0)}, func(r *rig) func() {
				r.add("a", 1, Hooks{})
				j := r.place(nil, c.model)
				cut := r.says("I change it.", "set>a")
				cut.Break = port.ErrCut{Started: true}
				check(r.script.Add(cut, r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					if got := j.kinds(); got != c.kinds {
						t.Fatalf("the journal is %s, want %s", got, c.kinds)
					}
					if r.count("call") != 0 || r.count("row") != 0 || r.count("model") != 2 {
						t.Errorf("a call ran, or the step was asked again: %q", r.log)
					}
					told := strings.ReplaceAll(texts.Get(c.text), "{{name}}", "set")
					if got := j.texts(); !strings.Contains(got, "I change it.") || strings.Count(got, told) != 1 {
						t.Errorf("the conversation is\n%s", got)
					}
					entries := j.entries()
					last := must(journal.DecodeBody(journal.KindClose, entries[len(entries)-1].Body)).(*journalv1.Close)
					if n := last.GetTotals().GetInput(); n != 200 {
						t.Errorf("the attempt counts %d tokens of input, want those of both answers", n)
					}
				}
			})
		})
	}
	t.Run("before it began", func(t *testing.T) {
		play(t, 3, 10*time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
			r.add("a", 1, Hooks{})
			j := r.place(nil, fake.ModelOpenAI(), fake.ModelAnthropic())
			check(r.script.Add(r.says("look>a"), fake.Answer{Refuse: port.ErrCut{}}, r.says(allDone)))
			return func() {
				j.ended(core.OutcomeFailed)
				if n := r.count("model"); n != 2 {
					t.Errorf("%d model steps, want none after the cut one", n)
				}
			}
		})
	})
}

// crediting is a context hook that notes the AI credits of the answer before each request.
type crediting struct {
	plainContext
	seen []port.AICredits
}

func (c *crediting) BeforeStep(_ context.Context, r ContextRun) error {
	c.seen = append(c.seen, r.LastUsage().AICredits)
	return nil
}

// The AI credits of a step come to whoever reads the count of the last answer, and a step without them is not one that used
// none (FP2, K7).
func TestAICreditsOfTheLastStep(t *testing.T) {
	play(t, 1, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		hook := &crediting{}
		r.add("a", 1, Hooks{Context: hook})
		j := r.place(nil)
		first, second := r.says("look>a"), r.says("look>b")
		first.Usage.AICredits, second.Usage.AICredits = port.AICredits{Known: true, Milli: 1500}, port.AICredits{Known: true}
		check(r.script.Add(first, second, r.says("look>c"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if want := []port.AICredits{{}, {Known: true, Milli: 1500}, {Known: true}, {}}; !slices.Equal(hook.seen, want) {
				t.Errorf("the counts say %v, want %v", hook.seen, want)
			}
		}
	})
}

// The manifest says how long a job of this kind usually waits between two requests, and the start entry repeats it. The marks
// of the fixed part ask for the long lifetime only when the usual one would be over by then (FG18, WI36).
func TestUsualGapOfAJob(t *testing.T) {
	for gap, long := range map[uint32]bool{0: false, 60: false, 600: true} {
		t.Run(strconv.Itoa(int(gap)), func(t *testing.T) {
			play(t, 1, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
				r.gap = gap
				r.add("a", 1, Hooks{})
				j := r.place(nil, fake.ModelAnthropic())
				check(r.script.Add(r.says("look>a"), r.says(allDone)))
				return func() {
					j.ended(core.OutcomeFinished)
					for i, req := range r.script.Requests() {
						var sent []byte
						for _, s := range req.Content.Sections {
							sent = append(sent, bytes.Join(s.Data, nil)...)
						}
						if bytes.Contains(sent, []byte(`"ttl":"1h"`)) != long {
							t.Errorf("request %d asks for the long lifetime: %t, want %t", i+1, !long, long)
						}
					}
					body, err := journal.DecodeBody(journal.KindOpen, j.entries()[0].Body)
					if err != nil {
						t.Fatal(err)
					}
					if got := body.(*journalv1.Open).GetStart().GetGapSeconds(); got != gap {
						t.Errorf("the start entry names a gap of %d s", got)
					}
				}
			})
		})
	}
}

// shortening is a context hook that writes a compaction when the conversation is too long, and leaves nothing but the order.
type shortening struct {
	plainContext
	asked int
}

func (s *shortening) OnModelError(_ context.Context, r ContextRun, _ error, _ int) (time.Duration, bool, error) {
	s.asked++
	order := r.Transcript()[:1]
	check(r.Compacted(&journalv1.Compacted{ThroughTurn: 1, Summary: []byte("Short.")}))
	check(r.Pieces().Reset(order))
	return 0, false, nil
}

// A conversation that is too long is asked again once, after the hook made it shorter (FG26, GR645).
func TestTooLong(t *testing.T) {
	refused := fake.Answer{Refuse: port.ErrTooLong{}}
	play(t, 2, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		hook := &shortening{}
		r.add("a", 1, Hooks{Context: hook})
		good, bad := r.place(nil), r.place(nil)
		check(r.script.AddFor(good.rc.Run, r.says("look>a"), refused, r.says(allDone)))
		check(r.script.AddFor(bad.rc.Run, r.says("look>a"), refused, refused, r.says(allDone)))
		return func() {
			good.ended(core.OutcomeFinished)
			bad.ended(core.OutcomeFailed)
			sent := good.sent()
			if len(sent) != 3 || sent[1] == sent[0] || sent[2] != sent[0] {
				t.Errorf("the requests are %q, want the third like the first", sent)
			}
			if n := len(bad.sent()); n != 3 || hook.asked != 2 {
				t.Errorf("%d requests of the other run, and the hook was asked %d times", n, hook.asked)
			}
		}
	})
}

// Tokens that the provider wrote to its cache fill the window like all others: a finished answer without output says then
// that the conversation was too long, and the step is asked again after the hook made it shorter (FG26, GR672).
func TestWindowFullOfCacheWrites(t *testing.T) {
	play(t, 2, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		hook := &shortening{}
		r.add("a", 1, Hooks{Context: hook})
		j := r.place(nil, fake.ModelAnthropic()) // its window has 200,000 tokens
		full := fake.Answer{Stop: dialect.StopMaxOutput, Usage: port.Usage{Input: 100, CacheWrite: 199_900}}
		check(r.script.Add(r.says("look>a"), full, r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if n := len(j.sent()); n != 3 || hook.asked != 1 || !strings.Contains(j.texts(), allDone) {
				t.Errorf("%d requests, and the hook was asked %d times; want the step asked again once:\n%s", n, hook.asked, j.texts())
			}
		}
	})
}

// boxed is a sandbox that notes what is asked of it.
type boxed struct{ log []string }

func (b *boxed) Exec(_ context.Context, _ Run, p port.ToolPlan, _ core.ToolKey) (port.ToolResult, error) {
	b.log = append(b.log, p.Tool)
	return port.ToolResult{
		Status: port.ToolOK, Label: port.LabelInside, Body: []byte("two files"), Private: true, Hosts: []string{"example.com"},
	}, nil
}

func (b *boxed) Flags(_ context.Context, _ Run, private bool, hosts []string) error {
	b.log = append(b.log, fmt.Sprintf("flags %t %s", private, hosts))
	return nil
}

func (b *boxed) EndOfTurn(context.Context, Run) error {
	b.log = append(b.log, "saved")
	return nil
}

func (b *boxed) Release(context.Context, Run) (string, error) {
	b.log = append(b.log, "released")
	return "", nil
}

// Calls that work in the sandbox go to its hook. What they read is told once, files are saved after every turn, and the
// sandbox is given back at the end (S-101, W10).
func TestSandboxHook(t *testing.T) {
	list := tool("list", core.EffectReads, 0)
	list.Sandbox = true
	play(t, 2, time.Minute, []fake.Tool{list}, func(r *rig) func() {
		box := &boxed{}
		r.add("a", 1, Hooks{Sandbox: box})
		j := r.place(nil)
		check(r.script.Add(r.says("list>a", "list>b"), r.says("list>c"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			if got := strings.Join(box.log, ", "); got != "list, list, flags true [example.com], saved, list, saved, saved, released" {
				t.Errorf("the sandbox was asked for: %s", got)
			}
			if p := j.past(); !p.private || len(p.hosts) != 1 {
				t.Errorf("the journal says private %t and hosts %v", p.private, p.hosts)
			}
		}
	})
}

// People who watch see the text in frames of 50 ms, in order. For a run that nobody watches there are none (FG24).
func TestLiveFrames(t *testing.T) {
	play(t, 3, time.Minute, []fake.Tool{looks(time.Second)}, func(r *rig) func() {
		r.add("a", 1, Hooks{})
		seen, alone := r.place(nil), r.place(nil)
		r.host.Live.Watch(seen.rc.Run)
		for _, j := range []*job{seen, alone} {
			last := r.says("Every", "thing ", "agrees", " now", ".")
			last.Gap = 20 * time.Millisecond
			check(r.script.AddFor(j.rc.Run, r.says("look>a"), last))
		}
		return func() {
			seen.ended(core.OutcomeFinished)
			alone.ended(core.OutcomeFinished)
			text, states, seq := "", []string{}, uint64(0)
			frames := r.host.Live.Take(seen.rc.Run)
			for _, data := range frames {
				var f frame
				check(json.Unmarshal(data, &f))
				if f.Version != 1 || f.Seq != seq+1 {
					t.Errorf("frame %+v comes after %d", f, seq)
				}
				seq, text = f.Seq, text+f.Text
				if f.State != "" {
					states = append(states, strings.TrimSpace(fmt.Sprintf("%d %s %s", f.Turn, f.State, f.Tool)))
				}
			}
			if want := "[1 turn 1 tool look 1 tool_end look 2 turn 2 end]"; text != allDone || fmt.Sprint(states) != want {
				t.Errorf("a watcher saw %q and %q", text, states)
			}
			if r.host.Live.Take(alone.rc.Run) != nil {
				t.Error("frames were sent for a run that nobody watches")
			}
		}
	})
}
