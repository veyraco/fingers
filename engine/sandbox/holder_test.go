package sandbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/sim/kernel"
)

// This file is about the sandbox of a run that another holder had before: what a copy knows of it ends with the copy, and the
// broker says the rest (FG39). The cases are those of docs/notes/proposal-FX-28-1.md.

// next returns the run as the copy that takes it over has it: sessions of its own, under a newer epoch. The old copy does not
// hold the shard any more.
func (r *working) next() *working {
	other := *r.b
	other.fence.Copy, other.fence.Epoch = core.CopyID{2}, r.b.fence.Epoch+1
	other.lost, other.unsure = false, false
	other.s = New(Deps{RT: other.rt, Broker: other.broker, State: other.state, Lease: &other})
	r.b.lost = true
	return &working{b: &other, rc: r.rc, fence: other.fence, row: r.row, left: r.left, turn: r.turn}
}

// asWritten is a text of the engine with the name of a tool.
func asWritten(file, tool string) string {
	return strings.ReplaceAll(texts.Get(file), "{{name}}", tool)
}

// The next holder starts from the newest saved files, whatever the row names, and tells its model exactly when the sandbox
// that the run had is gone (cases 1 to 3).
func TestNextHolder(t *testing.T) {
	for name, c := range map[string]struct {
		first func(b *bench, r *working) (named string) // what happens before the run moves; named is what its row names then
		files string
		told  int
	}{
		"given back after the hold time": {func(b *bench, r *working) string {
			r.write("a", "one")
			b.rt.Sleep(4 * time.Minute)
			r.has(1, false)
			return ""
		}, "one", 1},
		"lost with its copy": {func(b *bench, r *working) string {
			r.write("a", "one")
			r.endTurn()
			b.rt.Sleep(time.Second)
			b.host.Sandboxes.Lose(r.rc.Run)
			return ""
		}, "one", 1},
		"open, and started from saved files": {func(b *bench, r *working) string {
			r.write("a", "one")
			b.rt.Sleep(4 * time.Minute)
			r.reads("a", "one")
			r.has(2, true)
			return ""
		}, "one", 0},
		"the row names older files": {func(b *bench, r *working) string {
			r.write("a", "one")
			named := must(r.b.s.Release(context.Background(), r))
			r.write("a", "two")
			r.endTurn()
			b.rt.Sleep(time.Second)
			b.host.Sandboxes.Lose(r.rc.Run)
			return named
		}, "two", 1},
	} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				r := b.run()
				named := c.first(b, r)
				n := r.next()
				n.row.CheckpointRef = named
				n.reads("a", c.files)
				n.reads("a", c.files)
				n.endTurn()
				n.endTurn()
				if len(n.told) != c.told {
					t.Errorf("the model was told %q, want it %d times", n.told, c.told)
				}
				if got := b.did("find"); got != 2 { // once by each copy, under its epoch
					t.Errorf("the broker was asked %d times what it holds", got)
				}
			})
		})
	}
}

// A command that may not run twice and that an older holder sent does not run again when the sandbox it ran in is gone
// (cases 4 and FG59). One that was only planned runs, and so does one that does no harm.
func TestSentCommandAfterItsSandbox(t *testing.T) {
	const command, file = `{"command":"make"}`, `{"path":"a","content":"one"}`
	lose := func(b *bench, r *working) { b.host.Sandboxes.Lose(r.rc.Run) }
	for name, c := range map[string]struct {
		between func(b *bench, r *working) // what happens before the call is made again
		unsent  bool                       // the run parked before the command was sent
		tool    string
		want    string
		boxes   int // the sandboxes that the run had at the end
		ran     int // the commands that ran in the last of them
	}{
		"the sandbox is gone":        {between: lose, tool: "bash", want: asWritten("engine/tool_result_dropped.txt", "bash"), boxes: 1, ran: 1},
		"the sandbox is still there": {between: func(*bench, *working) {}, tool: "bash", want: "make", boxes: 1, ran: 1},
		"lost between the question and the binding": {between: func(b *bench, r *working) {
			b.w.OnPoint("copy", "sandbox/Bind", kernel.Delay(5*time.Second).OnlyNth(1))
			b.w.Runtime("host").After(time.Second, func() { b.host.Sandboxes.Lose(r.rc.Run) })
		}, tool: "bash", want: asWritten("engine/tool_result_dropped.txt", "bash"), boxes: 2},
		"only planned": {between: lose, unsent: true, tool: "bash", want: "make", boxes: 2, ran: 1},
		"does no harm": {between: lose, tool: "write", want: "ok", boxes: 2, ran: 1},
	} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				arguments := map[string]string{"bash": command, "write": file}[c.tool]
				r := b.run()
				r.gives(map[string]string{"bash": "make", "write": "ok"}[c.tool], c.tool, arguments)
				key := r.key()
				c.between(b, r)
				n := r.next()
				n.unsent = c.unsent
				got, err := n.send(context.Background(), key, c.tool, arguments)
				if err != nil || string(got.Body) != c.want {
					t.Errorf("the call ends with %q and the error %v, want %q", got.Body, err, c.want)
				}
				all := n.boxes()
				if len(all) != c.boxes || len(all[len(all)-1].Ran) != c.ran {
					t.Errorf("the run had the sandboxes %+v", all)
				}
			})
		})
	}
}

// While the broker does not answer the question, nothing runs: a run never starts from older files because the question had no
// answer (FG39). A command that an older holder sent may have run, so nobody can say what became of it.
func TestNoAnswerToTheQuestion(t *testing.T) {
	onBench(t, func(b *bench) {
		b.broker.fails["find"] = -1
		r := b.run()
		began := b.rt.Steady()
		r.gives(asWritten("engine/tool_service_failed.txt", "bash"), "bash", `{"command":"ls"}`)
		if took := b.rt.Steady() - began; took < tryFor || took > tryFor+askFor {
			t.Errorf("the call ends after %s", took)
		}
		n := r.next()
		if got, err := n.send(context.Background(), r.key(), "bash", `{"command":"ls"}`); err == nil {
			t.Errorf("a command that may have run ends with %q", got.Body)
		}
		if b.did("bind") != 0 {
			t.Error("a sandbox was opened without the answer")
		}
		delete(b.broker.fails, "find")
		n.gives("ls", "bash", `{"command":"ls"}`)
		n.gives("ls", "bash", `{"command":"ls"}`)
		if got := b.did("find"); got != 1 {
			t.Errorf("the broker was asked %d times what it holds", got)
		}
	})
}

// A run that is parked or ended by a copy that ran no command of it gives back the sandbox that an older holder left open
// (case 5): the copy that holds it for recovery, and one that has taken it up.
func TestEndWithoutACommand(t *testing.T) {
	for _, away := range []bool{true, false} {
		t.Run(fmt.Sprintf("away %t", away), func(t *testing.T) {
			onBench(t, func(b *bench) {
				r := b.run()
				r.write("a", "one")
				n := r.next()
				n.away = away
				if !away {
					check(n.b.s.Flags(context.Background(), n, false, nil))
				}
				named := must(n.b.s.Release(context.Background(), n))
				r.has(1, false)
				if named == "" {
					t.Error("the end names no files")
				}
				if got := strings.Join(b.broker.log, ", "); got != "find, bind, write, find, save all, release" {
					t.Errorf("the broker did %s", got)
				}
			})
		})
	}
}

// Of a sandbox that an older holder left open, a run that was parked before notes only what its new copy saw: the time up to
// that park is noted already, and nothing is paid twice (MT4).
func TestOlderSandboxIsNotNotedTwice(t *testing.T) {
	for _, parked := range []bool{false, true} {
		t.Run(fmt.Sprintf("parked %t", parked), func(t *testing.T) {
			onBench(t, func(b *bench) {
				r := b.run()
				r.write("a", "one")
				b.rt.Sleep(100 * time.Second)
				// Sessions that know nothing, under the fence that the store takes notes of.
				b.s = New(Deps{RT: b.rt, Broker: b.broker, State: b.state, Lease: b})
				if parked {
					r.row.LastNumber = 1
				}
				r.reads("a", "one")
				b.rt.Sleep(5 * time.Second)
				r.reads("a", "one")
				r.release()
				switch seconds := r.noted(); {
				case parked && (seconds < 4 || seconds > 6):
					t.Errorf("%d seconds are noted, want those of this copy", seconds)
				case !parked && seconds < 105:
					t.Errorf("%d seconds are noted, want all of the sandbox", seconds)
				}
			})
		})
	}
}

// A sandbox that the broker says is gone is not saved or given back again and again: the end does not wait for it, what this
// copy saw of it is noted, and the model is told of the next one (FG39, MT4).
func TestGoneAtTheEnd(t *testing.T) {
	for name, lose := range map[string]func(b *bench, r *working){
		"before the save": func(b *bench, r *working) { b.host.Sandboxes.Lose(r.rc.Run) },
		"between the save and the release": func(b *bench, r *working) {
			b.w.OnPoint("copy", "sandbox/Release", kernel.Delay(5*time.Second))
			b.w.Runtime("host").After(time.Second, func() { b.host.Sandboxes.Lose(r.rc.Run) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				r := b.run()
				r.write("a", "one")
				b.rt.Sleep(10 * time.Second)
				r.write("b", "two")
				lose(b, r)
				began := b.rt.Steady()
				r.release()
				if took := b.rt.Steady() - began; took > 5*time.Second {
					t.Errorf("the end took %s", took)
				}
				if seconds := r.noted(); seconds != 10 {
					t.Errorf("%d seconds are noted", seconds)
				}
				if s := b.s.Stats(); s.Kept != 0 || s.Replaced != 1 {
					t.Errorf("the sessions counted %+v", s)
				}
				r.write("c", "three")
				r.endTurn()
				if len(r.told) != 1 {
					t.Errorf("the model was told %q", r.told)
				}
			})
		})
	}
}

// A sandbox that is gone while the run waits is forgotten at the first try to save it (FG38, FG39).
func TestGoneWhileIdle(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		r.write("a", "one")
		b.host.Sandboxes.Lose(r.rc.Run)
		b.rt.Sleep(time.Hour)
		if s := b.s.Stats(); s.FailedSaves != 1 || s.Replaced != 1 {
			t.Errorf("the sessions counted %+v", s)
		}
		r.write("b", "two")
		r.endTurn()
		if len(r.told) != 1 {
			t.Errorf("the model was told %q", r.told)
		}
	})
}
