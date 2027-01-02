package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// steps returns the steps of a bash call of the kit: "echo x >> file" and "sleep n", joined by semicolons.
func steps(p port.ToolPlan) [][]string {
	var in struct{ Command string }
	if p.Tool != "bash" || json.Unmarshal(p.Canonical, &in) != nil {
		return nil
	}
	var out [][]string
	for step := range strings.SplitSeq(in.Command, ";") {
		out = append(out, strings.Fields(step))
	}
	return out
}

// shell is the little of a shell that the kit needs; everything else is the command set of package fake.
func shell(files map[string][]byte, p port.ToolPlan) port.ToolResult {
	if p.Tool != "bash" {
		return fake.RunCommand(files, p)
	}
	var out []string
	for _, step := range steps(p) {
		switch {
		case len(step) == 0 || step[0] != "echo":
		case len(step) == 4 && step[2] == ">>":
			files[step[3]] = append(slices.Clone(files[step[3]]), step[1]+"\n"...)
		default:
			out = append(out, strings.Join(step[1:], " ")+"\n")
		}
	}
	if len(out) == 0 {
		out = []string{"(no output)"}
	}
	return port.ToolResult{Status: port.ToolOK, Label: port.LabelInside, Body: []byte(strings.Join(out, ""))}
}

// lasts returns how long the sleeps of a call take.
func lasts(p port.ToolPlan) time.Duration {
	total := time.Duration(0)
	for _, step := range steps(p) {
		if len(step) == 2 && step[0] == "sleep" {
			seconds, err := strconv.Atoi(step[1])
			if err != nil {
				panic(err)
			}
			total += time.Duration(seconds) * time.Second
		}
	}
	return total
}

// simulated runs the kit in the simulator, against the fake broker as wrap makes it.
func simulated(t *testing.T, seed uint64, wrap func(rt core.Runtime, good port.SandboxBroker) port.SandboxBroker) kits.Report {
	t.Helper()
	return played(context.Background(), t, seed, wrap)
}

// played is simulated with a context for the kit.
func played(ctx context.Context, t *testing.T, seed uint64, wrap func(rt core.Runtime, good port.SandboxBroker) port.SandboxBroker) kits.Report {
	t.Helper()
	w := kernel.New(seed)
	rt, machine := w.Runtime("kit"), w.Runtime("broker")
	boxes := fake.NewSandboxes(machine)
	boxes.Use(shell, lasts)
	ids := core.NewIDs(machine)
	broken := port.SandboxBroker(nil)
	if wrap != nil {
		broken = wrap(rt, boxes.Connect(rt)) // one value, because its faults remember what they did
	}
	s := Subject{
		Runtime: rt,
		Connect: func() port.SandboxBroker {
			if broken != nil {
				return broken
			}
			return boxes.Connect(rt)
		},
		Run: func() (port.RunContext, error) {
			run, err := ids.New()
			return port.RunContext{Org: core.OrgID{15: 7}, Run: run}, err
		},
		Full: func() func() {
			boxes.Full(time.Second)
			return boxes.Room
		},
	}
	var report *kits.Report
	rt.Go("kit", func() {
		r := Run(ctx, s)
		report = &r
	})
	if err := w.Run(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	if report == nil {
		t.Fatalf("seed %d: the kit waits for something that never happens", seed)
	}
	return *report
}

// The rules 1, 3, 5, 6, 8, 9 and 13 of docs/architecture/sandbox.md hold for the broker of package fake, against which the engine is
// tested.
func TestFakeBrokerPasses(t *testing.T) {
	for seed := uint64(1); seed <= 30; seed++ {
		if r := simulated(t, seed, nil); !r.OK() || len(r.Skipped) != 0 {
			t.Fatalf("seed %d: %s", seed, r)
		}
	}
}

// counted is a broker that knows which sandboxes are open. It ends the kit's context when it has given the first one.
type counted struct {
	port.SandboxBroker
	cancel context.CancelFunc
	given  int
	open   map[string]bool
}

func (c *counted) Bind(ctx context.Context, rc port.RunContext, restoreFrom string, may bool) (port.SandboxRef, error) {
	ref, err := c.SandboxBroker.Bind(ctx, rc, restoreFrom, may)
	if err == nil {
		c.given++
		c.open[ref.ID] = true
		c.cancel()
	}
	return ref, err
}

func (c *counted) Release(ctx context.Context, sb port.SandboxRef) (int32, error) {
	seconds, err := c.SandboxBroker.Release(ctx, sb)
	if err == nil {
		delete(c.open, sb.ID)
	}
	return seconds, err
}

// A kit whose context has ended gives back the sandboxes it knows all the same.
func TestCancelledKitLeavesNoSandbox(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	broker := &counted{cancel: cancel, open: map[string]bool{}}
	r := played(ctx, t, 4, func(_ core.Runtime, good port.SandboxBroker) port.SandboxBroker {
		broker.SandboxBroker = good
		return broker
	})
	if r.OK() || broker.given != 1 || len(broker.open) != 0 {
		t.Errorf("%d sandboxes given, %d still open: %s", broker.given, len(broker.open), r)
	}
}

func TestUnusableSubject(t *testing.T) {
	if r := Run(t.Context(), Subject{Runtime: core.NewRuntime()}); r.OK() {
		t.Error(r)
	}
	noRun := Subject{
		Runtime: core.NewRuntime(), Connect: func() port.SandboxBroker { return nil },
		Run: func() (port.RunContext, error) { return port.RunContext{}, errors.New("no place") },
	}
	if r := Run(t.Context(), noRun); r.OK() || len(r.Passed) != 0 {
		t.Error(r)
	}
}

// broken is a broker with one fault, around a good one. A sandbox of the good broker belongs to a run of its own, so the
// fault can give it to any run under any name.
type broken struct {
	port.SandboxBroker // the good one
	rt                 core.Runtime
	fault              string

	real  map[string]port.SandboxRef // the sandbox behind a name
	of    map[core.RunID]string      // the name of the open sandbox of a run
	last  map[core.RunID]string      // the name a run got last
	only  string                     // the name of the last sandbox that was opened
	free  []string                   // names that were given back
	gone  map[string]int32           // the seconds of those
	keys  map[core.ToolKey]core.ToolKey
	count int
	times map[core.ToolKey]time.Duration // the longest time of the command under a key
}

// The faults of a broker.
const (
	sharesOne      = "gives every run the same sandbox"
	usesAgain      = "gives a used sandbox to the next run"
	keepsFiles     = "gives a used sandbox a new name and keeps its files"
	forgetsRun     = "opens another sandbox at every request"
	opensTwo       = "opens two sandboxes for two requests at once"
	runsAgain      = "runs a repeated command again"
	stopsWithCopy  = "stops a command when its copy goes away"
	losesResult    = "does not keep the result of a command"
	mixesCommands  = "runs another command under a used key"
	takesAnother   = "gives the first result to another command"
	runsAfterwards = "runs commands in a sandbox that was given back"
	forgetsSeconds = "says 0 seconds when a sandbox is given back again"
	countsOn       = "counts the seconds after the end"
	countsNothing  = "does not count the seconds"
	forgetsLast    = "knows nothing about a sandbox that was given back"
	opensToAnswer  = "opens a sandbox when it is asked what it holds"
	hidesOutput    = "does not say where the whole output is"
	losesOutput    = "does not save the whole outputs"
	sparesAnyway   = "puts every sandbox on a machine that may be taken back"
	judgesTime     = "counts the longest time of a call in the command"
	saysFull       = "says in another way that it has no room"
)

func (b *broken) Bind(ctx context.Context, rc port.RunContext, restoreFrom string, may bool) (port.SandboxRef, error) {
	named := func(name string) (port.SandboxRef, error) {
		b.of[rc.Run], b.last[rc.Run] = name, name
		return port.SandboxRef{Org: rc.Org, Run: rc.Run, ID: name, Spare: b.fault == sparesAnyway}, nil
	}
	name, known := b.of[rc.Run]
	switch {
	case b.fault == sharesOne && b.only != "":
		return named(b.only)
	case known && b.fault != forgetsRun:
		return named(name)
	case b.fault == usesAgain && len(b.free) > 0:
		used := b.free[len(b.free)-1]
		b.free = b.free[:len(b.free)-1]
		delete(b.gone, used)
		return named(used)
	case b.fault == keepsFiles && len(b.free) > 0:
		b.count++
		again := "again-" + strconv.Itoa(b.count)
		b.real[again] = b.real[b.free[0]]
		return named(again)
	}
	if b.fault == opensTwo {
		b.rt.Sleep(time.Millisecond)
	}
	b.count++
	own := rc
	own.Run = core.RunID{0: 1, 15: byte(b.count)}
	ref, err := b.SandboxBroker.Bind(ctx, own, restoreFrom, may)
	if err != nil && b.fault == saysFull {
		err = errors.New("full")
	}
	if err != nil {
		return ref, err
	}
	b.real[ref.ID], b.only = ref, ref.ID
	return named(ref.ID)
}

func (b *broken) Find(ctx context.Context, rc port.RunContext) (port.SandboxState, error) {
	name, known := b.last[rc.Run]
	switch {
	case !known && b.fault == opensToAnswer:
		ref, err := b.Bind(ctx, rc, "", false)
		return port.SandboxState{Last: ref, Open: true}, err
	case !known, b.of[rc.Run] == "" && b.fault == forgetsLast:
		return port.SandboxState{}, nil
	}
	inner := rc
	inner.Run = b.real[name].Run
	state, err := b.SandboxBroker.Find(ctx, inner)
	state.Last.Run, state.Last.ID = rc.Run, name
	return state, err
}

func (b *broken) Save(ctx context.Context, sb port.SandboxRef, all bool, position uint64) (string, error) {
	return b.SandboxBroker.Save(ctx, b.real[sb.ID], all, position)
}

func (b *broken) Exec(ctx context.Context, sb port.SandboxRef, key core.ToolKey, p port.ToolPlan) (port.ToolResult, error) {
	if _, gone := b.gone[sb.ID]; gone && b.fault != runsAfterwards {
		return port.ToolResult{}, port.ErrSandboxGone
	}
	if b.fault == losesOutput && b.real[sb.ID].Restored && p.Tool == "read" {
		return port.ToolResult{Status: port.ToolError, Label: port.LabelInside, Body: []byte("there is no such file")}, nil
	}
	ref := b.real[sb.ID]
	inner, known := b.keys[key]
	if b.fault == judgesTime {
		if before, was := b.times[key]; was && before != p.MaxTime {
			return port.ToolResult{Status: port.ToolDigestMismatch, Label: port.LabelInside}, nil
		}
		b.times[key] = p.MaxTime
	}
	again := b.fault == runsAgain || b.fault == mixesCommands && !strings.Contains(string(p.Canonical), "sleep")
	if !known || again && p.Tool == "bash" {
		b.count++
		inner = core.ToolKey{Org: ref.Org, Run: ref.Run, Epoch: 1, Turn: core.Turn(b.count), Call: 1}
		b.keys[key] = inner
	}
	inner.Run = ref.Run
	r, err := b.SandboxBroker.Exec(ctx, ref, inner, p)
	switch {
	case b.fault == stopsWithCopy && err != nil:
		delete(b.keys, key) // the next one starts it once more
	case b.fault == losesResult && known:
		r.Body = nil
	case b.fault == takesAnother && r.Status == port.ToolDigestMismatch:
		r.Status = port.ToolReplayed
	case b.fault == hidesOutput:
		r.Details = nil
	}
	return r, err
}

func (b *broken) Release(ctx context.Context, sb port.SandboxRef) (int32, error) {
	seconds, again := b.gone[sb.ID]
	switch {
	case again && b.fault == forgetsSeconds:
		return 0, nil
	case again && b.fault != countsOn:
		return seconds, nil
	}
	if !again {
		b.free = append(b.free, sb.ID)
		delete(b.of, sb.Run)
	}
	var err error
	switch b.fault {
	case usesAgain, keepsFiles, runsAfterwards, sharesOne: // the sandbox goes on behind its name
	case countsOn:
		seconds = int32(b.rt.Steady() / time.Second)
	case countsNothing:
		_, err = b.SandboxBroker.Release(ctx, b.real[sb.ID])
	default:
		seconds, err = b.SandboxBroker.Release(ctx, b.real[sb.ID])
	}
	b.gone[sb.ID] = seconds
	return seconds, err
}

// A broker with a fault does not pass, and the case that is there for the fault finds it. Every case finds one.
func TestBrokenBrokersFail(t *testing.T) {
	const seed = 4
	wrap := func(fault string) func(core.Runtime, port.SandboxBroker) port.SandboxBroker {
		return func(rt core.Runtime, good port.SandboxBroker) port.SandboxBroker {
			return &broken{
				SandboxBroker: good, rt: rt, fault: fault, real: map[string]port.SandboxRef{}, of: map[core.RunID]string{},
				last: map[core.RunID]string{}, gone: map[string]int32{}, keys: map[core.ToolKey]core.ToolKey{},
				times: map[core.ToolKey]time.Duration{},
			}
		}
	}
	if r := simulated(t, seed, wrap("")); !r.OK() {
		t.Fatalf("without a fault the broken broker is a good one: %s", r)
	}
	useful := map[string]bool{}
	for _, f := range []struct{ fault, found string }{
		{sharesOne, "two runs"},
		{sparesAnyway, "two runs"},
		{usesAgain, "a sandbox that was given back"},
		{keepsFiles, "a sandbox that was given back"},
		{runsAfterwards, "a sandbox that was given back"},
		{opensTwo, "two requests at once"},
		{stopsWithCopy, "the copy goes away during a command"},
		{runsAgain, "two copies ask for one command"},
		{losesResult, "two copies ask for one command"},
		{mixesCommands, "another command under the key"},
		{takesAnother, "another command under the key"},
		{forgetsSeconds, "the seconds of a sandbox"},
		{countsOn, "the seconds of a sandbox"},
		{countsNothing, "the seconds of a sandbox"},
		{forgetsRun, "the next copy asks for the sandbox"},
		{forgetsLast, "what the broker holds"},
		{opensToAnswer, "what the broker holds"},
		{hidesOutput, "the whole output"},
		{losesOutput, "the whole output"},
		{judgesTime, "another longest time for one command"},
		{saysFull, noRoomCase},
	} {
		r := simulated(t, seed, wrap(f.fault))
		if r.OK() || !slices.ContainsFunc(r.Findings, func(x kits.Finding) bool { return x.Case == f.found }) {
			t.Errorf("a broker that %s was not found by %q: %s", f.fault, f.found, r)
		}
		useful[f.found] = true
	}
	for _, name := range simulated(t, seed, nil).Passed {
		if !useful[name] {
			t.Errorf("no fault shows what the case %q is good for", name)
		}
	}
}
