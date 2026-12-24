package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/sim/kernel"
)

// Calls that come at the same moment open one sandbox, and two runs never share one (FG38). What comes out of a sandbox is
// content from outside (FG51).
func TestOneSandboxForEachRun(t *testing.T) {
	onBench(t, func(b *bench) {
		b.w.OnPoint("copy", "sandbox/Bind", kernel.Delay(2*time.Second))
		one, other := b.run(), b.run()
		answers := b.rt.NewQueue(5)
		for range 5 {
			b.rt.Go("call", func() {
				r, err := one.call(context.Background(), "bash", `{"command":"ls"}`)
				check(err)
				answers.Put(r.Label)
			})
		}
		for range 5 {
			if label, ok := answers.Take(time.Minute); !ok || label != port.LabelOutsideContent {
				t.Errorf("a result has the label %v", label)
			}
		}
		if n := b.did("bind"); n != 1 {
			t.Errorf("five calls asked for %d sandboxes", n)
		}
		one.write("a", "of one")
		other.gives("there is no file a", "read", `{"path":"a"}`)
		one.has(1, true)
		other.has(1, true)
	})
}

// The broker has the flags of the run before a command starts, also in the next sandbox, and flags alone open none (FG51).
func TestFlagsComeFirst(t *testing.T) {
	onBench(t, func(b *bench) {
		ctx, r := context.Background(), b.run()
		var hosts []string
		b.broker.before = func(sb port.SandboxRef) error {
			for _, box := range r.boxes() {
				if box.Ref == sb && box.Open && (!box.Private || !slices.Equal(box.Hosts, hosts)) {
					return fmt.Errorf("a command starts in %s with private %t and the hosts %q", sb.ID, box.Private, box.Hosts)
				}
			}
			return nil
		}
		hosts = []string{"example.com"}
		check(b.s.Flags(ctx, r, true, hosts))
		r.has(0, false)
		b.broker.fails["flags"] = 3
		r.write("a", "one")

		hosts = []string{"example.com", "example.org"}
		check(b.s.Flags(ctx, r, true, hosts)) // an open sandbox hears of it at once
		if box := r.boxes()[0]; !slices.Equal(box.Hosts, hosts) {
			t.Errorf("the open sandbox knows the hosts %q", box.Hosts)
		}
		b.host.Sandboxes.Lose(r.rc.Run)
		r.gives("there is no file a", "read", `{"path":"a"}`)
		r.has(2, true)

		// Without the flags nothing runs, and the model is told that the call failed.
		b.broker.fails["flags"] = -1
		hosts = append(hosts, "example.net")
		check(b.s.Flags(ctx, r, true, hosts))
		r.gives(strings.ReplaceAll(texts.Get("engine/tool_service_failed.txt"), "{{name}}", "bash"), "bash", `{"command":"no"}`)
	})
}

// The end of a turn does not wait for the files, the next command does (FG39).
func TestSaveInTheBackground(t *testing.T) {
	onBench(t, func(b *bench) {
		b.w.OnPoint("copy", "sandbox/Save", kernel.Delay(5*time.Second))
		r := b.run()
		r.write("a", "one")
		began := b.rt.Steady()
		r.endTurn()
		if took := b.rt.Steady() - began; took != 0 {
			t.Errorf("the turn waited %s for the files", took)
		}
		r.reads("a", "one")
		if took := b.rt.Steady() - began; took != 5*time.Second {
			t.Errorf("the next command started after %s", took)
		}
		r.endTurn() // nothing changed
		b.rt.Sleep(time.Minute)
		if got := strings.Join(b.broker.log, ", "); got != "find, bind, write, save, read" {
			t.Errorf("the broker did %s", got)
		}
		if r.saved() == "" || len(r.told) > 0 {
			t.Errorf("the saved files have the name %q, and the model was told %q", r.saved(), r.told)
		}
	})
}

// Files that cannot be saved hold up neither the next command nor the end of the run, and their sandbox is never given back.
func TestFilesCannotBeSaved(t *testing.T) {
	onBench(t, func(b *bench) {
		b.broker.fails["save"], b.broker.fails["save all"] = -1, -1
		r := b.run()
		r.write("a", "one")
		r.endTurn()
		b.rt.Sleep(10 * time.Second)
		began := b.rt.Steady()
		r.reads("a", "one")
		if took := b.rt.Steady() - began; took > 3*time.Second {
			t.Errorf("a command waited %s for a save that fails", took)
		}
		b.rt.Sleep(20 * time.Minute)
		r.has(1, true) // while the run is here nothing forces it to lose its files
		r.release()
		r.has(1, true) // it stays with the broker
		if s := b.s.Stats(); s.FailedSaves == 0 || s.GivenBack != 0 || s.Kept != 1 {
			t.Errorf("the sessions counted %+v", s)
		}
	})
}

// A sandbox without a command is kept for three minutes, and for no more than a tenth of the time that is left. A running
// command is not idle, however long it takes (FG38, S-101).
func TestHoldTime(t *testing.T) {
	onBench(t, func(b *bench) {
		slow(b.host, "build", 10*time.Minute)
		r := b.run()
		r.write("a", "one")
		r.gives("build", "bash", `{"command":"build"}`)
		b.rt.Sleep(3*time.Minute - time.Second)
		r.has(1, true)
		b.rt.Sleep(2 * time.Second)
		r.has(1, false)

		r.left = 100 * time.Second
		r.reads("a", "one") // the next one starts from the saved files
		b.rt.Sleep(9 * time.Second)
		r.has(2, true)
		b.rt.Sleep(2 * time.Second)
		r.has(2, false)

		r.endTurn()
		r.endTurn()
		r.release()
		r.has(2, false)
		if len(r.told) != 1 || r.told[0] != texts.Get("engine/sandbox_replaced.txt") {
			t.Errorf("the model was told %q", r.told)
		}
		held := b.db.Intervals(r.rc.Org, r.rc.Run)
		if want := int64(13*60 + 10); len(held) != 1 || held[0].SandboxSeconds != want {
			t.Errorf("the run was held in %+v, want %d seconds of a sandbox", held, want)
		}
	})
}

// A copy that does not hold the run any more leaves the sandbox to the next holder, also when it loses the run between two tries
// to give the sandbox back after the hold time.
func TestLostRunKeepsItsSandbox(t *testing.T) {
	for _, after := range []time.Duration{0, 3*time.Minute + time.Second} {
		t.Run(fmt.Sprintf("lost after %s", after), func(t *testing.T) {
			onBench(t, func(b *bench) {
				b.broker.fails["release"] = 4 // the tries take 1.5 seconds
				r := b.run()
				r.write("a", "one")
				b.rt.Sleep(after)
				b.lost = true
				b.rt.Sleep(time.Hour)
				r.has(1, true)
				if len(b.s.boxes) != 0 {
					t.Errorf("%d runs are still known", len(b.s.boxes))
				}
			})
		})
	}
}

// The last save can take long, and so can the tries to give the sandbox back. The copy can lose the run in that time. Then the
// next holder may work in the sandbox, so it is not given back. While the lease cannot be proved the end waits, but not for ever,
// and it does not try again to give the sandbox back.
func TestLostWhileEnding(t *testing.T) {
	for _, c := range []struct {
		name  string
		other func(b *bench) // what happens during the save, which takes 5 seconds, or after it
		open  bool           // the sandbox stays open
		kept  uint64
		known int // the runs that the copy still knows
	}{
		{"lost", func(b *bench) {
			b.rt.Sleep(2 * time.Second)
			b.lost = true
		}, true, 0, 0},
		{"not sure, then lost", func(b *bench) {
			b.unsure = true
			b.rt.Sleep(8 * time.Second)
			b.lost = true
		}, true, 0, 0},
		{"not sure any more", func(b *bench) { b.unsure = true }, true, 1, 1},
		{"not sure for a while", func(b *bench) {
			b.unsure = true
			b.rt.Sleep(8 * time.Second)
			b.unsure = false
		}, false, 0, 1},
		// The first four tries to give it back fail; they are made in the first 0.7 seconds after the save, the fifth after 1.5.
		{"lost between two tries", func(b *bench) {
			b.broker.fails["release"] = 4
			b.rt.Sleep(6 * time.Second)
			b.lost = true
		}, true, 0, 0},
		{"not sure between two tries", func(b *bench) {
			b.broker.fails["release"] = 4
			b.rt.Sleep(6 * time.Second)
			b.unsure = true
		}, true, 1, 1},
		{"given back at the fifth try", func(b *bench) { b.broker.fails["release"] = 4 }, false, 0, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				b.w.OnPoint("copy", "sandbox/Save", kernel.Delay(5*time.Second))
				r := b.run()
				r.write("a", "one")
				b.rt.Go("other", func() { c.other(b) })
				began := b.rt.Steady()
				r.release()
				if took := b.rt.Steady() - began; took > time.Minute {
					t.Errorf("the end took %s", took)
				}
				r.has(1, c.open)
				if s := b.s.Stats(); s.Kept != c.kept || len(b.s.boxes) != c.known {
					t.Errorf("the copy knows %d runs and counted %+v", len(b.s.boxes), s)
				}
				b.unsure = false
			})
		})
	}
}

// A stop can come while the broker opens a sandbox whose name never arrives. The end asks for it again to give it back, but not
// when the copy has lost the run: the next holder may work in it.
func TestLostWhileOpening(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost %t", lost), func(t *testing.T) {
			onBench(t, func(b *bench) {
				b.w.OnPoint("copy", "sandbox/Bind", kernel.Delay(5*time.Second).OnlyNth(1))
				b.w.OnPoint("copy", "sandbox/Bind/answer", kernel.Fail().OnlyNth(1))
				r := b.run()
				ctx, stop := context.WithCancel(context.Background())
				b.rt.Go("stop", func() {
					b.rt.Sleep(time.Second)
					stop()
				})
				if _, err := r.call(ctx, "bash", `{"command":"ls"}`); !errors.Is(err, context.Canceled) {
					t.Errorf("the call ends with %v", err)
				}
				r.has(1, true)
				b.lost = lost
				r.release()
				r.has(1, lost)
				if asked := b.did("bind") > 0; asked == lost {
					t.Errorf("the end asked for the sandbox: %t", asked)
				}
			})
		})
	}
}

// When a sandbox is lost the next one starts from the last saved files, and the model is told once. A call runs again when that
// does no harm; a command does not, because it may have done something outside before (FG39).
func TestLostSandbox(t *testing.T) {
	onBench(t, func(b *bench) {
		slow(b.host, "slow", 10*time.Second)
		r := b.run()
		loseLater := func() {
			b.w.Runtime("host").After(5*time.Second, func() { b.host.Sandboxes.Lose(r.rc.Run) })
		}
		r.write("a", "one")
		r.endTurn()
		b.rt.Sleep(time.Second)
		r.write("b", "two")
		b.host.Sandboxes.Lose(r.rc.Run)
		r.reads("a", "one")
		r.gives("there is no file b", "read", `{"path":"b"}`)
		r.endTurn()
		r.endTurn()
		if len(r.told) != 1 {
			t.Errorf("the model was told %q", r.told)
		}

		loseLater()
		r.write("c", "slow")
		loseLater()
		r.gives(texts.Get("engine/tool_result_dropped.txt"), "bash", `{"command":"slow"}`)
		r.reads("a", "one")
		r.endTurn()
		if len(r.told) != 2 {
			t.Errorf("the model was told %q", r.told)
		}
		r.has(4, true)
		if s := b.s.Stats(); s.Opened != 4 || s.Replaced != 3 || s.NotRepeated != 1 {
			t.Errorf("the sessions counted %+v", s)
		}
	})
}

// The seconds of a sandbox that is lost between two commands are noted up to the last call that its broker answered, although
// the broker cannot say them any more (MT4).
func TestLostSandboxIsNoted(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		r.write("a", "one")
		b.rt.Sleep(10 * time.Second)
		r.write("b", "two")
		b.rt.Sleep(5 * time.Second)
		b.host.Sandboxes.Lose(r.rc.Run)
		r.write("c", "three")
		r.has(2, true)
		if seconds := r.noted(); seconds != 10 {
			t.Errorf("%d seconds are noted, want 10", seconds)
		}
	})
}

// The same key brings the result of the command that ran, when only its answer was lost.
func TestLostAnswer(t *testing.T) {
	onBench(t, func(b *bench) {
		b.w.OnPoint("copy", "sandbox/Exec/answer", kernel.Fail().OnlyNth(1))
		r := b.run()
		r.gives("ls", "bash", `{"command":"ls"}`)
		r.has(1, true)
		if ran := r.boxes()[0].Ran; len(ran) != 1 {
			t.Errorf("the command ran as %v", ran)
		}
		r.endTurn()
		if len(r.told) > 0 {
			t.Errorf("the model was told %q", r.told)
		}

		// A broker that stays away: the run learns that nobody knows what became of the command.
		b.broker.fails["exec"] = -1
		if _, err := r.call(context.Background(), "bash", `{"command":"ls"}`); err == nil {
			t.Error("a command that may have run counts as one that did not")
		}
	})
}

// Before a run stops working here all its files are saved and its sandbox is given back, once. When it comes back it gets
// another one with these files, and the model is told (FG39).
func TestRelease(t *testing.T) {
	onBench(t, func(b *bench) {
		r, idle := b.run(), b.run()
		idle.release()
		idle.has(0, false)
		r.write("a", "one")
		r.release()
		r.release()
		if got := strings.Join(b.broker.log, ", "); got != "find, bind, write, save all, release" {
			t.Errorf("the broker did %s", got)
		}
		r.reads("a", "one")
		r.endTurn()
		r.has(2, true)
		if len(r.told) != 1 {
			t.Errorf("the model was told %q", r.told)
		}
		r.release()

		// A run that never comes back is forgotten.
		b.rt.Sleep(time.Hour)
		if len(b.s.boxes) != 0 {
			t.Errorf("%d runs are still known", len(b.s.boxes))
		}
	})
}

// A stop can come while the sandbox is being opened. The sandbox is given back all the same.
func TestStopWhileOpening(t *testing.T) {
	onBench(t, func(b *bench) {
		b.w.OnPoint("copy", "sandbox/Bind/answer", kernel.Delay(5*time.Second))
		r := b.run()
		ctx, stop := context.WithCancel(context.Background())
		b.rt.Go("call", func() {
			if _, err := r.call(ctx, "bash", `{"command":"ls"}`); !errors.Is(err, context.Canceled) {
				t.Errorf("the call ends with %v", err)
			}
		})
		b.rt.Sleep(time.Second)
		stop()
		r.release()
		r.has(1, false)
		if b.did("bash") != 0 {
			t.Error("the command ran after the stop")
		}
	})
}
