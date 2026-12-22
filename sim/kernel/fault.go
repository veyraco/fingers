package kernel

import (
	"errors"
	"fmt"
	"time"

	"github.com/veyraco/fingers/core"
)

// ErrInjected is what PointErr returns when a Fail fault happens at its point.
var ErrInjected = errors.New("kernel: injected failure")

// faultKind names what a Fault does.
type faultKind uint8

const (
	faultDelay faultKind = iota + 1
	faultFail
	faultKill
	faultFreeze
)

// Fault is what happens to a task at a named Point (FG30): Delay, Fail, KillHere or
// FreezeHere, every time the point is reached or only the n-th time (OnlyNth).
type Fault struct {
	kind faultKind
	d    time.Duration
	nth  int
}

// Delay holds the task at the point for d of true time. The rest of its group goes on.
func Delay(d time.Duration) Fault { return Fault{kind: faultDelay, d: d} }

// Fail makes the point fail: PointErr returns ErrInjected there. A place reached through
// Runtime.Point cannot fail, so a Fail fault on it ends the run as a failure of the
// scenario.
func Fail() Fault { return Fault{kind: faultFail} }

// KillHere kills the group of the task at the point, as World.Kill does.
func KillHere() Fault { return Fault{kind: faultKill} }

// FreezeHere freezes the group of the task at the point for d, as World.Freeze does.
func FreezeHere(d time.Duration) Fault { return Fault{kind: faultFreeze, d: d} }

// OnlyNth returns the fault limited to the n-th time the point is reached by its group,
// counted from 1.
func (f Fault) OnlyNth(n int) Fault {
	if n < 1 {
		panic(fmt.Sprintf("kernel: OnlyNth(%d): visits are counted from 1", n))
	}
	f.nth = n
	return f
}

// pointPlan is the faults of one point of one group, and how often it was reached.
type pointPlan struct {
	visits int
	faults []Fault
}

// OnPoint sets a fault for the tasks of a group at a named point. Several faults may be
// set for one point; at each visit the first one that applies happens, in the order they
// were set.
func (w *World) OnPoint(group, point string, f Fault) {
	if f.kind == 0 {
		panic("kernel: OnPoint needs a fault made by Delay, Fail, KillHere or FreezeHere")
	}
	g := w.group(group)
	if g.points == nil {
		g.points = make(map[string]*pointPlan)
	}
	p := g.points[point]
	if p == nil {
		p = &pointPlan{}
		g.points[point] = p
	}
	p.faults = append(p.faults, f)
}

// PointErr is Runtime.Point for a place that can fail, such as a write to a store: it
// returns ErrInjected when a Fail fault happens there and nil otherwise. On a runtime
// that is not simulated it calls Point and returns nil.
//
// Code under simulation that should not import this package asks for the method itself:
//
//	if f, ok := rt.(interface{ PointErr(name string) error }); ok { err = f.PointErr(name) }
func PointErr(rt core.Runtime, name string) error {
	if f, ok := rt.(interface{ PointErr(name string) error }); ok {
		return f.PointErr(name)
	}
	rt.Point(name)
	return nil
}

// fault counts a visit of a point and returns the fault that happens at it.
func (g *group) fault(name string) (Fault, bool) {
	p := g.points[name]
	if p == nil {
		return Fault{}, false
	}
	p.visits++
	for _, f := range p.faults {
		if f.nth == 0 || f.nth == p.visits {
			return f, true
		}
	}
	return Fault{}, false
}

// point carries out Point and PointErr for the running task.
func (w *World) point(g *group, name string, canFail bool) error {
	t := w.current
	if t == nil {
		return nil
	}
	if w.closed {
		w.unwind(t)
	}
	t.op, t.arg = evPoint, name
	var injected error
	if g.points != nil {
		if f, ok := g.fault(name); ok {
			switch f.kind {
			case faultDelay:
				if f.d > 0 {
					w.record(evDelay, g, t, name, int64(f.d))
					w.seq++
					tm := &timer{due: w.now + min(f.d, horizon), seq: w.seq, wake: t}
					w.timers.push(tm)
					t.timer = tm
					t.state = taskWaiting
					t.park()
					return nil
				}
			case faultFail:
				w.record(evFail, g, t, name, 0)
				if canFail {
					injected = ErrInjected
				} else {
					w.failWith("fault", g.name+"/"+t.name,
						fmt.Errorf("a Fail fault is set on point %q, which is reached through Point and cannot fail; reach it through PointErr", name))
				}
			case faultKill:
				w.kill(g, name)
			case faultFreeze:
				if w.freeze(g, f.d, name) {
					return nil
				}
			}
		}
	}
	w.makeReady(t)
	t.park()
	return injected
}
