package scenarios

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/checkers"
	"github.com/veyraco/fingers/sim/kernel"
)

// worker is the machine of the external loops as one engine copy sees it. A new machine can take its place.
type worker struct {
	in *installation
	rt core.Runtime
}

func (o worker) at() port.ExternalLoop { return o.in.loops.Connect(o.rt) }

func (o worker) Start(ctx context.Context, rc port.RunContext, start port.ExternalStart) error {
	return o.at().Start(ctx, rc, start)
}

func (o worker) Stop(ctx context.Context, rc port.RunContext, id string) error {
	return o.at().Stop(ctx, rc, id)
}

func (o worker) Running(ctx context.Context, rc port.RunContext) (string, error) {
	return o.at().Running(ctx, rc)
}

// newWorker puts a new machine in the place of the worker. The loops of the old one are gone. A loop that starts again on the
// new one has the same script, and goes on behind the turns of its session.
func (in *installation) newWorker(name string) {
	rt := in.w.Runtime(name)
	in.loops = fake.NewExternal(rt)
	in.loops.Serve(wire{in, rt})
	for _, j := range in.jobs {
		for _, run := range j.runs {
			in.loops.Script(run, j.turns...)
		}
	}
}

// loop places an order whose attempts run in the external loop.
func (in *installation) loop(turns ...fake.ExternalTurn) *job {
	return in.submit(core.PriorityOrdered, "done", core.LoopSDK, turns)
}

// turn returns a turn of an external loop. A call is "tool>id".
func turn(calls ...string) fake.ExternalTurn {
	out := fake.ExternalTurn{Text: "I go on.", Takes: time.Second}
	for _, c := range calls {
		name, id, _ := strings.Cut(c, ">")
		out.Calls = append(out.Calls, fake.ExternalCall{ID: c, Tool: name, Arguments: fmt.Sprintf(`{"id":%q}`, id)})
	}
	return out
}

// wire carries the requests of the worker to the copy that holds the run (FG8). rt is the runtime of the worker's machine.
type wire struct {
	in *installation
	rt core.Runtime
}

type said struct {
	v   any
	err error
}

// send asks one copy after the other. A copy that dies in the middle gives no answer. The one that knows the start as an old one
// holds the run.
func (o wire) send(ctx context.Context, fn func(e *engine.Engine) (any, error)) (any, error) {
	err := errors.New("no copy answers")
	for _, c := range o.in.copies {
		q := o.rt.NewQueue(1)
		c.rt.Go("rpc", func() {
			v, err := fn(c.e)
			q.Put(said{v, err})
		})
		for !o.in.w.Killed(c.name) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			v, ok := q.Take(100 * time.Millisecond)
			if !ok {
				continue
			}
			s := v.(said)
			if errors.Is(s.err, engine.ErrOldStart) {
				return nil, port.ErrOldStart
			}
			if s.err == nil {
				return s.v, nil
			}
			err = s.err
			break
		}
	}
	return nil, err
}

// ToolCall implements fake.EngineDoor.
func (o wire) ToolCall(ctx context.Context, rc port.RunContext, start string, c port.ToolCall) (fake.ExternalReply, error) {
	v, err := o.send(ctx, func(e *engine.Engine) (any, error) {
		return e.ExternalToolCall(ctx, rc.Org, rc.Run, engine.ExternalCall{
			Origin: c.Origin, StartID: start, ID: c.ExternalID, Tool: c.Tool, Arguments: c.Arguments,
		})
	})
	if err != nil {
		return fake.ExternalReply{}, err
	}
	r := v.(engine.ExternalResult)
	return fake.ExternalReply{Result: r.Result, Stop: r.Stop}, nil
}

// Mirror implements fake.EngineDoor.
func (o wire) Mirror(ctx context.Context, rc port.RunContext, b fake.MirrorBatch) (uint64, error) {
	v, err := o.send(ctx, func(e *engine.Engine) (any, error) {
		return e.MirrorSession(ctx, rc.Org, rc.Run, engine.ExternalBatch{
			StartID: b.Start, Sequence: b.Sequence, Entries: b.Entries, DroppedBefore: b.DroppedBefore, OpenCallIDs: b.OpenCalls,
		})
	})
	if err != nil {
		return 0, err
	}
	return v.(uint64), nil
}

// End implements fake.EngineDoor.
func (o wire) End(ctx context.Context, rc port.RunContext, end fake.ExternalEnd) error {
	_, err := o.send(ctx, func(e *engine.Engine) (any, error) {
		return nil, e.EndExternalLoop(ctx, rc.Org, rc.Run, engine.ExternalOutcome{
			StartID: end.Start, Kind: uint8(end.Outcome), FinalText: end.FinalText, Turns: end.Turns,
		})
	})
	return err
}

// externalLoop: a copy dies around a call of an external loop, and the loop with its worker. In three of four seeds the next copy
// dies around the start of a new loop: before the entry of the start, between the entry and the start, or after the start. In
// the others the change was made and no batch has it: the attempt ends, and the next one gets the result (FG58). Wherever it
// happened, every change is made once.
func externalLoop(w *kernel.World, s setup, t *tally) {
	s.tools, s.external = workshop()[:4], true
	in := install(w, s)
	in.newWorker("worker")
	in.add("a", 1)
	j := in.loop(turn("set>a"), turn("look>1", "set>b"), fake.ExternalTurn{Text: allDone, Takes: time.Second})
	j.repeats()
	where := pick(w, []struct{ name, first, next string }{
		{"before the entry of the start", "tools/Execute", "engine/journaled"},
		{"between the entry and the start", "tools/Execute", "external/Start"},
		{"after the start", "tools/Execute", "external/Start/answer"},
		{"the change was made", "tools/Execute/answer", ""},
	})
	w.OnPoint("a", where.first, kernel.KillHere().OnlyNth(1)) // the first call: set>a
	if where.next != "" {
		w.OnPoint("b", where.next, kernel.KillHere().OnlyNth(1))
	}
	in.when(in.dead("a"), between(w, 0, 2*time.Second), func() {
		w.Kill("worker")
		in.newWorker("worker-2")
		in.add("b", 2)
	})
	in.when(in.dead("b"), between(w, 0, 3*time.Second), func() { in.add("c", 3) })
	in.ends(3*time.Minute, func() error {
		t.note(where.name, w.Killed("a") && w.Killed("b") == (where.next != ""))
		attempts := 1
		if where.next == "" {
			attempts = 2
		}
		if len(j.runs) != attempts {
			return fmt.Errorf("%s: there were %d attempts, want %d", where.name, len(j.runs), attempts)
		}
		if made := checkers.Targets(in.host.Owner, j.runs...); !slices.Equal(made, []string{"a", "b"}) {
			return fmt.Errorf("%s: the changes are %v, want a and b", where.name, made)
		}
		return j.ended(core.OutcomeFinished, core.OrderDone)
	})
}
