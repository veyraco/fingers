package checkers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

func at(seconds int) time.Time { return Began.Add(time.Duration(seconds) * time.Second) }

var (
	theRun = core.RunID{7}
	one    = core.ToolKey{Run: theRun, Epoch: 1, Turn: 1, Call: 1}
	two    = core.ToolKey{Run: theRun, Epoch: 2, Turn: 2, Call: 1}
)

// good is the history of a run that a second copy took over at 20 s, after a change of each copy. The first copy gave its last
// sign of life at 9 s.
func good() *attempt {
	entry := func(e core.Epoch, n core.Number, k journal.Kind, s int) journal.Entry {
		return journal.Entry{Pos: journal.Pos{Epoch: e, Number: n}, Kind: k, At: at(s)}
	}
	first := Claim{ShardGrant: runstate.ShardGrant{Epoch: 1, TakenAt: at(0)}, Copy: core.CopyID{1}}
	next := Claim{
		ShardGrant: runstate.ShardGrant{Epoch: 2, Previous: core.CopyID{1}, PreviousEpoch: 1, TakenAt: at(20)}, Copy: core.CopyID{2},
		Before: &runstate.Lease{Copy: core.CopyID{1}, RenewedAt: at(9)},
	}
	kept := NewFiles()
	kept.of[theRun] = &files{begun: 2, after: 2, acked: []string{"save-1", "save-2"}}
	return &attempt{
		Installation: Installation{Files: kept, InSandbox: func(tool string) bool { return tool == "write" }},
		row: runstate.RunRow{
			ID: theRun, State: core.RunEnded, Outcome: core.OutcomeFinished, LastEpoch: 2, LastNumber: 5, EndedAt: at(30), CheckpointRef: "save-2",
		},
		entries: []journal.Entry{
			entry(1, 1, journal.KindOpen, 1), entry(1, 2, journal.KindAnswer, 5), entry(2, 3, journal.KindOpen, 20),
			entry(2, 4, journal.KindAnswer, 24), entry(2, 5, journal.KindClose, 30),
		},
		changes: []runstate.ChangeRow{
			{Key: one, Tool: "set", State: core.ChangeDone, CreatedAt: at(5)}, {Key: two, Tool: "set", State: core.ChangeDone, CreatedAt: at(24)},
		},
		claims: []Claim{first, next},
		held:   []runstate.IntervalRow{{StartedAt: at(0), EndedAt: at(9), Cause: core.IntervalCrash}, {StartedAt: at(20), EndedAt: at(30), Cause: core.IntervalEnded}},
		made:   []fake.Change{{Key: one, Target: "a", At: 6 * time.Second}, {Key: two, Target: "b", At: 25 * time.Second}},
	}
}

// Every rule finds the one history that breaks it, and none finds a fault in the good one (FG29, FG31 to FG33, FG39, FG42, FG59).
func TestEveryRuleFindsItsFault(t *testing.T) {
	if err := good().check(); err != nil {
		t.Fatalf("the good history: %v", err)
	}
	for name, c := range map[string]struct {
		breaks func(a *attempt)
		want   string
	}{
		"a gap in the chain":           {func(a *attempt) { a.entries[3].Pos.Number = 9 }, "follows entry"},
		"an epoch goes back":           {func(a *attempt) { a.entries[3].Pos.Epoch = 1 }, "follows entry"},
		"an entry behind the end":      {func(a *attempt) { a.entries[3].Kind = journal.KindClose }, "stands behind the end"},
		"an epoch that nobody held":    {func(a *attempt) { a.claims = a.claims[:1] }, "nobody held"},
		"no journal":                   {func(a *attempt) { a.entries = nil }, "without a journal"},
		"the row names another end":    {func(a *attempt) { a.row.LastNumber = 4 }, "the row ends at"},
		"an old holder plans":          {func(a *attempt) { a.changes[0].CreatedAt = at(21) }, "after epoch 2 took its shard"},
		"a planned change is left":     {func(a *attempt) { a.changes[0].State = core.ChangePlanned }, "nobody asked"},
		"a done change was not made":   {func(a *attempt) { a.made = a.made[1:] }, "was made 0 times"},
		"a refused change was made":    {func(a *attempt) { a.changes[1].State = core.ChangeRefused }, "was made 1 times"},
		"a change was made twice":      {func(a *attempt) { a.made = append(a.made, a.made[1]) }, "was made 2 times"},
		"a change without a row":       {func(a *attempt) { a.changes = a.changes[:1] }, "has no row"},
		"an old change comes late":     {func(a *attempt) { a.made[0].At = 26 * time.Second }, "of the next holder"},
		"held times overlap":           {func(a *attempt) { a.held[0].Cause, a.held[1].StartedAt = core.IntervalParked, at(8) }, "before the one in front of it ends"},
		"an ended run holds its place": {func(a *attempt) { a.held[1].EndedAt = time.Time{} }, "with the stretches"},
		"the time after a death":       {func(a *attempt) { a.held[0].EndedAt = at(15) }, "last sign of life"},
		"a crash takes the work away":  {func(a *attempt) { a.held[0].EndedAt = at(0) }, "last sign of life"},
		"time for a run not begun": {func(a *attempt) {
			a.Claims = NewClaims()
			a.Claims.unbegun[stretch{a.row.ID, at(0).UnixNano()}] = true
		}, "had not begun"},
		"an end of a run not begun is charged": {func(a *attempt) {
			a.Claims = NewClaims()
			a.Claims.unbegun[stretch{a.row.ID, a.held[1].StartedAt.UnixNano()}] = true
		}, "had not begun"},
		"the end of the last stretch": {func(a *attempt) { a.held[1].EndedAt = at(29) }, "and the run at"},
		"an old save":                 {func(a *attempt) { a.row.CheckpointRef = "save-1" }, "last save was acknowledged as save-2"},
		"no save":                     {func(a *attempt) { a.row.CheckpointRef = "" }, "which no save made"},
	} {
		a := good()
		c.breaks(a)
		if err := a.check(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.want)
		}
	}
}

// What looks like a fault and is none: a change that a person is asked about, one in the sandbox, and a save without an answer.
func TestWhatIsNoFault(t *testing.T) {
	for name, change := range map[string]func(a *attempt){
		"nobody knows":              func(a *attempt) { a.changes[0].State, a.made[0].At = core.ChangeUnknown, 26*time.Second },
		"a command of the sandbox":  func(a *attempt) { a.changes[0].Tool, a.made = "write", a.made[1:] },
		"the answer to a save lost": func(a *attempt) { a.Files.of[theRun].begun, a.row.CheckpointRef = 3, "save-3" },
	} {
		a := good()
		change(a)
		if err := a.check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// After a request to close an order no attempt is placed, and the order does not stand in the queue.
func TestARequestToCloseIsServed(t *testing.T) {
	ended := runstate.RunRow{ID: theRun, State: core.RunEnded}
	if err := errors.Join(notAfter(time.Time{}, at(9)), notAfter(at(9), at(9)), served(time.Time{}, core.OrderQueued, ended),
		served(at(9), core.OrderCancelled, ended), served(at(9), core.OrderRunning, runstate.RunRow{ID: theRun, State: core.RunRunning}),
	); err != nil {
		t.Error(err)
	}
	if notAfter(at(9), at(10)) == nil {
		t.Error("nobody saw an attempt that began after a request to close")
	}
	for _, newest := range []runstate.RunRow{{}, ended} {
		if served(at(9), core.OrderQueued, newest) == nil {
			t.Error("nobody saw an order that is queued again after a request to close")
		}
	}
}

// An order is done when one attempt finished, once, and with a proof (FG13, FG15).
func TestAnOrderIsClosedOnce(t *testing.T) {
	proof := []byte("{}")
	for _, c := range []struct {
		row      runstate.OrderRow
		finished int
		ok       bool
	}{
		{runstate.OrderRow{State: core.OrderDone, Evidence: proof}, 1, true},
		{runstate.OrderRow{State: core.OrderNotFinished}, 0, true},
		{runstate.OrderRow{State: core.OrderDone, Evidence: proof}, 2, false},
		{runstate.OrderRow{State: core.OrderDone, Evidence: proof}, 0, false},
		{runstate.OrderRow{State: core.OrderQueued}, 1, false},
		{runstate.OrderRow{State: core.OrderDone}, 1, false},
	} {
		if err := closedOnce(c.row, c.finished); (err == nil) != c.ok {
			t.Errorf("%s with %d finished attempts: %v", c.row.State, c.finished, err)
		}
	}
}

// Two keys must not change one target where the work never asks for it twice (FG58).
func TestOnceEachLooksAtTargets(t *testing.T) {
	if err := onceEach(good().made); err != nil {
		t.Error(err)
	}
	if err := onceEach([]fake.Change{{Key: one, Target: "a"}, {Key: two, Target: "a"}}); err == nil {
		t.Error("nobody saw that a target was changed under two keys")
	}
}

// An order is told the held time of its attempts, cut to whole seconds once (FG42).
func TestAnOrderIsToldTheHeldTime(t *testing.T) {
	const held = 19*time.Second + 900*time.Millisecond
	if err := paid(held, 19); err != nil {
		t.Error(err)
	}
	for _, spent := range []int64{0, 18, 20} {
		if paid(held, spent) == nil {
			t.Errorf("%v were held, and nobody saw that the order is told %d s", held, spent)
		}
	}
}

// opens is a broker that knows no error. Its saves and sandboxes have the names that the test gives it.
type opens struct {
	port.SandboxBroker
	save, box string
}

func (o *opens) Save(context.Context, port.SandboxRef, bool, uint64) (string, error) {
	return o.save, nil
}

func (o *opens) Bind(_ context.Context, rc port.RunContext, from string, _ bool) (port.SandboxRef, error) {
	return port.SandboxRef{Run: rc.Run, ID: o.box, Restored: from != ""}, nil
}

// A second sandbox starts from the last acknowledged save, and the same sandbox may be bound again with any name (FG39).
func TestTheNextSandboxHasTheLastSave(t *testing.T) {
	for _, c := range []struct {
		box, from string
		ok        bool
	}{
		{"box-2", "save-2", true}, {"box-2", "save-1", false}, {"box-2", "", false}, {"box-1", "", true},
	} {
		f, o, rc := NewFiles(), &opens{box: "box-1"}, port.RunContext{Run: theRun}
		b := f.Watch(o)
		bind := func(from string) port.SandboxRef {
			sb, err := b.Bind(t.Context(), rc, from, false)
			if err != nil {
				t.Fatal(err)
			}
			return sb
		}
		sb := bind("")
		for _, o.save = range []string{"save-1", "save-2"} {
			if _, err := b.Save(t.Context(), sb, false, 0); err != nil {
				t.Fatal(err)
			}
		}
		o.box = c.box
		bind(c.from)
		if (f.broken == nil) != c.ok {
			t.Errorf("%s from %q: %v", c.box, c.from, f.broken)
		}
	}
}
