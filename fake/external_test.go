package fake

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// door is an engine as a worker sees it. It keeps the first result of every external id.
type door struct {
	results map[string]ExternalReply
	calls   int // calls that were really made
	stopAt  int // the call after which the loop must end; 0 = none
	batches []MirrorBatch
	ends    []ExternalEnd
	down    int // so many tool calls and mirror batches get no answer
	endDown int // so many reports of the end get no answer
}

func (d *door) lost() error {
	if d.down > 0 {
		d.down--
		return errors.New("no answer")
	}
	return nil
}

func (d *door) ToolCall(_ context.Context, _ port.RunContext, call port.ToolCall) (ExternalReply, error) {
	if call.Origin != port.OriginSDKLoop {
		return ExternalReply{}, fmt.Errorf("origin %d", call.Origin)
	}
	reply, known := d.results[call.ExternalID]
	if !known {
		d.calls++
		reply = ExternalReply{
			Result: port.ToolResult{Status: port.ToolOK, Body: fmt.Appendf(nil, "result %d", d.calls)}, Stop: d.calls == d.stopAt,
		}
		d.results[call.ExternalID] = reply
	}
	return reply, d.lost()
}

func (d *door) Mirror(_ context.Context, _ port.RunContext, batch MirrorBatch) (uint64, error) {
	if err := d.lost(); err != nil {
		return 0, err
	}
	d.batches = append(d.batches, batch)
	return batch.Sequence, nil
}

func (d *door) End(_ context.Context, _ port.RunContext, end ExternalEnd) error {
	if d.endDown > 0 {
		d.endDown--
		return errors.New("no answer")
	}
	d.ends = append(d.ends, end)
	return nil
}

func externalBench(t *testing.T, turns ...ExternalTurn) (*bench, *door, port.ExternalStart) {
	t.Helper()
	b := newBench(t)
	b.rc.Loop = core.LoopSDK
	d := &door{results: map[string]ExternalReply{}}
	b.host.External.Serve(d)
	b.host.External.Script(b.rc.Run, turns...)
	return b, d, port.ExternalStart{
		Conn: ModelAnthropic(), Prompt: []byte("Count the seeds."), MaxTurns: 10, Tools: []port.ToolDef{{Name: "records__get"}},
	}
}

func seedTurns() []ExternalTurn {
	return []ExternalTurn{
		{Text: "I look.", Calls: []ExternalCall{{ID: "x1", Tool: "records__get", Arguments: `{"id":"a"}`, Twice: true}}, Takes: time.Second},
		{Text: "And again.", Calls: []ExternalCall{{ID: "x2", Tool: "records__get", Arguments: `{"id":"b"}`}}, Takes: time.Second},
		{Text: "Nine seeds.", Takes: time.Second},
	}
}

func TestExternalLoopCallsBack(t *testing.T) {
	b, d, in := externalBench(t, seedTurns()...)
	d.down = 2
	b.play(func() {
		if err := b.ports.External.Start(t.Context(), b.rc, in); err != nil {
			t.Fatal(err)
		}
		if err := b.ports.External.Start(t.Context(), b.rc, in); !errors.Is(err, ErrLoopRuns) {
			t.Errorf("a second start: %v", err)
		}
	})
	if want := []ExternalEnd{{ExternalFinished, "Nine seeds.", 3}}; !slices.Equal(d.ends, want) {
		t.Errorf("the loop ended with %+v", d.ends)
	}
	var bodies []string
	for _, r := range b.host.External.Replies(b.rc.Run) {
		bodies = append(bodies, string(r.Result.Body))
	}
	if want := []string{"result 1", "result 1", "result 2"}; !slices.Equal(bodies, want) || d.calls != 2 {
		t.Errorf("the worker got %q from %d calls", bodies, d.calls)
	}
	if len(d.batches) != 3 || d.batches[2].Sequence != 3 {
		t.Errorf("mirrored %+v", d.batches)
	}
}

// The engine copy dies and the next holder serves the run 15 seconds later, after the lease of 10 seconds. The loop
// goes on where it was, and its last word arrives.
func TestExternalLoopOutlivesATakeover(t *testing.T) {
	for name, silence := range map[string]func(d *door){
		"during a call":  func(d *door) { d.down = math.MaxInt },
		"during the end": func(d *door) { d.endDown = math.MaxInt },
	} {
		b, first, in := externalBench(t, seedTurns()...)
		silence(first)
		next := &door{results: first.results} // what the first holder recorded is there for the next one
		b.play(func() {
			if err := b.ports.External.Start(t.Context(), b.rc, in); err != nil {
				t.Fatal(err)
			}
			b.copy.Sleep(3*time.Second + 15*time.Second) // the script takes three
			b.host.External.Serve(next)
		})
		if want := []ExternalEnd{{ExternalFinished, "Nine seeds.", 3}}; !slices.Equal(next.ends, want) || len(first.ends) != 0 {
			t.Errorf("%s: the loop ended with %+v at the first holder and %+v at the next", name, first.ends, next.ends)
		}
		if n := first.calls + next.calls; n != 2 {
			t.Errorf("%s: %d calls were made", name, n)
		}
	}
}

func TestStopEndsTheRepeatsOfTheReport(t *testing.T) {
	b, d, in := externalBench(t, seedTurns()...)
	d.endDown = math.MaxInt
	b.play(func() {
		if err := b.ports.External.Start(t.Context(), b.rc, in); err != nil {
			t.Fatal(err)
		}
		b.copy.Sleep(10 * time.Second)
		if err := b.ports.External.Start(t.Context(), b.rc, in); !errors.Is(err, ErrLoopRuns) {
			t.Errorf("a start before the end was reported: %v", err)
		}
		if err := b.ports.External.Stop(t.Context(), b.rc); err != nil {
			t.Fatal(err)
		}
		b.copy.Sleep(time.Second)
		d.endDown = 0
		if err := b.ports.External.Start(t.Context(), b.rc, in); err != nil {
			t.Errorf("a start after the stop: %v", err)
		}
	})
	if len(d.ends) != 1 {
		t.Errorf("the ends are %+v", d.ends)
	}
}

func TestExternalLoopEndsEarly(t *testing.T) {
	for name, c := range map[string]struct {
		change func(d *door, in *port.ExternalStart)
		want   ExternalEnd
	}{
		"the engine says stop": {func(d *door, _ *port.ExternalStart) { d.stopAt = 1 }, ExternalEnd{ExternalStopped, "", 1}},
		"no turn is left":      {func(_ *door, in *port.ExternalStart) { in.MaxTurns = 2 }, ExternalEnd{ExternalMaxTurns, "", 2}},
	} {
		b, d, in := externalBench(t, seedTurns()...)
		c.change(d, &in)
		b.play(func() {
			if err := b.ports.External.Start(t.Context(), b.rc, in); err != nil {
				t.Fatal(err)
			}
		})
		if !slices.Equal(d.ends, []ExternalEnd{c.want}) {
			t.Errorf("%s: the loop ended with %+v", name, d.ends)
		}
	}
}

func TestExternalLoopIsStopped(t *testing.T) {
	b, d, in := externalBench(t, seedTurns()...)
	b.play(func() {
		if err := b.ports.External.Start(t.Context(), b.rc, in); err != nil {
			t.Fatal(err)
		}
		b.copy.Sleep(1500 * time.Millisecond)
		if err := b.ports.External.Stop(t.Context(), b.rc); err != nil {
			t.Fatal(err)
		}
	})
	if !slices.Equal(d.ends, []ExternalEnd{{ExternalStopped, "", 1}}) || d.calls != 1 {
		t.Errorf("the loop ended with %+v after %d calls", d.ends, d.calls)
	}
}

// A lost batch leaves no gap in the numbers, and a resumed session begins after the last mirrored turn.
func TestExternalSessionIsMirroredAndResumed(t *testing.T) {
	turns := seedTurns()
	turns[1].LoseMirror = true
	b, d, in := externalBench(t, turns...)
	b.play(func() {
		if err := b.ports.External.Start(t.Context(), b.rc, in); err != nil {
			t.Fatal(err)
		}
		b.copy.Sleep(time.Minute)
		if len(d.batches) != 2 || d.batches[1].Sequence != 2 || d.batches[0].DroppedBefore || !d.batches[1].DroppedBefore {
			t.Fatalf("mirrored %+v", d.batches)
		}
		in.Resume = d.batches[0].Entries
		if err := b.ports.External.Start(t.Context(), b.rc, in); err != nil {
			t.Fatal(err)
		}
	})
	if last := d.ends[len(d.ends)-1]; last != (ExternalEnd{ExternalFinished, "Nine seeds.", 2}) || d.calls != 2 {
		t.Errorf("the resumed loop ended with %+v after %d calls", last, d.calls)
	}
}
