package sandbox

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
	"github.com/veyraco/fingers/sim/kernel"
	"github.com/veyraco/fingers/toolcall"
)

// This file is about commands that may not run twice when two things fail: first their sandbox, then the copy that looks after
// the run. What became of them is written before the run gets another sandbox (box.keepResults).

// notAgain is what the row of a command says that lost its sandbox.
func notAgain(tool string) string {
	return fmt.Sprint(core.ChangeDone, " ", toolcall.StoredResult(says("engine/tool_result_dropped.txt", tool)))
}

// Two commands run beside each other and lose their sandbox. The rows of both have their results before the broker is asked for
// another one, also when the store fails for a moment.
func TestRowsBeforeTheNextSandbox(t *testing.T) {
	onBench(t, func(b *bench) {
		slow(b.host, "slow", 10*time.Second)
		r := b.run()
		r.gives("quick", "bash", `{"command":"quick"}`) // answered, and its result is not in the journal yet
		quick := r.key()
		want := map[core.ToolKey]string{quick: fmt.Sprint(core.ChangeDone, " ", toolcall.StoredResult(port.ToolResult{
			Status: port.ToolOK, Label: port.LabelOutsideContent, Body: []byte("quick"),
		}))}
		b.rows.fails = 1
		b.broker.binds = func() {
			for key, text := range want {
				if got := b.rows.settled[key]; got != text {
					t.Errorf("the run gets another sandbox while the row of %s says %q, want %q", key, got, text)
				}
			}
		}
		both := b.rt.NewQueue(2)
		for call := quick; call.Call < 3; {
			call.Call++
			want[call] = notAgain("bash")
			b.rt.Go("command", func() {
				got, err := r.send(context.Background(), call, "bash", `{"command":"slow"}`)
				if err != nil {
					got.Body = []byte(err.Error())
				}
				both.Put(string(got.Body))
			})
		}
		b.rt.Sleep(5 * time.Second)
		b.host.Sandboxes.Lose(r.rc.Run)
		for range 2 {
			if got, _ := both.Take(time.Minute); got != asWritten("engine/tool_result_dropped.txt", "bash") {
				t.Errorf("a command ends with %q", got)
			}
		}
		r.has(2, true)
		if ran := r.boxes()[1].Ran; len(ran) != 0 {
			t.Errorf("the second sandbox ran %v", ran)
		}

		// Their results are in the journal now, and nothing is written about them any more.
		r.endTurn()
		clear(b.rows.settled)
		clear(want)
		b.host.Sandboxes.Lose(r.rc.Run)
		r.gives("there is no file a", "read", `{"path":"a"}`)
		if len(b.rows.settled) != 0 {
			t.Errorf("the rows say again %q", b.rows.settled)
		}
	})
}

// The run gets no other sandbox while the rows cannot be written.
func TestNoSandboxWithoutTheRows(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		r.gives("make", "bash", `{"command":"make"}`)
		b.host.Sandboxes.Lose(r.rc.Run)
		b.rows.fails = 1 << 20
		if got, err := r.call(context.Background(), "read", `{"path":"a"}`); err == nil {
			t.Errorf("the call ends with %q", got.Body)
		}
		if n := len(r.boxes()); n != 1 {
			t.Errorf("the run had %d sandboxes", n)
		}
	})
}

// A copy that takes the run over writes the rows of the older holder too, before a reading call gets another sandbox. A command
// that was only planned, one of another run and one that may run twice are left alone.
func TestRowsOfTheOlderHolder(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		r.gives("make", "bash", `{"command":"make"}`)
		row := func(call uint16, change func(*runstate.ChangeRow)) runstate.ChangeRow {
			key := r.key()
			key.Call = call
			c := runstate.ChangeRow{Key: key, Run: key.Run, Tool: "bash", Sandbox: true, Effect: core.EffectNotRepeatable, State: core.ChangePlanned}
			change(&c)
			return c
		}
		b.rows.open = []runstate.ChangeRow{
			row(1, func(c *runstate.ChangeRow) { c.State = core.ChangeDone }),
			row(2, func(*runstate.ChangeRow) {}),
			row(3, func(c *runstate.ChangeRow) { c.Effect = core.EffectRepeatable }),
			row(4, func(c *runstate.ChangeRow) { c.State = core.ChangeUnknown }),
			row(5, func(c *runstate.ChangeRow) { c.Key.Run[0]++ }),
			row(6, func(c *runstate.ChangeRow) { c.State, c.ResultRef = core.ChangeDone, "{}" }),
		}
		b.host.Sandboxes.Lose(r.rc.Run)
		n := r.next()
		n.turn++
		n.gives("there is no file a", "read", `{"path":"a"}`)
		for call, want := range map[uint16]string{1: notAgain("bash"), 2: notAgain("bash"), 3: "", 4: "", 5: "", 6: ""} {
			key := r.key()
			if key.Call = call; call == 5 {
				key.Run[0]++
			}
			if got := b.rows.settled[key]; got != want {
				t.Errorf("the row of call %d says %q, want %q", call, got, want)
			}
		}

		clear(b.rows.settled)
		b.host.Sandboxes.Lose(r.rc.Run)
		parked := n.next()
		parked.unsent = true
		parked.gives("there is no file a", "read", `{"path":"a"}`)
		if len(b.rows.settled) != 0 {
			t.Errorf("the rows of commands that were never sent say %q", b.rows.settled)
		}
	})
}

// Two failures of a whole job: the sandbox is lost during the second of two commands of one answer, and the copy dies when it
// asks for the next sandbox, before the broker hears of it and after it. No command begins twice, and the model reads what
// became of each.
func TestTheSandboxAndThenTheCopy(t *testing.T) {
	for _, point := range []string{"sandbox/Bind", "sandbox/Bind/answer"} {
		t.Run(point, func(t *testing.T) {
			inOffice(t, 5, func(o *office) func() {
				o.add("a", 1)
				o.add("b", 2)
				for _, name := range []string{"a", "b"} {
					o.w.OnPoint(name, point, kernel.KillHere().OnlyNth(2))
				}
				j := o.place(7200)
				j.says(0, runs("quick"), runs("slow"))
				j.says(0, reads("notes"))
				for range 3 { // an answer that was lost with its copy is not given again
					j.says(0)
				}
				o.after(func() bool { return o.begun["slow"] > 0 }, 5*time.Second, func() { o.host.Sandboxes.Lose(j.rc.Run) })
				return func() {
					messages := j.finished()
					j.told(messages, "did quick", 1)
					j.told(messages, asWritten("engine/tool_result_dropped.txt", "bash"), 1)
					if o.begun["quick"] != 1 || o.begun["slow"] != 1 {
						t.Errorf("the commands began %v", o.begun)
					}
					if !o.w.Killed("a") && !o.w.Killed("b") {
						t.Error("no copy died")
					}
				}
			})
		})
	}
}
