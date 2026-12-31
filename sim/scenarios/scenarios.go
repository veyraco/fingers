package scenarios

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	journalmem "github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/shard"
	"github.com/veyraco/fingers/sim/checkers"
	"github.com/veyraco/fingers/sim/kernel"
)

// situation is one scenario before its Worlds are built.
type situation struct {
	name  string
	until time.Duration
	build func(w *kernel.World, s setup, t *tally)
	// reaches is what the seeds must lead to, each in at least one of so many seeds.
	reaches map[string]int
}

// All returns every scenario of the engine (FG30). The command fingers-sim hands them to kernel.Main.
func All() []kernel.Scenario {
	var out []kernel.Scenario
	for _, s := range situations() {
		out = append(out, s.scenario(setup{}, nil))
	}
	return out
}

func (s situation) scenario(in setup, t *tally) kernel.Scenario {
	return kernel.Scenario{Name: s.name, Until: s.until, Build: func(w *kernel.World) { s.build(w, in, t) }}
}

func situations() []situation {
	return []situation{
		{"kill", 70 * time.Second, kill, map[string]int{
			"died: check": 100, "died: build": 100, "died: send": 100, "died: read": 100, "died: answer": 100, "died: tools": 100,
			"died: results": 100, "died: the end": 100, "the next one died too": 100, "a person is asked": 100, "finished": 4,
		}},
		{"freeze", 90 * time.Second, freeze, map[string]int{
			"before the row": 10, "after the row": 10, "at the call": 10, "after the call": 10, "late entries": 100, "finished": 4,
		}},
		{"sleep", 8 * time.Minute, sleep, map[string]int{"moved": 2, "finished": 2}},
		{"journal-lost", 5 * time.Minute, journalLost, map[string]int{
			"another attempt": 4, "a person is asked": 100, "a person is asked after a payment": 20, "nobody knows": 100,
			"told once": 100, "paid another target too": 50, "finished": 4,
			"a person is asked in a sub-job placed anew": 20, "both sub-jobs paid": 40,
			"a sub-job was open when the second attempt was due": 25, "the first sub-job was stopped before it paid": 100,
		}},
		{"primary", 100 * time.Second, primary, map[string]int{"moved": 3, "finished": 2}},
		{"leases", 3 * time.Minute, leases, map[string]int{"moved": 3, "finished": 2}},
		{"close-storm", 100 * time.Second, closeStorm, map[string]int{"died": 4, "finished": 2}},
		{"stop", 45 * time.Second, stop, map[string]int{
			"stopped": 2, "stopped more than 2 s before the last call of an answer": 4, "finished": 100,
			"stopped while the shard was given away": 200,
		}},
		{"stop-order", time.Minute, stopOrder, map[string]int{"signalled": 4, "closed between two attempts": 4, "finished": 4}},
		{"not-begun", 20 * time.Second, notBegun, map[string]int{"ended": 1, "paused": 1, "begun after a pause": 1}},
		{"taken-away", 45 * time.Second, takenAway, map[string]int{
			"parked for an emergency stop": 2, "parked for a right": 2, "with calls of the answer left": 4, "while the shard was given away": 200,
			"finished": 10, "the answer came late": 5,
		}},
		{"kept", keptUntil, keptShards, map[string]int{"kept": 5, "given away after a wait": 10, "served when the shard was kept": 20}},
		{"sandbox-hold", 14 * time.Minute, sandboxHold, map[string]int{"another sandbox": 4, "died": 4, "finished": 2}},
		{"sandbox-save", 100 * time.Second, sandboxSave, map[string]int{"another sandbox": 20, "died": 4, "finished": 2}},
		{"external", 3 * time.Minute, externalLoop, map[string]int{
			"before the entry of the start": 10, "between the entry and the start": 10, "after the start": 10, "the change was made": 10,
		}},
		{"compaction", 100 * time.Second, compaction, map[string]int{"died around the summary": 4, "asked for another summary": 20}},
		{"shards", shardsUntil, shardsMove, map[string]int{"both died": 2, "adopted": 2}},
	}
}

// tally counts what the seeds of a scenario led to. A nil tally counts nothing.
type tally struct {
	mu  sync.Mutex
	of  map[string]int
	top map[string]float64 // the largest value of a number over all seeds
}

func newTally() *tally { return &tally{of: map[string]int{}, top: map[string]float64{}} }

// most keeps a number when it is larger than in the seeds before.
func (t *tally) most(what string, n float64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.top[what] = max(t.top[what], n)
}

func (t *tally) note(what string, yes bool) {
	if t == nil || !yes {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.of[what]++
}

// between draws a time.
func between(w *kernel.World, low, high time.Duration) time.Duration {
	return low + time.Duration(w.Rand().Int64N(int64((high-low)/time.Millisecond)+1))*time.Millisecond
}

func pick[T any](w *kernel.World, from []T) T { return from[w.Rand().IntN(len(from))] }

// notes is what the usual job writes into a file.
const notes = "the first line"

// work places the usual job: every kind of call, changes in three turns, and a file that is read again. Its targets begin with
// the given name.
func (in *installation) work(name string) *job {
	return in.place(core.PriorityOrdered, in.usual(name)...)
}

func (in *installation) usual(name string) []fake.Answer {
	return []fake.Answer{
		in.answer("set>"+name+"-a", "look>1", "put>"+name+"-b"), in.answer("write>notes:" + notes),
		in.answer("pay>"+name+"-c", "set>"+name+"-d"), in.answer("read>notes", "look>2"),
	}
}

// silence makes the payment give no answer in a quarter of the seeds: it was made, or it was lost on its way.
func (in *installation) silence() {
	if how := fake.Silence(in.w.Rand().IntN(8)); how == fake.SilentChanged || how == fake.SilentUnchanged {
		in.host.Owner.Silence("pay", how)
	}
}

// worked checks a usual job when the time is over. It has done everything once and its file is there, or a person is asked about
// the payment, because nobody knows whether it was made (FG33).
func (in *installation) worked(t *tally, name string, j *job) error {
	if err := checkers.OnceEach(in.host.Owner); err != nil {
		return err
	}
	if len(j.runs) != 1 {
		return fmt.Errorf("the order %s had %d attempts", name, len(j.runs))
	}
	if j.asks("pay") {
		t.note("a person is asked", true)
		return nil
	}
	if err := j.ended(core.OutcomeFinished, core.OrderDone); err != nil {
		return err
	}
	want := []string{name + "-a", name + "-b", name + "-c", name + "-d"}
	if made := checkers.Targets(in.host.Owner, j.runs...); !slices.Equal(made, want) {
		return fmt.Errorf("the changes are %v, want %v", made, want)
	}
	if err := j.hasFile("notes", notes); err != nil {
		return err
	}
	t.note("finished", true)
	return nil
}

// hasFile returns an error when the last sandbox of the run does not have this file.
func (j *job) hasFile(path, content string) error {
	boxes := j.in.host.Sandboxes.Of(j.run())
	if len(boxes) == 0 {
		return errors.New("the run never had a sandbox")
	}
	if got := string(boxes[len(boxes)-1].Files[path]); got != content {
		return fmt.Errorf("the last of %d sandboxes has %q in the file %s, want %q", len(boxes), got, path, content)
	}
	return nil
}

// moved reports whether more than one copy held the shard of the job.
func (in *installation) moved(j *job) bool { return len(in.claims.Of(j.row().RunShard)) > 1 }

// steps are the points at which a copy can die, by the steps of docs/architecture/turn.md, and the end of the run. visits is how
// often a run passes them, about.
var steps = []struct {
	name   string
	points []string
	visits int
}{
	{"check", []string{"engine/check"}, 5},
	{"build", []string{"engine/build"}, 5},
	{"send", []string{"engine/send", "model/Step"}, 5},
	{"read", []string{"engine/read", "model/Step/answer"}, 5},
	{"answer", []string{
		"engine/answer", "tools/Plan", "toolcall/planned", "runstate/PlanChanges", "runstate/PlanChanges/answer", "toolcall/written",
		"engine/seal", "engine/journal", "engine/journaled",
	}, 4},
	{"tools", []string{
		"engine/tools", "toolcall/start", "tools/Execute", "tools/Execute/answer", "toolcall/ended", "runstate/SettleChange",
		"runstate/SettleChange/answer", "sandbox/Bind/answer", "sandbox/Exec", "sandbox/Exec/answer",
	}, 4},
	{"results", []string{"engine/results", "engine/journal", "engine/journaled"}, 4},
	{"the end", []string{
		"engine/done", "proof/Check", "lifecycle/state", "runstate/EndRun", "runstate/EndRun/answer", "sandbox/Save/answer",
		"sandbox/Release/answer",
	}, 1},
}

// takeovers are the points at which the copy can die that takes a run over.
var takeovers = []string{
	"runstate/CountTry/answer", "runstate/ClearTries/answer", "recovery/state", "recovery/read", "recovery/journal", "recovery/plan", "recovery/close-key", "runstate/CrashInterval/answer",
	"runstate/PauseInterval/answer",
	"runstate/BeginRun/answer", "tools/CloseKey/answer", "engine/journaled",
}

// kill: a copy dies at any point of any step of a turn (GT9). In a third of the seeds the death of the copy that takes over is
// planned too. It happens in about one seed in nine, because many takeovers never pass the point that was drawn.
func kill(w *kernel.World, s setup, t *tally) {
	plan := w.Rand()
	s.tools = workshop()
	in := install(w, s)
	in.silence()
	var j *job
	begins := between(w, 0, 3*time.Second) // so the renewals of the lease fall anywhere in the run
	in.at(begins, func() { j = in.work("one") })
	step := pick(w, steps)
	w.OnPoint("a", pick(w, step.points), kernel.KillHere().OnlyNth(1+plan.IntN(step.visits)))
	if step.name == "tools" { // there is no point in the middle of a call
		in.at(begins+between(w, 0, 4*time.Second), func() { w.Kill("a") })
	}
	if plan.IntN(3) == 0 {
		w.OnPoint("b", pick(w, takeovers), kernel.KillHere().OnlyNth(1+plan.IntN(3)))
	}
	w.Skew("a", plan.IntN(20_001)-10_000)
	w.Skew("b", plan.IntN(20_001)-10_000)
	in.add("a", 1)
	in.when(in.dead("a"), between(w, 0, 3*time.Second), func() { in.add("b", 2) })
	in.when(in.dead("b"), between(w, 0, 3*time.Second), func() { in.add("c", 3) })
	in.ends(70*time.Second, func() error {
		t.note("died: "+step.name, w.Killed("a"))
		t.note("the next one died too", w.Killed("b"))
		return in.worked(t, "one", j)
	})
}

// places are the points around a change at which a copy can stand still.
var places = []struct {
	name   string
	points []string
}{
	{"before the row", []string{"toolcall/planned", "runstate/PlanChanges"}},
	{"after the row", []string{"runstate/PlanChanges/answer", "toolcall/written", "engine/journal"}},
	{"at the call", []string{"toolcall/start", "tools/Execute"}},
	{"after the call", []string{"tools/Execute/answer", "toolcall/ended", "runstate/SettleChange"}},
}

// freeze: a copy stands still around a change and wakes up long after another copy took its shards. It changes nothing then,
// and nothing that it writes counts (GT10). This is the scenario that finds a run store without its fence.
//
// The model is slow here, and half of the copies wake up soon after the takeover. So they find a run that the next copy is still
// working on: when it has ended, the run store refuses a new change for that reason alone, and the fence is not needed.
func freeze(w *kernel.World, s setup, t *tally) {
	plan := w.Rand()
	s.tools, s.crosses = workshop(), true
	in := install(w, s)
	in.silence()
	var j *job
	begins := between(w, 0, 3*time.Second)
	in.at(begins, func() {
		answers := in.usual("one")
		for i := range answers {
			answers[i].Wait = between(w, 0, 4*time.Second)
		}
		j = in.place(core.PriorityOrdered, answers...)
	})
	place := pick(w, places)
	held := between(w, 12*time.Second, 32*time.Second)
	switch plan.IntN(4) {
	case 0:
		held = 30 * time.Second
	case 1, 2:
		held = between(w, 10*time.Second, 18*time.Second)
	}
	w.OnPoint("a", pick(w, place.points), kernel.FreezeHere(held).OnlyNth(1+plan.IntN(3)))
	w.Skew("a", plan.IntN(20_001)-10_000)
	in.add("a", 1)
	in.at(begins+between(w, 5*time.Second, 8*time.Second), func() { in.add("b", 2) })
	in.ends(90*time.Second, func() error {
		t.note(place.name, in.moved(j))
		t.note("late entries", in.rules().Late(in.org, j.run()) > 0)
		return in.worked(t, "one", j)
	})
}

// sleep: the machine of a copy sleeps for half a minute up to five minutes, at any moment of the job (GT10).
func sleep(w *kernel.World, s setup, t *tally) {
	s.tools = workshop()
	in := install(w, s)
	in.silence()
	var j *job
	begins := between(w, 0, 3*time.Second)
	in.at(begins, func() { j = in.work("one") })
	in.at(begins+between(w, 0, 5*time.Second), func() { w.Freeze("a", between(w, 30*time.Second, 5*time.Minute)) })
	in.add("a", 1)
	in.at(begins+between(w, 5*time.Second, 40*time.Second), func() { in.add("b", 2) })
	in.ends(8*time.Minute, func() error {
		t.note("moved", in.moved(j))
		return in.worked(t, "one", j)
	})
}

// journalLost: the journal is lost after a payment or after something was created, and the next attempt asks for the same, in
// other words, with another amount, or for somebody else (GT11). Nobody is paid after the first payment without a person, with
// another amount or as another target: code cannot know that two targets mean the same payment. That holds for a tool that moves
// money and for one without the mark. When the tool says that it moves no money, only the same target asks a person (FG58), and
// a call for another one is made. Nothing is created a second time: the model is told once that it is there.
//
// In one of five seeds the payment is made by a sub-job of the order whose journal is lost: see placedAnew.
func journalLost(w *kernel.World, s setup, t *tally) {
	plan := w.Rand()
	s.tools = workshop()
	if plan.IntN(4) == 0 { // a payment that is still on its way when the next copy asks what became of it
		s.tools[3] = tool("pay", core.EffectNotRepeatable, core.ScopeOutside, 30*time.Second)
	}
	money := pick(w, []core.Money{0, core.MoneyNo, core.MoneyYes})
	s.tools[3].Money = money
	reason, asked := core.ParkEarlierPayment, "a person is asked after a payment"
	if money == core.MoneyNo {
		reason, asked = core.ParkApproval, "a person is asked"
	}
	if plan.IntN(5) == 0 {
		placedAnew(w, s, t, money)
		return
	}
	in := install(w, s)
	name := pick(w, []string{"pay", "set"})
	first := name + ">shop:10"
	again := pick(w, []string{first, name + ">shop:12", name + ">baker:10"})
	in.add("a", 1)
	j := in.place(core.PriorityOrdered, in.answer(first), slow(in.answer("look>1"), 10*time.Second))
	j.again = []fake.Answer{in.answer(again), in.answer("look>1"), in.answer(allDone)}
	j.repeats()
	answered := 1 + plan.IntN(2) // the call is on its way, or its result is in the journal
	in.when(func() bool { return len(in.asked) >= answered }, between(w, 0, 3*time.Second), func() {
		w.Kill("a")
		j.lose()
		in.add("b", 2)
	})
	in.ends(5*time.Minute, func() error {
		if err := checkers.OnceEach(in.host.Owner); err != nil {
			return err
		}
		made := checkers.Targets(in.host.Owner, j.runs[0]) // by the attempt whose journal is gone
		t.note("another attempt", len(j.runs) > 1)
		row, order := j.row(), j.order()
		unknown := slices.ContainsFunc(j.changes(), func(c runstate.ChangeRow) bool { return c.State == core.ChangeUnknown })
		switch {
		case order.State == core.OrderDone:
			t.note("finished", true)
			if name == "pay" && len(j.runs) > 1 && len(made) == 1 {
				all := checkers.Targets(in.host.Owner, j.runs...)
				switch { // where a person has to be asked, the wait is the only way on
				case again == "pay>shop:12":
					return fmt.Errorf("the shop was paid by the first attempt, the second asked for another amount, and the order is done without a person")
				case again == "pay>baker:10" && money.Moves():
					return fmt.Errorf("money %s: the attempts paid %v, and the order is done without a person", money, all)
				case again == "pay>baker:10":
					if !slices.Equal(all, []string{"baker", "shop"}) {
						return fmt.Errorf("the attempts paid %v, want one payment to the shop and one to the baker", all)
					}
					t.note("paid another target too", true)
				}
			}
			if name == "set" && again == "set>shop:12" && len(j.runs) > 1 && len(made) == 1 {
				if n := strings.Count(j.read(), earlier(name, "shop")); n != 1 {
					return fmt.Errorf("the model was told %d times that the item was there, in %s", n, j.read())
				}
				t.note("told once", true)
			}
			return nil
		case name == "pay" && again != first && (again == "pay>shop:12" || money.Moves()) && row.State == core.RunParked && row.ParkReason == reason:
			if all := checkers.Targets(in.host.Owner, j.runs...); !slices.Equal(all, made) {
				return fmt.Errorf("a person is asked, and the attempts have paid %v already", all)
			}
			t.note(asked, true)
			return nil
		case name == "pay" && unknown && order.State == core.OrderNotFinished:
			t.note("nobody knows", true)
			return nil
		}
		return fmt.Errorf("%q and then %q: attempt %d is %s %s, and its order is %s", first, again, row.Attempt, row.State, row.ParkReason, order.State)
	})
}

// placedAnew: the first attempt of an order places a sub-job that pays the shop, and then its journal is lost. In many seeds the
// sub-job is still open when the second attempt is due. That one starts only after the sub-job is closed (FG49, FG58). It
// places the sub-job anew in other words, so it is another order, and it pays another amount or somebody else. Not both are paid
// without a person: the later one waits. When the tool says that it moves no money, both may be made.
//
// The call by which a run places a sub-job changes something, so it has a row before the sub-job is there. "set" stands for it.
// Without a row, a run whose journal is lost would begin again under its own id, and both sub-jobs would be of one attempt.
func placedAnew(w *kernel.World, s setup, t *tally, money core.Money) {
	plan := w.Rand()
	in := install(w, s)
	in.add("a", 1)
	in.takesAlong(between(w, time.Second, 20*time.Second))
	// The first attempt works until its journal is lost, also when the payment of its sub-job begins late and takes 30 s.
	j := in.place(core.PriorityOrdered, in.answer("set>first"), slow(in.answer("look>1"), 40*time.Second), slow(in.answer("look>2"), 40*time.Second))
	// The second attempt outlives the scenario: its end would take the sub-job along that waits for a person.
	j.again = []fake.Answer{in.answer("set>anew")}
	for n := range 10 {
		j.again = append(j.again, slow(in.answer(fmt.Sprint("look>", n)), 40*time.Second))
	}
	j.repeats()
	asked := func(j *job, n int) bool { // whether the newest attempt has asked the model so often
		return j != nil && len(slices.DeleteFunc(slices.Clone(in.asked), func(q question) bool { return q.run != j.run() })) >= n
	}
	places := func() bool { // whether the newest attempt has made its call
		return slices.ContainsFunc(j.changes(), func(c runstate.ChangeRow) bool { return c.Key.Run == j.run() })
	}
	var first, anew *job
	again := pick(w, []string{"pay>shop:12", "pay>baker:10"})
	pays := in.answer("pay>shop:10")
	if plan.IntN(2) == 0 { // the first sub-job pays about when the second attempt is due, or later
		pays = slow(pays, between(w, 0, 8*time.Second))
	}
	in.when(places, between(w, 0, 2*time.Second), func() { first = j.sub(pays) })
	answered := 1 + plan.IntN(2) // the payment is on its way, or its result is in the journal
	in.when(func() bool { return asked(first, answered) }, between(w, 0, 3*time.Second), func() {
		w.Kill("a")
		j.lose()
		in.add("b", 2)
	})
	early := false // the second attempt works while the first sub-job is open
	in.when(func() bool { return len(j.runs) > 1 }, 0, func() { early = !first.order().State.Closed() })
	in.when(func() bool { return len(j.runs) > 1 && places() }, between(w, 0, 2*time.Second), func() { anew = j.sub(in.answer(again)) })
	in.ends(5*time.Minute, func() error {
		if first == nil || anew == nil {
			return fmt.Errorf("the attempts of the order did not both place their sub-job, it is %s", j.order().State)
		}
		paid := checkers.Targets(in.host.Owner, first.run(), anew.run())
		if money.Moves() && len(paid) > 1 {
			return fmt.Errorf("money %s: the sub-jobs paid %v, and no person was asked", money, paid)
		}
		if early {
			return fmt.Errorf("the second attempt started while a sub-job of the first one was open")
		}
		t.note("a sub-job was open when the second attempt was due", j.waited)
		a, b := first.row(), anew.row()
		before := len(checkers.Targets(in.host.Owner, first.run()))
		waits := b.State == core.RunParked && b.ParkReason == core.ParkEarlierPayment
		done := anew.order().State == core.OrderDone
		// A first payment that nobody can rule out holds the later one back, also when it was not made after all.
		inDoubt := slices.ContainsFunc(first.changes(), runstate.ChangeRow.MayBePayment)
		switch {
		case !first.order().State.Closed():
		case !money.Moves() && done:
			t.note("both sub-jobs paid", len(paid) == 2)
			return nil
		case money.Moves() && waits:
			t.note("a person is asked in a sub-job placed anew", before == 1)
			return nil
		case money.Moves() && done && before == 0 && !inDoubt:
			t.note("the first sub-job was stopped before it paid", true)
			return nil
		}
		return fmt.Errorf("the first sub-job is %s %s and the one placed anew %s %s, after payments to %v", a.State, a.ParkReason, b.State, b.ParkReason, paid)
	})
}

// read returns the conversation that the model saw last in the newest attempt.
func (j *job) read() string {
	for i := len(j.in.asked) - 1; i >= 0; i-- {
		if j.in.asked[i].run == j.run() {
			return j.in.asked[i].text
		}
	}
	return ""
}

// earlier is the note for a change that an earlier attempt has made, as it stands in a request.
func earlier(tool, target string) string {
	note := strings.NewReplacer("{{name}}", tool, "{{target}}", target).Replace(texts.Get("engine/earlier_change.txt"))
	return strings.Trim(strconv.Quote(strings.TrimSpace(note)), `"`)
}

// primary: the run store changes its place once or twice around the death of a copy, so for a while nobody can take a shard.
func primary(w *kernel.World, s setup, t *tally) {
	s.tools = workshop()
	in := install(w, s)
	in.silence()
	var j *job
	begins := between(w, 0, 3*time.Second)
	in.at(begins, func() { j = in.work("one") })
	in.add("a", 1)
	in.add("b", 2)
	in.at(begins+between(w, 0, 6*time.Second), func() { w.Kill(pick(w, []string{"a", "b"})) })
	for range 1 + w.Rand().IntN(2) {
		in.at(begins+between(w, 0, 25*time.Second), in.db.ChangePrimary)
	}
	in.ends(100*time.Second, func() error {
		t.note("moved", in.moved(j))
		return in.worked(t, "one", j)
	})
}

// leases: clocks run up to 5% apart and renewals of the lease are late, so copies lose their shards while they work (GT8).
func leases(w *kernel.World, s setup, t *tally) {
	plan := w.Rand()
	s.tools = workshop()
	in := install(w, s)
	in.silence()
	var j *job
	begins := between(w, 0, 5*time.Second)
	in.at(begins, func() { j = in.work("one") })
	for i, name := range []string{"a", "b", "c"} {
		w.Skew(name, plan.IntN(100_001)-50_000)
		for range 2 {
			point := pick(w, []string{"runstate/RenewLease", "runstate/RenewLease/answer"})
			w.OnPoint(name, point, kernel.Delay(between(w, time.Second, 14*time.Second)).OnlyNth(1+plan.IntN(8)))
		}
		in.at(between(w, 0, time.Duration(i)*6*time.Second), func() { in.add(name, byte(i+1)) })
	}
	in.ends(3*time.Minute, func() error {
		t.note("moved", in.moved(j))
		return in.worked(t, "one", j)
	})
}

// closeStorm: every write that settles, parks or closes arrives three times, and a copy dies around the end of a run. As many
// orders are done as have a proof (GT19).
func closeStorm(w *kernel.World, s setup, t *tally) {
	plan := w.Rand()
	s.tools, s.storm = workshop(), true
	in := install(w, s)
	in.silence()
	check(in.host.Proofs.Set("open", port.ProofResult{State: port.ProofMissing, Points: []string{"the list has no end"}}))
	names := []string{"one", "two"}
	jobs := make([]*job, len(names))
	for i, name := range names {
		in.at(between(w, 0, 3*time.Second), func() { jobs[i] = in.work(name) })
	}
	var open *job
	in.at(between(w, 0, 3*time.Second), func() { open = in.order(core.PriorityOrdered, "open", in.answer("look>3")) })
	point := pick(w, []string{
		"runstate/EndRun", "runstate/EndRun/answer", "runstate/SettleChange/answer", "runstate/Park/answer", "lifecycle/state", "proof/Check",
	})
	w.OnPoint("a", point, kernel.KillHere().OnlyNth(1+plan.IntN(6)))
	in.add("a", 1)
	in.when(in.dead("a"), between(w, 0, 3*time.Second), func() { in.add("b", 2) })
	in.ends(100*time.Second, func() error {
		t.note("died", w.Killed("a"))
		if s := open.order().State; s == core.OrderDone || open.row().Outcome == core.OutcomeFinished {
			return fmt.Errorf("the order without a proof is %s", s)
		}
		for i, name := range names {
			if err := in.worked(t, name, jobs[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

// keptUntil is the end of the scenario kept.
const keptUntil = 150 * time.Second

// keptShards: a second copy joins, and the first one gives it shards whose runs are in calls that end about 60 s later. Each of
// these hand-overs ends in exactly one of two ways: the shard is released, or the copy keeps it. No two copies work on a shard, no
// call is lost, and what came for a shard in the meantime goes on as soon as it is kept (FG29).
func keptShards(w *kernel.World, s setup, t *tally) {
	const takes = 62 * time.Second // a hand-over begins up to 3 s after the second copy, so its limit falls among the ends of the calls
	const served = 3 * time.Second // a look through the shard, or the next sweep, and room
	grow := tool("grow", core.EffectRepeatableWithKey, core.ScopeInside, takes)
	grow.Limit.Timeout = 2 * takes
	s.tools = append(workshop()[1:], grow) // a prompt has eight core tools at most
	in := install(w, s)
	in.add("a", 1)
	joins := between(w, 5*time.Second, 9*time.Second)
	in.at(joins, func() { in.add("b", 2) })
	for i := range 6 {
		in.at(joins-between(w, time.Second, 4*time.Second), func() {
			first, second := in.answer(fmt.Sprintf("grow>job%d", i)), in.answer(fmt.Sprintf("set>more%d", i))
			in.place(core.PriorityOrdered, first, second)
		})
	}
	type order struct {
		*job
		at time.Duration
	}
	var late []order // that came while shards were given away
	for i := range 4 {
		in.at(joins+between(w, 10*time.Second, 50*time.Second), func() {
			late = append(late, order{in.place(core.PriorityOrdered, in.answer(fmt.Sprintf("set>late%d", i))), w.Now()})
		})
	}
	in.ends(keptUntil, func() error {
		if err := checkers.OnceEach(in.host.Owner); err != nil {
			return err
		}
		for _, h := range in.left {
			switch {
			case h.to != 0 && h.taken != h.kept:
				return fmt.Errorf("the hand-over of shard %d at %v: Keep said %t and Lose said %t, so the shard is kept and released, or neither",
					h.shard, h.from, h.taken, h.kept)
			case h.to == 0 && h.from < keptUntil-shard.HandOverLimit-5*time.Second:
				return fmt.Errorf("the hand-over of shard %d at %v was never over", h.shard, h.from)
			}
			t.note("kept", h.kept)
			t.note("given away after a wait", !h.kept && h.to-h.from > 50*time.Second)
			for _, j := range late {
				if !h.kept || j.row().RunShard != h.shard || j.at < h.from || j.at > h.to {
					continue
				}
				t.note("served when the shard was kept", true)
				if !slices.ContainsFunc(in.asked, func(q question) bool { return q.run == j.run() && q.at >= h.to && q.at <= h.to+served }) {
					return fmt.Errorf("shard %d was kept at %v, and the order that came at %v did not begin within %v", h.shard, h.to, j.at, served)
				}
			}
		}
		for _, j := range in.jobs {
			if err := j.ended(core.OutcomeFinished, core.OrderDone); err != nil {
				return err
			}
		}
		return nil
	})
}

// stop: people stop runs while two copies are busy with eight of them. Two seconds later the model step of such a run is over,
// and no step, no tool call and no change of it begins any more (GT6). Half of the jobs begin with an answer whose calls take
// longer than the two seconds, so that a call can be due after them. The second copy gets some of the shards while the runs work, so
// some stops come while a shard is handed over: they count like every other one.
func stop(w *kernel.World, s setup, t *tally) {
	const effect = 2 * time.Second
	const payments = 3 * 1500 * time.Millisecond // three calls of pay, one after the other
	s.tools = workshop()
	in := install(w, s)
	in.add("a", 1)
	in.add("b", 2)
	jobs, stopped := make([]*job, 8), make([]time.Duration, 8)
	for i := range jobs {
		name := fmt.Sprintf("job%d", i)
		begins := between(w, 0, 2*time.Second)
		in.at(begins, func() {
			answers := in.usual(name)
			if i%2 == 0 {
				answers = append([]fake.Answer{in.answer("pay>"+name+"-e", "pay>"+name+"-f", "pay>"+name+"-g", "set>"+name+"-h")}, answers...)
			}
			for n := range answers {
				answers[n].Wait = between(w, 0, 3*time.Second)
			}
			jobs[i] = in.place(core.PriorityOrdered, answers...)
		})
		in.at(begins+between(w, 100*time.Millisecond, 14*time.Second), func() {
			if jobs[i].row().State != core.RunEnded {
				stopped[i] = w.Now()
				jobs[i].stop()
			}
		})
	}
	in.ends(45*time.Second, func() error {
		// late is the error about what a run still did after its stop.
		late := func(i int, what string) error {
			return fmt.Errorf("job %d was stopped at %v, and %s", i, stopped[i], what)
		}
		for i, j := range jobs {
			if stopped[i] == 0 || j.row().Outcome == core.OutcomeFinished { // it was done first
				if err := j.ended(core.OutcomeFinished, core.OrderDone); err != nil {
					return err
				}
				t.note("finished", true)
			} else if err := j.ended(core.OutcomeStopped, core.OrderNotFinished); err != nil {
				return err
			}
			if stopped[i] == 0 {
				continue
			}
			t.note("stopped", true)
			t.note("stopped while the shard was given away", in.givenAway(j.row().RunShard, stopped[i]))
			last := stopped[i] + effect
			for _, q := range in.asked {
				var err error
				switch {
				case q.run != j.run():
				case q.at > last:
					err = late(i, fmt.Sprintf("a step began at %v", q.at))
				case !q.over:
					err = fmt.Errorf("job %d was stopped at %v, and its step of %v was never over", i, stopped[i], q.at)
				case q.end > last:
					err = late(i, fmt.Sprintf("its step of %v ran on until %v", q.at, q.end))
				}
				if err != nil {
					return err
				}
			}
			for _, c := range in.began {
				if c.run != j.run() {
					continue
				}
				if c.at > last {
					return late(i, fmt.Sprintf("a call of %s began at %v", c.tool, c.at))
				}
				if c.target == fmt.Sprintf("job%d-e", i) {
					t.note("stopped more than 2 s before the last call of an answer", c.at <= stopped[i] && last < c.at+payments)
				}
			}
			for _, c := range j.changes() {
				if at := c.CreatedAt.Sub(checkers.Began); at > last {
					return late(i, fmt.Sprintf("%s was planned at %v", c.Key, at))
				}
			}
		}
		return nil
	})
}

// stopOrder: requests to close orders come at any time, also between two attempts. Half of the jobs fail, so the platform
// places them again. After a request no attempt begins, and the order is not tried again (FG11, FG42).
func stopOrder(w *kernel.World, s setup, t *tally) {
	s.tools = workshop()
	in := install(w, s)
	// The store of the signals takes no part in the schedule while the run store holds its step: see stop below.
	hushed := false
	in.kept = journalmem.New(hush{w.Runtime("store"), &hushed})
	in.add("a", 1)
	in.add("b", 2)
	jobs, signalled := make([]*job, 8), make([]bool, 8)
	fails := func(i int) bool { return i%2 == 0 }
	// stop asks for the order of job i to close.
	stop := func(i int) {
		j := jobs[i]
		if in.faults.signalOnly {
			if !j.order().State.Closed() {
				if j.row().State != core.RunEnded {
					j.stop()
				}
				j.asked = in.db.Now()
			}
			return
		}
		res := must(in.db.StopOrder(runstate.StopInput{Org: in.org, Order: j.rc.Order, Opening: 1, Cause: "stopped"},
			func(run core.RunID) error {
				hushed = true
				defer func() { hushed = false }()
				ref := journal.Ref{Org: in.org, Run: run}
				return in.kept.Put(context.Background(), ref, journal.Signal{ID: [16]byte{1}, Kind: journal.SignalStop})
			}))
		signalled[i] = signalled[i] || !res.Run.IsZero()
		if j.asked.IsZero() && j.order().CloseCause != "" {
			j.asked = in.db.Now()
		}
	}
	for i := range jobs {
		name := fmt.Sprintf("job%d", i)
		begins := between(w, 0, 2*time.Second)
		in.at(begins, func() {
			answers := in.usual(name)
			if fails(i) {
				answers = []fake.Answer{in.answer("look>1"), {Refuse: port.ErrHandleRejected{}}}
			}
			for n := range answers {
				answers[n].Wait = between(w, 0, 2*time.Second)
			}
			jobs[i] = in.place(core.PriorityOrdered, answers...)
			jobs[i].repeats()
		})
		if i%4 == 0 { // right after the first attempt, before the platform places the next one
			in.when(func() bool {
				if jobs[i] == nil {
					return false
				}
				row, ok := in.db.Run(in.org, jobs[i].runs[0])
				return ok && row.State == core.RunEnded
			}, between(w, 0, 500*time.Millisecond), func() { stop(i) })
			continue
		}
		in.at(begins+between(w, 100*time.Millisecond, 8*time.Second), func() {
			stop(i)
			stop(i) // a repeat changes nothing
		})
	}
	in.ends(time.Minute, func() error {
		for i, j := range jobs {
			row, order := j.row(), j.order()
			finished := row.Outcome == core.OutcomeFinished && order.State == core.OrderDone
			closed := order.State == core.OrderNotFinished || order.State == core.OrderCancelled
			var good bool
			switch {
			case !j.asked.IsZero():
				good = finished || closed
			case fails(i):
				good = order.State == core.OrderNotFinished
			default:
				good = finished
			}
			if row.State != core.RunEnded || !good {
				return fmt.Errorf("job %d: attempt %d is %s with the outcome %s, its order is %s, asked to close: %t",
					i, row.Attempt, row.State, row.Outcome, order.State, !j.asked.IsZero())
			}
			t.note("signalled", signalled[i])
			t.note("closed between two attempts", order.State == core.OrderCancelled)
			t.note("finished", finished)
		}
		return nil
	})
}

// hush is a runtime whose points are left out while quiet is true. A step of the run store holds its lock while it stores the
// stop, and a task that gives way there would leave the others standing at the lock.
type hush struct {
	core.Runtime
	quiet *bool
}

func (h hush) Point(name string) {
	if !*h.quiet {
		h.Runtime.Point(name)
	}
}

// takenAway: while two copies are busy with eight runs, each run loses its right at a time of its own, or an emergency stop comes
// for all of them at once. Both copies know it in the same moment, and from then on no call and no model step of such a run begins
// (AD21, RC93). What runs goes to its end, so nobody has to ask what became of a change. The long answers and the shards that
// change hands are those of the scenario stop.
func takenAway(w *kernel.World, s setup, t *tally) {
	const payments = 3 * 1500 * time.Millisecond // three calls of pay, one after the other
	s.tools = workshop()
	in := install(w, s)
	in.add("a", 1)
	in.add("b", 2)
	if w.Rand().IntN(3) == 0 { // the answer about the rights comes late, and a shard can change hands while it is open
		in.host.Access.Late(between(w, 20*time.Millisecond, 400*time.Millisecond))
		t.note("the answer came late", true)
	}
	jobs, taken := make([]*job, 8), make([]time.Duration, 8)
	why, reached := core.ParkNeedsApprovalAgain, "parked for a right"
	all := w.Rand().IntN(2) == 0
	if all {
		why, reached = core.ParkEmergencyStop, "parked for an emergency stop"
	}
	// lost writes down that a run may not act from now on. A run that has ended is finished.
	lost := func(i int) {
		if jobs[i].row().State != core.RunEnded {
			taken[i] = w.Now()
		}
	}
	for i := range jobs {
		name := fmt.Sprintf("job%d", i)
		begins := between(w, 0, 2*time.Second)
		in.at(begins, func() {
			answers := in.usual(name)
			if i%2 == 0 {
				answers = append([]fake.Answer{in.answer("pay>"+name+"-e", "pay>"+name+"-f", "pay>"+name+"-g", "set>"+name+"-h")}, answers...)
			}
			for n := range answers {
				answers[n].Wait = between(w, 0, 3*time.Second)
			}
			jobs[i] = in.place(core.PriorityOrdered, answers...)
		})
		if !all {
			in.at(begins+between(w, 100*time.Millisecond, 14*time.Second), func() {
				lost(i)
				in.host.Access.TakeAway(jobs[i].run(), "the owner left")
			})
		}
	}
	if all {
		in.at(between(w, 2100*time.Millisecond, 16*time.Second), func() { // every job has its place by then
			for i := range jobs {
				lost(i)
			}
			in.host.Definitions.Stop(fake.AgentGardener, "it misbehaves")
		})
	}
	in.ends(45*time.Second, func() error {
		for i, j := range jobs {
			if row := j.row(); taken[i] == 0 || row.Outcome == core.OutcomeFinished { // it was done first, or nothing was left but its proof
				if err := j.ended(core.OutcomeFinished, core.OrderDone); err != nil {
					return err
				}
				t.note("finished", true)
			} else if row.State != core.RunParked || row.ParkReason != why {
				return fmt.Errorf("job %d is %s %s, want it parked with %s", i, row.State, row.ParkReason, why)
			} else {
				t.note(reached, true)
			}
			for _, c := range j.changes() {
				if c.State == core.ChangeUnknown {
					return fmt.Errorf("job %d: nobody knows what became of %s", i, c.Key)
				}
			}
			if taken[i] == 0 {
				continue
			}
			t.note("while the shard was given away", in.givenAway(j.row().RunShard, taken[i]))
			late := func(what string, at time.Duration) error {
				return fmt.Errorf("job %d might not act from %v on (%s), and %s began at %v", i, taken[i], why, what, at)
			}
			for _, q := range in.asked {
				if q.run == j.run() && q.at > taken[i] {
					return late("a step", q.at)
				}
			}
			for _, c := range in.began {
				if c.run != j.run() {
					continue
				}
				if c.at > taken[i] {
					return late("a call of "+c.tool, c.at)
				}
				if c.target == fmt.Sprintf("job%d-e", i) {
					t.note("with calls of the answer left", taken[i] < c.at+payments)
				}
			}
		}
		return nil
	})
}

// sandboxHold: a run needs no command for longer than its sandbox is kept, so it gets another one, which has its files (FG38). In
// half of the seeds the copy dies on the way.
func sandboxHold(w *kernel.World, s setup, t *tally) {
	inspect := tool("inspect", core.EffectReads, core.ScopeInside, between(w, 2*time.Minute, 6*time.Minute))
	inspect.Limit = port.ToolLimit{MaxResultBytes: 1 << 16, Timeout: 10 * time.Minute}
	s.tools = append(workshop()[1:], inspect) // a prompt has eight core tools at most
	in := install(w, s)
	in.add("a", 1)
	j := in.place(core.PriorityOrdered, in.answer("write>notes:"+notes), in.answer("inspect>1"), in.answer("read>notes"), in.answer("write>more:"+notes))
	if w.Rand().IntN(2) == 0 {
		in.at(between(w, 0, 7*time.Minute), func() {
			w.Kill("a")
			in.add("b", 2)
		})
	}
	in.ends(14*time.Minute, func() error {
		t.note("died", w.Killed("a"))
		t.note("another sandbox", in.files.Next > 0)
		if err := errors.Join(j.ended(core.OutcomeFinished, core.OrderDone), j.hasFile("notes", notes), j.hasFile("more", notes)); err != nil {
			return err
		}
		if n := strings.Count(j.read(), notes); n != 3 { // two calls that write it, and the result that reads it
			return fmt.Errorf("the model saw the line %d times, in %s", n, j.read())
		}
		t.note("finished", true)
		return nil
	})
}

// sandboxSave: a copy dies between a save and the row that names it, and the sandbox may be lost at any moment, too. The next
// sandbox starts from the last save that the broker acknowledged: package checkers looks at every one (FG39).
func sandboxSave(w *kernel.World, s setup, t *tally) {
	plan := w.Rand()
	s.tools = workshop()
	in := install(w, s)
	in.add("a", 1)
	j := in.place(core.PriorityOrdered, in.answer("write>notes:"+notes), in.answer("look>1"), in.answer("write>more:"+notes),
		in.answer("read>notes", "pay>shop"), in.answer("read>more"))
	point := pick(w, []string{
		"sandbox/Save", "sandbox/Save/answer", "sandbox/Release/answer", "lifecycle/state", "runstate/EndRun", "runstate/SettleChange/answer",
	})
	w.OnPoint("a", point, kernel.KillHere().OnlyNth(1+plan.IntN(3)))
	in.when(in.dead("a"), between(w, 0, 3*time.Second), func() { in.add("b", 2) })
	lost := plan.IntN(2) == 0
	if lost {
		in.at(between(w, 0, 20*time.Second), func() { in.host.Sandboxes.Lose(j.run()) })
	}
	in.ends(100*time.Second, func() error {
		t.note("died", w.Killed("a"))
		t.note("another sandbox", in.files.Next > 0)
		if err := errors.Join(checkers.OnceEach(in.host.Owner), j.ended(core.OutcomeFinished, core.OrderDone)); err != nil {
			return err
		}
		if !lost {
			if err := errors.Join(j.hasFile("notes", notes), j.hasFile("more", notes)); err != nil {
				return err
			}
		}
		t.note("finished", true)
		return nil
	})
}

const (
	shardsUntil = 85 * time.Second
	// planned is how many runs a copy is planned for in the scenario of the shards, and busy how many statements a copy makes in a
	// second on a full installation: 500 turns with 0.6 statements each, as docs/notes/bench assumes.
	planned = 60
	busy    = 300
)

// shardsMove: five copies share 64 shards with 120 runs, and two of them die, one after the other or nearly together. This tries
// the three guesses of package shard (GR688): the runs of a dead copy go on within 15 s when a person waits for them and within 30 s
// otherwise, no copy gets more than its plan of runs and 10%, and looking at the shards stays below 1% of the statements.
//
// The 15 s and 30 s are for one lost copy (GT12). When the second one dies before a run of the first goes on, they count from
// that death: the others keep its part of the free shards for it as long as its lease runs. And no run waits longer than 30 s
// after the death of its own copy, whatever the second one does.
func shardsMove(w *kernel.World, s setup, t *tally) {
	const begins = 15 * time.Second
	const longest = 30 * time.Second // from the death of its own copy until a run goes on
	s.tools, s.shards, s.runs = workshop(), 64, planned
	in := install(w, s)
	names := []string{"a", "b", "c", "d", "e"}
	for i, name := range names {
		in.at(between(w, 0, 5*time.Second), func() { in.add(name, byte(i+1)) })
	}
	waits := map[*job][]time.Duration{} // the deaths after which nobody worked on a job
	// on is when a job went on after a death, or 0.
	on := func(j *job, died time.Duration) time.Duration {
		for _, q := range in.asked {
			if q.run == j.run() && q.at > died {
				return q.at
			}
		}
		return 0
	}
	in.at(begins, func() {
		answer := slow(in.answer("look>1"), time.Hour)
		for i := range 2 * planned {
			p := core.PriorityOrdered
			if i%6 == 0 {
				p = core.PriorityPersonWaiting
			}
			in.place(p, answer)
		}
	})
	death := begins + between(w, 5*time.Second, 12*time.Second)
	var second time.Duration // when the second one died
	for i, at := range []time.Duration{death, death + between(w, 0, 20*time.Second)} {
		in.at(at, func() {
			w.Kill(names[i])
			if i == 1 {
				second = w.Now()
			}
			shards := in.db.Shards()
			for _, j := range in.jobs {
				if shards[j.row().RunShard].Holder != (core.CopyID{byte(i + 1)}) {
					continue
				}
				// A copy that took the shard and died before the job went on ends no wait.
				if n := len(waits[j]); n == 0 || on(j, waits[j][n-1]) > 0 {
					waits[j] = append(waits[j], w.Now())
				}
			}
		})
	}
	most := 0
	rt := w.Runtime("platform")
	rt.Go("counts the runs", func() {
		for {
			rt.Sleep(time.Second)
			runs, shards := map[core.CopyID]int{}, in.db.Shards()
			for _, j := range in.jobs {
				if c := shards[j.row().RunShard].Holder; !c.IsZero() {
					runs[c]++
					most = max(most, runs[c])
				}
			}
		}
	})
	in.ends(shardsUntil, func() error {
		t.note("both died", w.Killed("a") && w.Killed("b"))
		t.note("adopted", len(waits) > 0)
		t.most("runs of a copy", float64(most))
		var broken error // the first one; the numbers are taken of every job
		for i, j := range in.jobs {
			limit, who := 30*time.Second, "a run"
			if i%6 == 0 {
				limit, who = 15*time.Second, "a run that a person waits for"
			}
			for _, died := range waits[j] {
				again := on(j, died)
				if again == 0 {
					return fmt.Errorf("the copy of job %d died at %v, and the job never went on", i, died)
				}
				own, after := again-died, again-died
				if died < second && second < again {
					after = again - second
					t.most(who+", since its own copy died, when a second one died meanwhile", own.Seconds())
				}
				t.most(who+", since the last death", after.Seconds())
				if broken == nil && (after > limit || own > longest) {
					broken = fmt.Errorf("the copy of job %d died at %v and the second one at %v, and the job went on at %v, want %v after the last death and %v after the first at most",
						i, died, second, again, limit, longest)
				}
			}
		}
		if broken != nil {
			return broken
		}
		if 10*most > 11*planned {
			return fmt.Errorf("a copy had %d runs and is planned for %d", most, planned)
		}
		for _, name := range names {
			t.most("looks of a copy", float64(in.looks[name]))
			if limit := int(shardsUntil/time.Second) * busy / 100; in.looks[name] > limit {
				return fmt.Errorf("copy %s looked %d times at the shards, want %d at most", name, in.looks[name], limit)
			}
		}
		return nil
	})
}
