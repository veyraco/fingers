package owner

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/kits"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

const (
	inside  = "records__set"
	outside = "post__send"
	failing = "records__fail"
)

// gateway is the owner of package fake as a client of the kit. Its gateway stands in front of it, as it does for the
// engine.
type gateway struct {
	tools port.ToolGateway
	rc    port.RunContext
}

func (g gateway) Execute(ctx context.Context, c Call) (port.ToolResult, error) {
	key, err := core.ToolKeyFromBytes(c.Key[:])
	if err != nil {
		return port.ToolResult{}, err
	}
	g.rc.Org, g.rc.Run = key.Org, key.Run
	p, err := g.tools.Plan(ctx, g.rc, port.ToolCall{
		Number: key.Call, ProviderID: "call", Tool: c.Tool, Arguments: c.Arguments, Origin: port.OriginEngineLoop,
	})
	if err != nil {
		return port.ToolResult{}, err
	}
	if p.Digest != c.Digest || key.Epoch != c.Epoch {
		return port.ToolResult{}, errors.New("the kit sent a digest or an epoch that is not the one of the call")
	}
	return g.tools.Execute(ctx, g.rc, p, key)
}

func (g gateway) CloseKey(ctx context.Context, tool string, b [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
	key, err := core.ToolKeyFromBytes(b[:])
	if err != nil {
		return port.CloseOutcome{}, err
	}
	g.rc.Org, g.rc.Run = key.Org, key.Run
	return g.tools.CloseKey(ctx, g.rc, tool, key)
}

// subject returns the fake owner as a subject of the kit. how is what its outside system does when it is silent, takes
// how long a change inside lasts.
func subject(rt, machine core.Runtime, how fake.Silence, takes time.Duration) (Subject, error) {
	arguments := func(target string) []byte { return fmt.Appendf(nil, `{"text":"a > b","id":%q}`, target) }
	tool := func(name string, scope core.Scope, takes time.Duration) fake.Tool {
		runs := 0 // under the owner's lock
		return fake.Tool{
			Def:    port.ToolDef{Name: name, Description: "Change something", Schema: []byte(`{"type":"object"}`)},
			Effect: core.EffectRepeatableWithKey, Scope: scope, Target: "id", Takes: takes,
			// The results are numbered, so that a second run of a change shows.
			Do: func([]byte) port.ToolResult {
				runs++
				return port.ToolResult{Body: fmt.Appendf(nil, "%d", runs), Hosts: []string{"shop.example"}}
			},
		}
	}
	model, err := fake.NewScripted(nil)
	if err != nil {
		return Subject{}, err
	}
	fails := tool(failing, core.ScopeInside, 0)
	attempts := 0 // under the owner's lock
	fails.Do = func([]byte) port.ToolResult {
		attempts++
		return port.ToolResult{Status: port.ToolError, Body: fmt.Appendf(nil, "there is no such record (%d)", attempts)}
	}
	host, err := fake.NewHost(machine, model, tool(inside, core.ScopeInside, takes), tool(outside, core.ScopeOutside, 0), fails)
	if err != nil {
		return Subject{}, err
	}
	org := core.OrgID{15: 7}
	m, err := host.Definitions.Manifest(org, fake.AgentGardener, fake.JobTidy)
	if err != nil {
		return Subject{}, err
	}
	rc, err := host.Run(core.NewIDs(machine), org, m)
	if err != nil {
		return Subject{}, err
	}
	return Subject{
		Runtime: rt, Client: gateway{host.Tools.Connect(rt), rc}, Org: org, Other: core.OrgID{15: 8}, Window: fake.OwnerWindow,
		Inside:  Tool{Name: inside, Arguments: arguments},
		Failing: &Tool{Name: failing, Arguments: arguments},
		Outside: &Outside{Tool: Tool{Name: outside, Arguments: arguments}, Silence: func(silent bool) {
			now := fake.Silence(0)
			if silent {
				now = how
			}
			host.Owner.Silence(inside, now) // a change inside must not notice
			host.Owner.Silence(outside, now)
		}},
		Changes: func(tool, target string) (int, error) {
			n := 0
			for _, c := range host.Owner.Changes() {
				if c.Tool != tool || c.Target != target {
					continue
				}
				canonical, err := core.CanonicalJSON(arguments(target))
				if err != nil || c.Digest != core.DigestOf(tool, canonical) {
					return 0, fmt.Errorf("the change of %s was stored with another digest (%v)", target, err)
				}
				n++
			}
			return n, nil
		},
	}, nil
}

// simulated runs the kit in the simulator, against the fake owner as change makes it.
func simulated(t *testing.T, seed uint64, change func(*Subject)) kits.Report {
	t.Helper()
	w := kernel.New(seed)
	how := []fake.Silence{fake.SilentChanged, fake.SilentUnchanged}[seed%2]
	s, err := subject(w.Runtime("kit"), w.Runtime("owner"), how, time.Duration(seed%3)*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(&s)
	}
	var report *kits.Report
	s.Runtime.Go("kit", func() {
		r := Run(context.Background(), s)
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

// The seven rules of docs/architecture/tools-and-changes.md hold for the owner of package fake, against which the engine
// is tested.
func TestFakeOwnerPasses(t *testing.T) {
	for seed := uint64(1); seed <= 30; seed++ {
		if r := simulated(t, seed, nil); !r.OK() || len(r.Skipped) != 0 {
			t.Fatalf("seed %d: %s", seed, r)
		}
	}
}

// What does not apply is reported as skipped, never as passed.
func TestWhatDoesNotApplyIsSkipped(t *testing.T) {
	r := simulated(t, 1, func(s *Subject) {
		s.Outside, s.Failing, s.Other, s.Window = nil, nil, core.OrgID{}, Forever
	})
	if !r.OK() || len(r.Passed) != 8 || len(r.Skipped) != 7 {
		t.Error(r)
	}
}

// Every target is what Tool.Arguments promises, so that an owner may keep it in a narrow column.
func TestTargetsKeepThePromise(t *testing.T) {
	promised := regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	seen, wrong := 0, ""
	simulated(t, 1, func(s *Subject) {
		for _, tool := range []*Tool{&s.Inside, &s.Outside.Tool, s.Failing} {
			arguments := tool.Arguments
			tool.Arguments = func(target string) []byte {
				seen++
				if !promised.MatchString(target) {
					wrong = target
				}
				return arguments(target)
			}
		}
	})
	if seen == 0 || wrong != "" {
		t.Errorf("of %d targets, %q (%d bytes) is not what the kit promises", seen, wrong, len(wrong))
	}
}

// jumping is a real runtime whose Sleep moves the clock instead of waiting: the one that conformance/README.md shows.
type jumping struct {
	core.Runtime
	ahead *atomic.Int64
}

func (j jumping) Steady() time.Duration { return j.Runtime.Steady() + time.Duration(j.ahead.Load()) }
func (j jumping) Now() time.Time        { return j.Runtime.Now().Add(time.Duration(j.ahead.Load())) }
func (j jumping) Sleep(d time.Duration) { j.ahead.Add(int64(d)) }

// The kit also works outside the simulator, with real tasks.
func TestFakeOwnerPassesOnRealTasks(t *testing.T) {
	rt := jumping{core.NewRuntime(), new(atomic.Int64)}
	s, err := subject(rt, rt, fake.SilentChanged, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r := Run(t.Context(), s); !r.OK() || len(r.Skipped) != 0 {
		t.Error(r)
	}
}

func TestUnusableSubject(t *testing.T) {
	for name, change := range map[string]func(*Subject){
		"no client":             func(s *Subject) { s.Client = nil },
		"no count":              func(s *Subject) { s.Changes = nil },
		"no organization":       func(s *Subject) { s.Org = core.OrgID{} },
		"one organization":      func(s *Subject) { s.Other = s.Org },
		"no window":             func(s *Subject) { s.Window = 0 },
		"no way to be silent":   func(s *Subject) { s.Outside.Silence = nil },
		"no name of a tool":     func(s *Subject) { s.Inside.Name = "" },
		"arguments without use": func(s *Subject) { s.Inside.Arguments = func(string) []byte { return []byte(`{}`) } },
		"arguments not JSON":    func(s *Subject) { s.Inside.Arguments = func(x string) []byte { return []byte(x) } },
		"the count fails": func(s *Subject) {
			s.Changes = func(string, string) (int, error) { return 0, errors.New("no table") }
		},
	} {
		if r := simulated(t, 1, change); r.OK() || len(r.Passed) != 0 && name != "the count fails" {
			t.Errorf("%s: %s", name, r)
		}
	}
}

// broken is an owner with one fault, around a good one.
type broken struct {
	good    Client
	rt      core.Runtime
	silent  bool
	execute executes
	close   closes

	first  map[[core.ToolKeyBytes]byte]Call // the first call under each key
	at     map[[core.ToolKeyBytes]byte]time.Duration
	busy   map[[core.ToolKeyBytes]byte]int
	closed map[[core.ToolKeyBytes]byte]bool
	unsure map[[core.ToolKeyBytes]byte]bool // the keys of calls without an answer from outside
	fresh  core.Turn
}

func (b *broken) Execute(ctx context.Context, c Call) (port.ToolResult, error) {
	if b.execute == nil {
		return b.pass(ctx, c)
	}
	return b.execute(b, ctx, c)
}

func (b *broken) CloseKey(ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
	if b.close == nil {
		return b.good.CloseKey(ctx, tool, key)
	}
	return b.close(b, ctx, tool, key)
}

// pass hands a call to the good owner and remembers it.
func (b *broken) pass(ctx context.Context, c Call) (port.ToolResult, error) {
	if _, known := b.first[c.Key]; !known {
		b.first[c.Key], b.at[c.Key] = c, b.rt.Steady()
	}
	b.busy[c.Key]++
	r, err := b.good.Execute(ctx, c)
	b.busy[c.Key]--
	if r.Status == port.ToolUnknown {
		b.unsure[c.Key] = true
	}
	return r, err
}

func (b *broken) knows(c Call) bool { _, known := b.first[c.Key]; return known }

// anew makes a call under a key that nobody used, as an owner does that treats the call as a new one.
func (b *broken) anew(ctx context.Context, c Call) (port.ToolResult, error) {
	b.fresh++
	return b.good.Execute(ctx, rekey(c, func(k *core.ToolKey) { k.Turn = 1<<24 + b.fresh }))
}

func rekey(c Call, change func(*core.ToolKey)) Call {
	key, err := core.ToolKeyFromBytes(c.Key[:])
	if err != nil {
		panic(err)
	}
	change(&key)
	c.Key, c.Epoch = key.Bytes(), key.Epoch
	return c
}

// back reports whether the call of a key got no answer from outside, and the outside system answers again by now.
func (b *broken) back(key [core.ToolKeyBytes]byte) bool { return !b.silent && b.unsure[key] }

func (b *broken) old(key [core.ToolKeyBytes]byte, age time.Duration) bool {
	at, known := b.at[key]
	return known && b.rt.Steady()-at > age
}

// as returns a result with another status.
func as(r port.ToolResult, err error, status port.ToolStatus) (port.ToolResult, error) {
	r.Status = status
	return r, err
}

type (
	executes = func(b *broken, ctx context.Context, c Call) (port.ToolResult, error)
	closes   = func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error)
)

// fault is one way to break the contract, and the case that must find it.
type fault struct {
	name, found string
	execute     executes
	close       closes
	seed        uint64 // zero is usual
}

// The seeds of the broken owners. A change takes 1 s under both.
const (
	usual  = 4 // a silent outside system made the change
	unsent = 7 // the call never arrived there
)

func faults() []fault {
	cut := func(change func(*core.ToolKey)) executes {
		return func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
			return b.pass(ctx, rekey(c, change))
		}
	}
	shared := core.RunID{1}
	refused := port.CloseOutcome{State: port.CloseRefused}
	return []fault{
		{name: "leaves the call number out of the key", found: "every part of the key counts", execute: cut(func(k *core.ToolKey) { k.Call = 1 })},
		{name: "keeps one byte of the call number", found: "every part of the key counts", execute: cut(func(k *core.ToolKey) { k.Call = k.Call&0xff | 1<<9 })},
		{name: "leaves the turn out of the key", found: "every part of the key counts", execute: cut(func(k *core.ToolKey) { k.Turn = 1 })},
		{name: "keeps two bytes of the turn", found: "every part of the key counts", execute: cut(func(k *core.ToolKey) { k.Turn = k.Turn&0xffff | 1<<20 })},
		{name: "leaves the epoch out of the key", found: "every part of the key counts", execute: cut(func(k *core.ToolKey) { k.Epoch = 1 })},
		{name: "keeps two bytes of the epoch", found: "every part of the key counts", execute: cut(func(k *core.ToolKey) { k.Epoch = k.Epoch&0xffff | 1<<20 })},
		{name: "leaves the run out of the key", found: "every part of the key counts", execute: cut(func(k *core.ToolKey) { k.Run = shared })},
		{name: "leaves the organization out of the key", found: "another organization", execute: cut(func(k *core.ToolKey) { k.Org = core.OrgID{1} })},
		{
			name: "looks for some keys in one step and makes the change in another", found: "many callers at once",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				key, err := core.ToolKeyFromBytes(c.Key[:])
				if err != nil {
					return port.ToolResult{}, err
				}
				if known := b.knows(c); key.Call%4 == 3 {
					b.rt.Sleep(time.Millisecond)
					if !known && b.knows(c) {
						return b.anew(ctx, c)
					}
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "looks for the key in one step and makes the change in another", found: "many callers at once",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				known := b.knows(c)
				b.rt.Sleep(time.Millisecond)
				if !known && b.knows(c) {
					return b.anew(ctx, c)
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "forgets the key when the caller goes away", found: "a caller that gives up",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.closed[c.Key] {
					return b.anew(ctx, c)
				}
				r, err := b.pass(ctx, c)
				b.closed[c.Key] = err != nil
				return r, err
			},
		},
		{
			name: "makes the change again on a repeated key", found: "the same call again",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.knows(c) {
					r, err := b.anew(ctx, c)
					return as(r, err, port.ToolReplayed)
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "does not say that a call was repeated", found: "the same call again",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				r, err := b.pass(ctx, c)
				if r.Status == port.ToolReplayed {
					r.Status = port.ToolOK
				}
				return r, err
			},
		},
		{
			name: "loses a part of the first result", found: "the same call again",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				r, err := b.pass(ctx, c)
				if r.Status == port.ToolReplayed {
					r.Hosts = nil
				}
				return r, err
			},
		},
		{
			name: "repeats a failure as a success", found: "a call that failed",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				known := b.knows(c)
				r, err := b.pass(ctx, c)
				if known && r.Status == port.ToolError {
					r.Status = port.ToolReplayed
				}
				return r, err
			},
		},
		{
			name: "runs a failed call again", found: "a call that failed",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.knows(c) && c.Tool == failing {
					return b.anew(ctx, c)
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "gives the first result to another call", found: "another call under the key",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.knows(c) {
					c = b.first[c.Key]
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "makes another change under the key", found: "another call under the key",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.knows(c) && b.first[c.Key].Digest != c.Digest {
					r, err := b.anew(ctx, c)
					return as(r, err, port.ToolDigestMismatch)
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "says refused about a done call", found: "closing a key that is done",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				out, err := b.good.CloseKey(ctx, tool, key)
				if out.State == port.CloseDone && !b.old(key, fake.OwnerWindow) {
					return refused, err
				}
				return out, err
			},
		},
		{
			name: "closes a done call without its result", found: "closing a key that is done",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				out, err := b.good.CloseKey(ctx, tool, key)
				out.Result = port.ToolResult{}
				return out, err
			},
		},
		{
			name: "does not remember that it refused a key", found: "closing a key that was never seen",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				if _, known := b.first[key]; !known {
					return refused, nil
				}
				return b.good.CloseKey(ctx, tool, key)
			},
		},
		{
			name: "refuses a key and makes the change all the same", found: "closing while the change is made",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				if b.busy[key] > 0 {
					return refused, nil
				}
				return b.good.CloseKey(ctx, tool, key)
			},
		},
		{
			name: "says unknown about a change under way", found: "closing while the change is made",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				if b.busy[key] > 0 {
					return port.CloseOutcome{State: port.CloseUnknown}, nil
				}
				return b.good.CloseKey(ctx, tool, key)
			},
		},
		{
			name: "forgets a key too early", found: "a key inside the window",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.old(c.Key, fake.OwnerWindow/2) {
					return port.ToolResult{Status: port.ToolKeyExpired}, nil
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "takes an old key for a new one", found: "a key older than the window",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.old(c.Key, fake.OwnerWindow) {
					return b.anew(ctx, c)
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "forgets after the window that it refused a key", found: "a key older than the window",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.closed[c.Key] && b.old(c.Key, fake.OwnerWindow) {
					return b.anew(ctx, c)
				}
				return b.pass(ctx, c)
			},
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				out, err := b.good.CloseKey(ctx, tool, key)
				if out.State == port.CloseRefused {
					b.closed[key], b.at[key] = true, b.rt.Steady()
				}
				return out, err
			},
		},
		{
			name: "says refused about an old key", found: "closing a key older than the window",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				if b.old(key, fake.OwnerWindow) {
					return refused, nil
				}
				return b.good.CloseKey(ctx, tool, key)
			},
		},
		{
			name: "gives no answer about an old key", found: "closing a key older than the window",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				if b.old(key, fake.OwnerWindow) {
					return port.CloseOutcome{}, errors.New("no such key")
				}
				return b.good.CloseKey(ctx, tool, key)
			},
		},
		{
			name: "makes an outside call again", found: "an outside system that answers",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.knows(c) && c.Tool == outside && !b.silent {
					r, err := b.anew(ctx, c)
					return as(r, err, port.ToolReplayed)
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "guesses that a call without an answer was done", found: "an outside system that does not answer",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				r, err := b.pass(ctx, c)
				if r.Status == port.ToolUnknown {
					r.Status = port.ToolOK
				}
				return r, err
			},
		},
		{
			name: "sends a call without an answer again", found: "an outside system that does not answer",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.silent && b.knows(c) {
					return b.anew(ctx, c)
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "says refused about a call without an answer", found: "an outside system that does not answer",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				out, err := b.good.CloseKey(ctx, tool, key)
				if out.State == port.CloseUnknown {
					return refused, err
				}
				return out, err
			},
		},
		{
			name: "guesses later that an unsent call was done", found: "an outside system that does not answer", seed: unsent,
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.back(c.Key) {
					return port.ToolResult{Status: port.ToolReplayed, Body: []byte("sent")}, nil
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "closes an unsent call later as done", found: "an outside system that does not answer", seed: unsent,
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				if b.back(key) {
					return port.CloseOutcome{State: port.CloseDone, Result: port.ToolResult{Status: port.ToolOK, Body: []byte("sent")}}, nil
				}
				return b.good.CloseKey(ctx, tool, key)
			},
		},
		{
			name: "closes a sent call later as done without a result", found: "an outside system that does not answer",
			close: func(b *broken, ctx context.Context, tool string, key [core.ToolKeyBytes]byte) (port.CloseOutcome, error) {
				if b.back(key) {
					return port.CloseOutcome{State: port.CloseDone}, nil
				}
				return b.good.CloseKey(ctx, tool, key)
			},
		},
		{
			name: "sends a call again once the outside system is back", found: "an outside system that does not answer", seed: unsent,
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				if b.back(c.Key) {
					r, err := b.anew(ctx, c)
					return as(r, err, port.ToolUnknown)
				}
				return b.pass(ctx, c)
			},
		},
		{
			name: "says unknown about a change inside", found: "an outside system that does not answer",
			execute: func(b *broken, ctx context.Context, c Call) (port.ToolResult, error) {
				r, err := b.pass(ctx, c)
				if b.silent && c.Tool == inside {
					r.Status = port.ToolUnknown
				}
				return r, err
			},
		},
	}
}

// An owner with a fault does not pass, and the case that is there for the fault finds it. Every case finds one.
func TestBrokenOwnersFail(t *testing.T) {
	useful := map[string]bool{}
	for _, f := range faults() {
		seed := f.seed
		if seed == 0 {
			seed = usual
		}
		r := simulated(t, seed, func(s *Subject) {
			b := &broken{
				good: s.Client, rt: s.Runtime, execute: f.execute, close: f.close,
				first: map[[core.ToolKeyBytes]byte]Call{}, at: map[[core.ToolKeyBytes]byte]time.Duration{},
				busy: map[[core.ToolKeyBytes]byte]int{}, closed: map[[core.ToolKeyBytes]byte]bool{},
				unsure: map[[core.ToolKeyBytes]byte]bool{},
			}
			silence := s.Outside.Silence
			s.Outside.Silence = func(silent bool) {
				b.silent = silent
				silence(silent)
			}
			s.Client = b
		})
		if r.OK() || !slices.ContainsFunc(r.Findings, func(x kits.Finding) bool { return x.Case == f.found }) {
			t.Errorf("an owner that %s was not found by %q: %s", f.name, f.found, r)
		}
		useful[f.found] = true
	}
	for _, name := range simulated(t, usual, nil).Passed {
		if !useful[name] {
			t.Errorf("no fault shows what the case %q is good for", name)
		}
	}
}

// A report says everything that was found and everything that was left out.
func TestReport(t *testing.T) {
	r := kits.Report{
		Findings: []kits.Finding{{Rule: 3, Case: "one", Text: "twice"}},
		Passed:   []string{"two"},
		Skipped:  []kits.Skipped{{Case: "three", Why: "it has none"}},
	}
	if r.OK() || (kits.Report{}).OK() || (kits.Report{Skipped: r.Skipped}).OK() || !(kits.Report{Passed: r.Passed}).OK() {
		t.Error("OK is not what the findings say")
	}
	for _, line := range []string{"rule 3, one: twice", "passed  two", "skipped three: it has none"} {
		if !strings.Contains(r.String(), line) {
			t.Errorf("%q is missing in %s", line, r)
		}
	}
}
