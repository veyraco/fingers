package sandbox

import (
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// The tests of a run for whose sandbox there is no room: the engine, the life cycle and the sessions together.

// atWork runs fn a while after the broker first had no room.
func (o *office) atWork(later time.Duration, fn func()) {
	o.after(func() bool { return o.host.Sandboxes.Refused() > 0 }, later, fn)
}

// A wait for room is not in the run's time: a run that may hold its place for 2 minutes waits 4 and ends well.
func TestWaitForRoomCostsTheRunNothing(t *testing.T) {
	inOfficeUntil(t, 5, 30*time.Minute, func(o *office) func() {
		o.add("a", 1)
		o.host.Sandboxes.Full(20 * time.Second)
		j := o.place(120)
		j.says(0, runs("one"))
		j.says(0)
		o.atWork(4*time.Minute, o.host.Sandboxes.Room)
		return func() {
			j.finished()
			if n := j.row().FaultSeconds; n < 240 {
				t.Errorf("the run noted %d s that it waited", n)
			}
			if o.begun["one"] != 1 || len(j.boxes()) != 1 {
				t.Errorf("the command began %d times in %d sandboxes", o.begun["one"], len(j.boxes()))
			}
		}
	})
}

// Without room for 5 minutes the run parks, as often as it is tried, and never fails. The call is made when there is room.
func TestNoRoomParksTheRun(t *testing.T) {
	inOfficeUntil(t, 5, time.Hour, func(o *office) func() {
		o.add("a", 1)
		o.host.Sandboxes.Full(time.Minute)
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"), runs("one"))
		j.says(0)
		rt := o.w.Runtime("test")
		var pauses []time.Duration // from each park to the time at which the run is looked at again
		parks := func() {
			if due := j.row().DueAt; due.IsZero() || !due.After(rt.Now()) {
				t.Errorf("the run parked at %v is due at %v", rt.Now(), due)
			} else {
				pauses = append(pauses, due.Sub(rt.Now()))
			}
			if row := j.row(); row.State != core.RunParked || row.ParkReason != core.ParkServiceDown {
				t.Errorf("the run is %s, parked for %s", row.State, row.ParkReason)
			}
			if n := len(j.boxes()); n != 0 || o.begun["one"] != 0 {
				t.Errorf("without room the run has %d sandboxes and ran %d commands", n, o.begun["one"])
			}
		}
		o.after(j.is(core.RunParked), time.Second, func() {
			parks()
			j.goOn()
			o.after(j.is(core.RunRunning), time.Second, func() {
				o.after(j.is(core.RunParked), time.Second, func() {
					parks()
					o.host.Sandboxes.Room()
					j.goOn()
				})
			})
		})
		return func() {
			messages := j.finished()
			j.told(messages, "did one", 1)
			if o.begun["one"] != 1 {
				t.Errorf("the command began %d times", o.begun["one"])
			}
			if len(pauses) != 2 || pauses[1] <= pauses[0] {
				t.Errorf("the run paused for %v", pauses)
			}
		}
	})
}

// A command that a person said yes to finds no room. When there is room it runs once and nobody is asked again; the next equal
// command needs a yes of its own.
func TestNoRoomKeepsTheYes(t *testing.T) {
	inOfficeUntil(t, 5, time.Hour, func(o *office) func() {
		o.add("a", 1)
		o.host.Sandboxes.Full(time.Minute)
		j := o.place(7200)
		j.says(0, runs("asked"), runs("asked"))
		var parks []core.ParkReason
		// next waits for a park, notes it, and gives the run its place again.
		next := func(then func()) {
			o.after(j.is(core.RunRunning), 0, func() {
				o.after(j.is(core.RunParked), time.Second, func() {
					parks = append(parks, j.row().ParkReason)
					then()
				})
			})
		}
		next(func() {
			j.goOn()
			next(func() {
				if o.begun["asked"] != 0 {
					t.Errorf("without room the command began %d times", o.begun["asked"])
				}
				o.host.Sandboxes.Room()
				j.goOn()
				next(func() {})
			})
		})
		return func() {
			want := []core.ParkReason{core.ParkApproval, core.ParkServiceDown, core.ParkApproval}
			if !slices.Equal(parks, want) || o.begun["asked"] != 1 {
				t.Errorf("the run parked for %v, and the command began %d times", parks, o.begun["asked"])
			}
		}
	})
}

// A run that has to leave its machine before an act outside, and finds no room for the next sandbox, parks: the act has
// no change row and does not happen until there is room.
func TestNoRoomBeforeAnActOutside(t *testing.T) {
	inOfficeUntil(t, 5, time.Hour, func(o *office) func() {
		o.host.Sandboxes.Spare()
		a := o.add("a", 1)
		a.broker.fails["save all"] = leaveSaves // the files are not stored, so another sandbox is asked for at once
		j := o.place(7200)
		j.says(0, writes("notes", "closes at six"))
		j.says(10*time.Second, sends())
		j.says(0)
		o.after(func() bool { return len(j.boxes()) == 1 && len(j.boxes()[0].Ran) == 1 }, time.Second, func() {
			o.host.Sandboxes.Full(time.Minute)
		})
		o.after(j.is(core.RunParked), time.Second, func() {
			if row := j.row(); row.ParkReason != core.ParkServiceDown {
				t.Errorf("the run is parked for %s", row.ParkReason)
			}
			if slices.Contains(a.broker.log, "row") || slices.Contains(a.broker.log, "act") {
				t.Errorf("without room the broker and the run did %q", a.broker.log)
			}
			o.host.Sandboxes.Room()
			j.goOn()
		})
		return func() {
			j.finished()
			acts := 0
			for _, did := range a.broker.log {
				if did == "act" {
					acts++
				}
			}
			if acts != 1 || o.host.Sandboxes.Refused() == 0 {
				t.Errorf("the broker and the run did %q", a.broker.log)
			}
		}
	})
}

func TestStopWhileThereIsNoRoom(t *testing.T) {
	inOfficeUntil(t, 5, 30*time.Minute, func(o *office) func() {
		o.add("a", 1)
		o.host.Sandboxes.Full(time.Minute)
		j := o.place(7200)
		j.says(0, runs("one"))
		j.says(0)
		var stopped, ended time.Duration
		rt := o.w.Runtime("test")
		o.atWork(time.Minute, func() {
			stopped = rt.Steady()
			j.stops()
			o.after(j.is(core.RunEnded), 0, func() { ended = rt.Steady() })
		})
		return func() {
			if row := j.row(); row.Outcome != core.OutcomeStopped {
				t.Errorf("the run is %s with the outcome %s", row.State, row.Outcome)
			}
			if took := ended - stopped; took > 30*time.Second {
				t.Errorf("the run ended %v after the stop", took)
			}
		}
	})
}

// A copy that takes the run over while it waits begins one sandbox, and the run is not charged for the wait before.
func TestTakeoverWhileThereIsNoRoom(t *testing.T) {
	inOfficeUntil(t, 5, 30*time.Minute, func(o *office) func() {
		o.add("a", 1)
		o.host.Sandboxes.Full(10 * time.Second)
		j := o.place(7200)
		j.says(0, runs("one"))
		j.says(0)
		o.atWork(time.Minute, func() {
			o.w.Kill("a")
			o.add("b", 2)
			o.w.Runtime("test").Sleep(2 * time.Minute)
			o.host.Sandboxes.Room()
		})
		return func() {
			j.finished()
			if len(j.boxes()) != 1 || o.begun["one"] != 1 {
				t.Errorf("the run has %d sandboxes and the command began %d times", len(j.boxes()), o.begun["one"])
			}
			if n := j.row().FaultSeconds; n < 60 {
				t.Errorf("the run noted %d s that it waited", n)
			}
		}
	})
}

// The broker hears how long the command may take, from what the run has left.
func TestRunSaysHowLongACommandMayTake(t *testing.T) {
	inOffice(t, 5, func(o *office) func() {
		o.add("a", 1)
		told := map[string]time.Duration{}
		o.host.Sandboxes.Use(nil, func(p port.ToolPlan) time.Duration {
			if p.Tool == "bash" {
				told[words(p.Canonical)[0]] = p.MaxTime
			}
			return 0
		})
		long, short := o.place(7200), o.place(100)
		long.says(0, runs("long"))
		long.says(0)
		short.says(0, runs("short"))
		short.says(0)
		return func() {
			long.finished()
			short.finished()
			if got := told["long"]; got > 7140*time.Second || got < 7100*time.Second {
				t.Errorf("of 7200 s the command may take %v", got)
			}
			if got := told["short"]; got > 90*time.Second || got < 60*time.Second {
				t.Errorf("of 100 s the command may take %v", got)
			}
		}
	})
}
