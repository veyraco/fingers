package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/port"
)

// also makes one more call in the step that the run is in, and wants a text from it.
func (r *working) also(number uint16, want, tool, arguments string) {
	r.b.t.Helper()
	key := r.key()
	key.Call = number
	got, err := r.send(context.Background(), key, tool, arguments)
	if err != nil || string(got.Body) != want {
		r.b.t.Errorf("%s %s gives %q and the error %v, want %q", tool, arguments, got.Body, err, want)
	}
	if got.Leaving {
		r.b.t.Errorf("%s %s passes the mark of its sandbox on", tool, arguments)
	}
}

// wants fails the test when the broker did not do something this often.
func (b *bench) wants(what string, times int) {
	b.t.Helper()
	if n := b.did(what); n != times {
		b.t.Errorf("the broker did %q %d times, want %d: %q", what, n, times, b.broker.log)
	}
}

// A sandbox that is about to go takes every call of the step, is given back right behind it without the hold time, and the
// next call opens another one from its files. A sandbox of which nothing was said is held as always.
func TestLeavingSandbox(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		r.write("a", "one")
		b.host.Sandboxes.MarkLeaving(r.rc.Run)
		r.turn++
		r.also(1, "ok", "write", `{"path":"b","content":"two"}`)
		b.host.Sandboxes.MarkLeaving(r.rc.Run) // a second mark changes nothing
		r.also(2, "ok", "write", `{"path":"c","content":"three"}`)
		r.also(3, "one", "read", `{"path":"a"}`)
		b.wants("release", 0)
		r.has(1, true)
		r.endTurn()
		b.rt.Sleep(time.Second)
		b.wants("save all", 1)
		b.wants("release", 1)
		r.has(1, false)
		if n := len(r.boxes()[0].Ran); n != 4 {
			t.Errorf("%d calls ran in the sandbox that left", n)
		}
		if lost := b.s.Lost(r); lost != 0 {
			t.Errorf("%s count as lost", lost)
		}
		if s := b.s.Stats(); s.Left != 1 || s.Replaced != 0 || s.NotRepeated != 0 {
			t.Errorf("%+v", s)
		}
		r.reads("c", "three")
		r.has(2, true)
		r.endTurn()
		b.rt.Sleep(2 * time.Minute)
		b.wants("release", 1)
		b.rt.Sleep(2 * time.Minute) // the hold time of 3 minutes is over
		b.wants("release", 2)
		if s := b.s.Stats(); s.Left != 1 || s.Idle != 1 {
			t.Errorf("%+v", s)
		}
	})
}

// A sandbox that is about to go is not given back before its files are stored. While they are not, it is kept and used as
// any other, and the end of the next step tries again.
func TestLeavingSandboxWaitsForAStoredSave(t *testing.T) {
	for name, taken := range map[string]bool{"a later save succeeds": false, "the machine goes first": true} {
		t.Run(name, func(t *testing.T) {
			onBench(t, func(b *bench) {
				r := b.run()
				r.write("a", "one")
				r.endTurn()
				b.host.Sandboxes.MarkLeaving(r.rc.Run)
				b.broker.fails["save all"] = -1
				r.write("b", "two")
				r.endTurn()
				b.rt.Sleep(time.Minute) // past the tries of the save of all files
				b.wants("save", 2)      // the changed files are saved as at the end of any step
				b.rt.Sleep(9 * time.Minute)
				b.wants("release", 0)
				r.has(1, true)
				if s := b.s.Stats(); s.FailedSaves == 0 || s.Left != 0 {
					t.Errorf("%+v", s)
				}
				delete(b.broker.fails, "save all")
				if taken {
					b.host.Sandboxes.Lose(r.rc.Run)
					r.call(context.Background(), "read", `{"path":"a"}`)
					r.reads("a", "one")
					r.endTurn()
					if len(r.told) != 1 || !strings.Contains(r.told[0], replaced) {
						t.Errorf("the model was told %q", r.told)
					}
					return
				}
				r.write("c", "three")
				r.has(1, true)
				r.endTurn()
				b.rt.Sleep(time.Second)
				r.has(1, false)
				b.wants("release", 1)
				r.reads("b", "two")
				r.reads("c", "three")
				r.has(2, true)
			})
		})
	}
}

// A sandbox without a change since its last save is not given back either when the save of all files fails: what is stored
// of it may not be all.
func TestLeavingSandboxWithoutAChangeWaitsForAStoredSave(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		r.write("a", "one")
		r.endTurn()
		b.host.Sandboxes.MarkLeaving(r.rc.Run)
		b.broker.fails["save all"] = -1
		r.reads("a", "one")
		r.endTurn()
		b.rt.Sleep(time.Minute) // past the tries, under the hold time
		b.wants("release", 0)
		r.has(1, true)
	})
}

// The hold time can pass while a step still waits for something else. A sandbox that is leaving is then too given back only
// behind a save that succeeded, also when nothing changed since the last one.
func TestLeavingSandboxAtTheHoldTime(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		r.write("a", "one")
		r.endTurn()
		b.host.Sandboxes.MarkLeaving(r.rc.Run)
		b.broker.fails["save all"] = -1
		r.reads("a", "one")
		b.rt.Sleep(10 * time.Minute)
		b.wants("release", 0)
		r.has(1, true)
	})
}

// The end of the step can find the turn taken, here by the flags. The next command is not sent to the leaving sandbox then
// either, whoever gets the turn first.
func TestLeavingSandboxWhenTheTurnIsTaken(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		b.host.Sandboxes.MarkLeaving(r.rc.Run) // there is none yet, so this marks nothing
		r.write("a", "one")
		b.host.Sandboxes.MarkLeaving(r.rc.Run)
		r.reads("a", "one")
		b.broker.takes["flags"] = 5 * time.Second
		b.rt.Go("flags", func() { check(b.s.Flags(context.Background(), r, true, nil)) })
		b.rt.Sleep(time.Second)
		r.endTurn()
		r.reads("a", "one")
		r.has(2, true)
		b.wants("release", 1)
		if n := len(r.boxes()[0].Ran); n != 2 {
			t.Errorf("%d calls ran in the sandbox that left", n)
		}
	})
}

// In a whole run the calls of one step all run in the sandbox that is leaving, and the step after it works in the next one:
// nothing runs again and no time is noted as lost.
func TestRunMovesBetweenTwoSteps(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		a := o.add("a", 1)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(10*time.Second, writes("notes", "closes at seven"), writes("days", "monday"), reads("notes"))
		j.says(0, reads("days"))
		j.says(0)
		o.after(func() bool { return len(j.boxes()) == 1 && len(j.boxes()[0].Ran) == 1 }, time.Second, func() {
			o.host.Sandboxes.MarkLeaving(j.rc.Run)
		})
		return func() {
			messages := j.finished()
			j.told(messages, "closes at seven", 2)
			j.told(messages, replaced, 1) // as after the hold time
			boxes := j.boxes()
			if len(boxes) != 2 || !boxes[0].Released || len(boxes[0].Ran) != 4 || len(boxes[1].Ran) != 1 || !boxes[1].Ref.Restored {
				t.Fatalf("the run had the sandboxes %+v", boxes)
			}
			if s := a.s.Stats(); s.Left != 1 || s.NotRepeated != 0 || j.row().FaultSeconds != 0 {
				t.Errorf("%+v, %d s lost", s, j.row().FaultSeconds)
			}
		}
	})
}

// The mark never reaches what stands behind the sessions.
func TestLeavingIsReadAndTakenOut(t *testing.T) {
	onBench(t, func(b *bench) {
		r := b.run()
		r.write("a", "one")
		b.host.Sandboxes.MarkLeaving(r.rc.Run)
		got, err := r.call(context.Background(), "read", `{"path":"a"}`)
		if err != nil || got.Leaving || got.Status != port.ToolOK {
			t.Errorf("%+v %v", got, err)
		}
	})
}
