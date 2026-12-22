package kernel

import (
	"errors"
	"fmt"
	"iter"
	"math"
	"math/rand/v2"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/veyraco/fingers/core"
)

// DefaultStepLimit is the number of steps a World runs without virtual time moving before
// it reports a livelock.
const DefaultStepLimit = 1_000_000

// DefaultTrace is the number of trace lines a World keeps.
const DefaultTrace = 64

// maxUnwinds is the number of times the end of a run may ask one task to unwind before
// the kernel ends its goroutine instead. A task needs more than one only when its code
// recovers every panic and goes on.
const maxUnwinds = 8

// Streams of the seed. Each use of random numbers has a stream of its own, so that a
// scenario that draws one more number does not change the order of the tasks.
const (
	streamSchedule = 1
	streamPlan     = 2
	streamEntropy  = 3
)

// World is one seeded schedule: every task, clock, queue and fault of one simulated run
// (FG29, FG30). A World is built, run once with Run and then thrown away. It is not safe
// for use by several goroutines; the tasks it runs never run at the same time.
type World struct {
	seed  uint64
	sched *rand.Rand // picks the next task
	plan  *rand.Rand // the numbers of the scenario

	now    time.Duration // true time since the start of the run
	groups []*group
	byName map[string]*group
	tasks  []*task
	ready  []*task   // tasks that may run now, of groups that are neither killed nor frozen
	timers timerHeap // events on true time
	seq    uint64

	current *task // the task that runs now, or nil
	checks  []check
	steps   uint64
	still   uint64 // steps since true time last moved
	limit   uint64
	fail    *Failure
	ran     bool
	closed  bool

	hash   uint64
	keep   int
	events []event
	count  uint64 // events recorded so far
}

// check is one invariant of a World.
type check struct {
	name string
	fn   func() error
}

// group is one simulated process: its tasks, its steady clock and its faults.
type group struct {
	w    *World
	id   int
	name string
	rt   *simRuntime

	killed      bool
	frozenUntil time.Duration // true time; zero when the group is not frozen
	held        []*task       // ready tasks of a frozen group

	baseTrue   time.Duration // true time at which the skew was last set
	baseSteady time.Duration // the steady clock at that moment
	ppm        int64
	timers     timerHeap // events on the group's steady clock

	entropy *rand.ChaCha8
	points  map[string]*pointPlan
}

// taskState says where a task is in its life.
type taskState uint8

const (
	taskNew     taskState = iota // may run, has not run yet
	taskReady                    // may run
	taskRunning                  // runs now
	taskWaiting                  // waits for a timer or a queue
	taskDead                     // its group was killed while it was in the middle of its function
	taskDone                     // its function returned, or it will never start
)

// task is one function started with Go or After.
type task struct {
	id    int
	name  string
	g     *group
	fn    func()
	state taskState

	next  func() (struct{}, bool) // runs the task until it gives the processor back
	stop  func()                  // unwinds the task
	yield func(struct{}) bool     // gives the processor back, from inside the task

	timer *timer // the timer that will wake the task, or nil
	q     *queue // the queue the task waits on, or nil
	got   any    // the value a Put handed over
	gotOK bool

	op      evKind // how the task last gave the processor back
	arg     string // the name of the point, when op is evPoint
	unwinds int
}

// unwind is the panic value that ends a task when its World is closed.
type unwind struct{}

// New returns an empty World whose every choice follows from seed.
func New(seed uint64) *World {
	return &World{
		seed:   seed,
		sched:  rand.New(rand.NewPCG(seed, streamSchedule)),
		plan:   rand.New(rand.NewPCG(seed, streamPlan)),
		byName: make(map[string]*group),
		limit:  DefaultStepLimit,
		hash:   offset64,
		keep:   DefaultTrace,
	}
}

// Seed returns the seed of the World.
func (w *World) Seed() uint64 { return w.seed }

// Now returns the true time since the start of the run. Only the scenario and its checks
// read it; code under simulation sees the clock of its own group.
func (w *World) Now() time.Duration { return w.now }

// Steps returns the number of steps run so far.
func (w *World) Steps() uint64 { return w.steps }

// Rand returns the random numbers of the scenario: fault plans and simulated delays draw
// from it and from nothing else. Call it only from Build and from tasks.
func (w *World) Rand() *rand.Rand { return w.plan }

// StepLimit sets the number of steps the World runs without virtual time moving before it
// reports a livelock. The default is DefaultStepLimit.
func (w *World) StepLimit(steps uint64) { w.limit = steps }

// KeepTrace sets the number of trace lines the World keeps: the last n, none when n is
// zero, all of them when n is negative. Call it before the first task runs.
func (w *World) KeepTrace(n int) {
	w.keep = n
	w.events = nil
	w.count = 0
}

// Runtime returns the runtime of a group. A group stands for one process, for example one
// engine copy: its tasks are killed and frozen together and share one steady clock. The
// same name always gives the same value.
func (w *World) Runtime(group string) core.Runtime { return w.group(group).rt }

// Killed reports whether the group was killed.
func (w *World) Killed(group string) bool { return w.group(group).killed }

// Check adds an invariant. It runs after every step and after every move of the clock,
// also after the last move, to the end of the run; the first error ends the run. An
// invariant reads state and changes nothing.
func (w *World) Check(name string, invariant func() error) {
	w.checks = append(w.checks, check{name: name, fn: invariant})
}

// Kill kills a group: none of its tasks runs another step, its timers never fire and
// nothing is delivered to it. The deferred functions of its tasks do not run before the
// run has ended. A task that kills its own group does not return from Kill.
func (w *World) Kill(group string) { w.kill(w.group(group), "") }

// Freeze stops the tasks of a group for d of true time. Its steady clock keeps counting,
// so a task that wakes sees that the time has passed. A second Freeze extends the first.
// A task that freezes its own group returns from Freeze when the group runs again.
func (w *World) Freeze(group string, d time.Duration) { w.freeze(w.group(group), d, "") }

// Skew makes the steady clock of a group run fast (ppm above zero) or slow (below zero)
// from now on, in parts per million between MinSkew and MaxSkew. Waits that are already
// under way end by the new rate.
func (w *World) Skew(group string, ppm int) {
	if ppm < MinSkew || ppm > MaxSkew {
		panic(fmt.Sprintf("kernel: skew of %d ppm is outside %d to %d", ppm, MinSkew, MaxSkew))
	}
	g := w.group(group)
	g.baseSteady = g.steady()
	g.baseTrue = w.now
	g.ppm = int64(ppm)
	w.record(evSkew, g, nil, "", int64(ppm))
}

// Run runs the World until the true time until, or until no task can ever run again, and
// returns the first broken invariant as a *Failure with the seed and the tail of the
// trace. A task that panics, a livelock and a Fail fault on a Point that cannot fail are
// failures too. When the run held, true time stands at until, and the invariants ran at that
// moment too. An until beyond 2^56 ns (more than two years) is cut to that.
// Run may be called once.
func (w *World) Run(until time.Duration) error {
	if w.ran {
		return errors.New("kernel: Run was called twice on one World")
	}
	w.ran = true
	until = min(until, horizon) // the clocks are read at until, so it must be safe to scale
	defer w.dispose()
	w.runChecks()
	for w.fail == nil {
		if len(w.ready) == 0 {
			more := w.advance(until)
			w.runChecks() // also after the last move, to until
			if !more {
				break
			}
			continue
		}
		w.step()
	}
	if w.fail != nil {
		return w.fail
	}
	return nil
}

// group returns the group of a name and makes it on first use.
func (w *World) group(name string) *group {
	if g := w.byName[name]; g != nil {
		return g
	}
	g := &group{w: w, id: len(w.groups), name: name}
	g.rt = &simRuntime{g: g}
	w.groups = append(w.groups, g)
	w.byName[name] = g
	return g
}

// spawn adds a task that may run at once.
func (w *World) spawn(g *group, name string, fn func()) *task {
	t := &task{id: len(w.tasks), name: name, g: g, fn: fn, op: evStart}
	w.tasks = append(w.tasks, t)
	w.makeReady(t)
	return t
}

// makeReady lets a task run at the next step, or when its group runs again.
func (w *World) makeReady(t *task) {
	g := t.g
	if g.killed {
		return
	}
	if t.state != taskNew {
		t.state = taskReady
	}
	if g.frozenUntil > w.now {
		g.held = append(g.held, t)
		return
	}
	w.ready = append(w.ready, t)
}

// step runs one task, chosen from the seed, until it gives the processor back.
func (w *World) step() {
	i := 0
	if len(w.ready) > 1 {
		i = w.sched.IntN(len(w.ready))
	}
	last := len(w.ready) - 1
	t := w.ready[i]
	w.ready[i] = w.ready[last]
	w.ready[last] = nil
	w.ready = w.ready[:last]

	w.steps++
	w.still++
	w.record(t.op, t.g, t, t.arg, 0)
	if t.next == nil {
		t.next, t.stop = iter.Pull[struct{}](t.body)
	}
	t.state = taskRunning
	w.current = t
	_, alive := t.next()
	w.current = nil
	if !alive {
		t.state = taskDone
		t.next, t.stop = nil, nil
	}

	w.runChecks()
	if w.fail == nil && w.still > w.limit {
		w.failWith("livelock", "", fmt.Errorf("%d steps without the clock moving", w.still))
	}
}

// body is the coroutine of a task.
func (t *task) body(yield func(struct{}) bool) {
	t.yield = yield
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if _, ok := r.(unwind); ok {
			return
		}
		w := t.g.w
		if w.closed {
			return
		}
		w.failWith("panic", t.g.name+"/"+t.name, fmt.Errorf("%v", r))
		if w.fail.Kind == "panic" && w.fail.Stack == "" {
			w.fail.Stack = string(debug.Stack())
		}
	}()
	t.fn()
}

// park gives the processor back to the scheduler. It returns when the task is chosen
// again; when the World is closed instead, it unwinds the task.
func (t *task) park() {
	if !t.yield(struct{}{}) {
		t.g.w.unwind(t)
	}
}

// unwind ends a task of a closed World: it panics with a value that the task's coroutine
// recovers. A task whose code swallows that panic again and again is ended for good.
func (w *World) unwind(t *task) {
	t.unwinds++
	if t.unwinds > maxUnwinds {
		runtime.Goexit()
	}
	panic(unwind{})
}

// blocking returns the running task for an operation that may wait.
func (w *World) blocking(what string) *task {
	t := w.current
	if t == nil {
		panic("kernel: " + what + " was called outside a task")
	}
	if w.closed {
		w.unwind(t)
	}
	return t
}

// wakeAfter makes a waiting task ready again once d has passed on the clock of g.
func (w *World) wakeAfter(g *group, t *task, d time.Duration) {
	w.seq++
	tm := &timer{due: g.steady() + min(d, horizon), seq: w.seq, g: g, wake: t}
	g.timers.push(tm)
	t.timer = tm
	t.state = taskWaiting
}

// wake makes a waiting task ready before its timer fired.
func (w *World) wake(t *task) {
	if t.timer != nil {
		t.timer.dead = true
		t.timer = nil
	}
	w.makeReady(t)
}

// fire carries out a timer that is due.
func (w *World) fire(tm *timer) {
	if t := tm.wake; t != nil {
		t.timer = nil
		if t.q != nil {
			t.q.drop(t)
			t.q = nil
		}
		w.makeReady(t)
		return
	}
	tm.child = w.spawn(tm.g, tm.name, tm.fn)
}

// advance moves true time to the next event that is not after until and carries out
// every event that is due then. It reports false when there is no such event; true time
// then stands at until.
func (w *World) advance(until time.Duration) bool {
	const none = time.Duration(math.MaxInt64)
	next := none
	if tm := w.timers.head(); tm != nil {
		next = tm.due
	}
	for _, g := range w.groups {
		if g.killed {
			continue
		}
		if g.frozenUntil != 0 && g.frozenUntil < next {
			next = g.frozenUntil
		}
		if tm := g.timers.head(); tm != nil {
			if at := g.trueTime(tm.due); at < next {
				next = at
			}
		}
	}
	if next == none || next > until {
		if until > w.now {
			w.now = until
		}
		return false
	}
	if next > w.now {
		w.now = next
		w.still = 0
	}

	for _, g := range w.groups {
		if g.frozenUntil != 0 && g.frozenUntil <= w.now {
			g.frozenUntil = 0
			w.ready = append(w.ready, g.held...)
			clear(g.held)
			g.held = g.held[:0]
		}
	}
	for {
		tm := w.timers.head()
		if tm == nil || tm.due > w.now {
			break
		}
		w.timers.pop()
		w.fire(tm)
	}
	for _, g := range w.groups {
		if g.killed {
			continue
		}
		steady := g.steady()
		for {
			tm := g.timers.head()
			if tm == nil || tm.due > steady {
				break
			}
			g.timers.pop()
			w.fire(tm)
		}
	}
	return true
}

// runChecks runs the invariants until the first one fails.
func (w *World) runChecks() {
	if w.fail != nil {
		return
	}
	for i := range w.checks {
		if err := w.checks[i].fn(); err != nil {
			w.failWith("invariant", w.checks[i].name, err)
			return
		}
	}
}

// failWith records the first failure of the run.
func (w *World) failWith(kind, name string, err error) {
	if w.fail != nil {
		return
	}
	w.fail = &Failure{
		Seed:        w.seed,
		Kind:        kind,
		Name:        name,
		Err:         err,
		Step:        w.steps,
		At:          w.now,
		Trace:       w.Trace(),
		Fingerprint: w.hash,
	}
}

// kill carries out Kill and the fault KillHere.
func (w *World) kill(g *group, point string) {
	if g.killed {
		return
	}
	g.killed = true
	w.record(evKill, g, nil, point, 0)
	w.ready = without(w.ready, g, nil)
	g.held, g.timers, g.frozenUntil = nil, nil, 0
	for _, t := range w.tasks {
		if t.g != g || t.state == taskDone {
			continue
		}
		if t.q != nil {
			t.q.drop(t)
			t.q = nil
		}
		if t.timer != nil {
			t.timer.dead = true
			t.timer = nil
		}
		if t.next == nil {
			t.state = taskDone
		} else {
			t.state = taskDead
		}
	}
	if cur := w.current; cur != nil && cur.g == g {
		cur.park() // returns only by unwinding, when the World is closed
	}
}

// freeze carries out Freeze and the fault FreezeHere. It reports whether the running task
// belongs to the group and so gave the processor back.
func (w *World) freeze(g *group, d time.Duration, point string) bool {
	if g.killed || d <= 0 {
		return false
	}
	d = min(d, horizon)
	if until := w.now + d; until > g.frozenUntil {
		g.frozenUntil = until
	}
	w.record(evFreeze, g, nil, point, int64(d))
	w.ready = without(w.ready, g, &g.held)
	if cur := w.current; cur != nil && cur.g == g {
		w.makeReady(cur)
		cur.park()
		return true
	}
	return false
}

// without removes the tasks of a group from a list, in place and in order, and appends
// them to moved when it is given.
func without(list []*task, g *group, moved *[]*task) []*task {
	kept := list[:0]
	for _, t := range list {
		if t.g != g {
			kept = append(kept, t)
		} else if moved != nil {
			*moved = append(*moved, t)
		}
	}
	clear(list[len(kept):])
	return kept
}

// dispose ends every task that is still in the middle of its function, so that a World
// leaves no goroutine behind. It runs on a goroutine of its own: a task that will not
// unwind is ended with runtime.Goexit, which also ends the goroutine that asked.
func (w *World) dispose() {
	w.closed = true
	i := 0
	for i < len(w.tasks) {
		if w.tasks[i].stop == nil {
			i++
			continue
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for ; i < len(w.tasks); i++ {
				t := w.tasks[i]
				if t.stop == nil {
					continue
				}
				stop := t.stop
				t.next, t.stop = nil, nil
				w.current = t
				stop()
			}
		}()
		<-done
	}
	w.current = nil
}
