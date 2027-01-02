package toolcall

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/runstate"
)

// Limits are the numbers of the package (FG22, FG47, DV-21). A field that is zero has its default.
type Limits struct {
	ParallelReads  int // how many reading calls run at the same time; 10 (RC19)
	RepeatWarning  int // the equal call in a row whose result carries a warning; 3
	RepeatStop     int // the equal call in a row after which the run stops; 5
	ArgumentBytes  int // the largest size of the arguments of one call; 524,288 (GR612)
	ArgumentValues int // the largest number of JSON values in them; 65,536 (GR612)
}

func (l Limits) withDefaults() Limits {
	for _, f := range [...]struct {
		field *int
		value int
	}{
		{&l.ParallelReads, 10}, {&l.RepeatWarning, 3}, {&l.RepeatStop, 5}, {&l.ArgumentBytes, 512 << 10}, {&l.ArgumentValues, 64 << 10},
	} {
		if *f.field <= 0 {
			*f.field = f.value
		}
	}
	return l
}

// Deps is what Run needs (FG22, GR615). One value belongs to one run and lives as long as the engine copy holds the run,
// because it counts equal calls over the answers and remembers approvals; after a takeover both start anew. It serves
// one call of Run or Approve at a time.
type Deps struct {
	RT     core.Runtime
	Tools  port.ToolGateway
	State  runstate.Store
	Limits Limits
	// WriteAnswer is journal write 1: the answer with the key and the plan of each of its calls. keyed holds the calls
	// that were planned; one that failed in planning has neither. It runs at the same time as the write of the change
	// rows, and no call starts before both have ended.
	WriteAnswer func(ctx context.Context, keyed []Planned) error
	// Flags returns what the run has read so far. The write of the change rows joins it into the order, so that whoever
	// places a sub-job finds it there (FG51). What the calls of an answer read after that write is written once more before
	// the next call that changes something starts. A nil Flags adds nothing.
	Flags func() runstate.Flags
	// SandboxExec runs a planned call in the sandbox (port.ToolPlan.Sandbox).
	SandboxExec func(ctx context.Context, p port.ToolPlan, key core.ToolKey) (port.ToolResult, error)
	// Script runs a planned call of the kind port.ToolPlan.Script and returns its result. Every question of the script is a
	// tool call of the run that goes through a Run of Nested. It is asked by the task that called Run. A nil Script fails
	// the call.
	Script func(ctx context.Context, p Planned) (port.ToolResult, error)
	// Stopped reports whether the run was asked to stop. A nil Stopped never does. Run asks it before each Check, directly
	// after it, and once more before the first call of the group starts. A stop that arrives while Check refuses a call
	// wins: the refusal and its endRun are dropped, and the call has no result (GR664).
	Stopped func() bool
	// Check is asked for one planned call when the turn of its group has come, before any call of
	// that group starts. It returns the text of the call's error result when the call must not
	// start, and "" when it may. endRun counts only with a refusal that is not empty: that result
	// then asks the run to end (port.ToolResult.EndRun). It must not change p. A nil Check allows
	// every call.
	//
	// ErrDeclined says that a person declined the call, or that nobody approved it in time. Run does not return it: the call
	// gets an error result and does not start, and its row is settled as refused. After payments of an earlier attempt the
	// result has a fixed text that names them, otherwise the refusal, and the text loop/blocked.txt when that is empty.
	//
	// Run returns every other error of Check, for example a lost lease. Only when the context has ended and the run was asked to
	// stop does the verdict say Stopped instead (GR664).
	Check func(ctx context.Context, p Planned) (refusal string, endRun bool, err error)
	// Start is asked for each call as the last thing before it is handed to its tool, and before its yes is used up (AD21,
	// RC93): between Check and here can lie a wait for the owner of an earlier change, a write of the row, the checks of the
	// other calls of the group, and a place among the parallel reads. A call that gets the result of an earlier change does
	// not start, so it is not asked for. Start is asked by the task that called Run, and it may wait, as the engine does for
	// the host's answer about the rights of the run: calls that run already go on meanwhile, and a stop or a loss ends the
	// wait.
	//
	// After an error no further call starts. Calls that run go to their end and keep their results, and then Run returns the
	// error. The call that was asked for has no result, its yes is not used, and its change row stays planned: it was never
	// sent. A nil Start lets every call start.
	Start func(ctx context.Context, p Planned) error

	// Outside, when it is set, is asked before the change rows of calls that act outside of the platform are written. A
	// nil answer of need means that nothing has to happen first: the rows are written beside the answer, as always.
	// Otherwise the answer is written first, then need runs, and only then the rows. A refusal that is not empty ends the
	// calls that act outside with that text: they get no row and nothing runs.
	Outside func() (need func(ctx context.Context) (refusal string, err error))

	// Entered returns the digest under which the journal holds the call with a number of this turn, and zero for one that
	// had no plan when its entry was written. Who takes the run over reads from that digest which yes the call used (GR667).
	// So a call that needs a yes and is planned now with another digest, as after a change of the program, does not run: it
	// gets an error result, and the model makes it anew. It is asked after WriteAnswer. A nil Entered checks nothing.
	Entered func(number uint16) core.Digest

	repeats  repeats
	approved map[core.Digest][]time.Time // the ends of the yeses that no call has used, the first to end in front (ApproveUntil)
	earlier  earlierChanges
}

// Nested returns the Deps for the calls that a script asks while a call of an answer runs. It has the run, the tools and the
// state of d and shares what d knows about the changes of earlier attempts, so that no change is made or reported twice.
// It shares the yeses of d (Approve), so that a yes to a question of a script counts for it, and has no script of its own: a
// script cannot start a script. Equal calls
// are counted apart and never stop the run; the limit on the questions of a script bounds them. The caller sets Check,
// Start and WriteAnswer.
func (d *Deps) Nested() *Deps {
	d.earlier.init()
	d.Approve() // makes the map of the yeses that both share
	limits := d.Limits
	limits.RepeatWarning, limits.RepeatStop = math.MaxInt32, math.MaxInt32
	return &Deps{
		RT: d.RT, Tools: d.Tools, State: d.State, Limits: limits, Flags: d.Flags, Stopped: d.Stopped, earlier: d.earlier,
		approved: d.approved, Outside: d.Outside, Entered: d.Entered,
	}
}

// Approve records a yes to planned calls of the run, by their digests (U18): of a person, or of the host for a call that
// it holds (S-101). One digest is one yes, and one yes covers one call: it is used up when a call with that digest
// starts, and the next equal call asks again. The plan of an approved call can still say that it waits, so the caller has
// to say that the yes was given before it runs the calls again.
//
// A call that gets a result without having started uses its yes up too: the journal counts a yes for every result, and the
// run must not know of more yeses than the copy that takes it over (GR667).
func (d *Deps) Approve(digests ...core.Digest) {
	yeses := make([]port.Yes, len(digests))
	for i, digest := range digests {
		yeses[i].Digest = digest
	}
	d.ApproveUntil(yeses...)
}

// ApproveUntil is Approve for yeses that have an end. A yes whose end has come lets no call start, also when the end comes
// while the call waits for Deps.Start: the call then asks again.
func (d *Deps) ApproveUntil(yeses ...port.Yes) {
	if d.approved == nil {
		d.approved = map[core.Digest][]time.Time{}
	}
	for _, yes := range yeses {
		ends := append(d.approved[yes.Digest], yes.Until)
		slices.SortStableFunc(ends, EndsFirst)
		d.approved[yes.Digest] = ends
	}
}

// EndsFirst orders the ends of yeses (port.Yes.Until): the one that ends first stands in front, and one without an end at
// the back.
func EndsFirst(a, b time.Time) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		return 1
	case b.IsZero():
		return -1
	}
	return a.Compare(b)
}

// UseUp uses up one yes for each of these digests, as far as there are any. It is for calls of which the journal does not
// say whether they started, and that nobody runs again: then their yes counts as used (GR667).
func (d *Deps) UseUp(digests ...core.Digest) {
	for _, digest := range digests {
		d.useYes(digest)
	}
}

// yeses returns how many yeses there are for calls with a digest. One whose end has come is none and is forgotten.
func (d *Deps) yeses(digest core.Digest) int {
	ends := d.approved[digest]
	over := 0
	for over < len(ends) && !ends[over].IsZero() && !d.RT.Now().Before(ends[over]) {
		over++
	}
	if over > 0 {
		d.approved[digest] = ends[over:]
	}
	return len(ends) - over
}

// useYes uses up the yes for a digest that ends first, and reports whether there was one.
func (d *Deps) useYes(digest core.Digest) bool {
	if len(d.approved[digest]) == 0 {
		return false
	}
	d.approved[digest] = d.approved[digest][1:]
	return true
}

// Planned is one call with its plan and its key (FG32). Call is what the model wrote; Plan has the arguments that count.
// For a call that failed in planning both Plan and Key are zero.
type Planned struct {
	Call port.ToolCall
	Plan port.ToolPlan
	Key  core.ToolKey
}

// Result is the result of one call (FG22). Reused means that it is the result of a change an earlier attempt made and
// that nothing ran (FG58).
type Result struct {
	Planned
	Result port.ToolResult
	Reused bool
}

// Verdict says how the run goes on after the calls of an answer (FG22).
type Verdict uint8

// The verdicts of Run.
const (
	// Continue means every call has its result.
	Continue Verdict = 1
	// NeedApproval means the call At waits for a yes (U18, FG58); Outcome.Need says whose. It and the calls after it did
	// not start.
	NeedApproval Verdict = 2
	// RepeatStop means the call At was the last of too many equal calls with equal results (FG47).
	RepeatStop Verdict = 3
	// Fenced means the shard is held by another epoch (FG29). The caller stops every actor of the shard.
	Fenced Verdict = 4
	// UnknownChange means nobody can say whether the call At made its change (FG33). It has no result; a person decides.
	UnknownChange Verdict = 5
	// Stopped means the run was asked to stop. The call At is the first that the stop left without a result.
	Stopped Verdict = 6
)

// String returns the name used in logs.
func (v Verdict) String() string {
	switch v {
	case Continue:
		return "continue"
	case NeedApproval:
		return "need_approval"
	case RepeatStop:
		return "repeat_stop"
	case Fenced:
		return "fenced"
	case UnknownChange:
		return "unknown_change"
	case Stopped:
		return "stopped"
	}
	return fmt.Sprintf("verdict(%d)", uint8(v))
}

// Outcome is what became of the calls of one answer (FG22, FG51).
type Outcome struct {
	// Results holds, in call order, the calls that have a result, and only those. A call that has none did not start, or
	// its end is not known; the caller has to give the model a result for it, or run it later. With a verdict other than
	// Continue there can be results after the call At: of calls that failed in planning, and of reading calls that were
	// refused.
	//
	// The run ends after the answer when every result asks for it (port.ToolResult.EndRun).
	Results []Result
	Private bool     // a call read private data (W10)
	Hosts   []string // the outside hosts the calls reached, sorted
	Outside bool     // a result holds content from outside (FG51)
	Verdict Verdict
	At      int // the index in calls that the verdict is about; 0 with Continue
	// Need says with NeedApproval whose yes the call At waits for. It is the rule of its plan, with a person added when
	// another attempt changed the same outside target (U18).
	Need port.ApprovalNeed
	// Earlier has, with NeedApproval, the changes of earlier attempts because of which the call At waits for a person. It is
	// empty when the call waits for another reason.
	Earlier runstate.EarlierChanges
	// Payment says that these are payments, or may be, which this attempt has not repeated; they can belong to other orders of the
	// job tree. Otherwise they are other changes of the order to the target of the call.
	Payment bool
}

// Run runs the tool calls of one answer and returns their results (FG22, GR615). calls are in the order of the answer,
// with ascending numbers; earlier are the change rows of the order. Those of other attempts say what was changed already
// (FG58), those of this run under which key a command of the sandbox was planned first (FG59).
//
// The change row of a call that did not start stays as planned, and the caller settles it by its key, as after a
// takeover (FG59). The same holds when Run returns an error; the Outcome then has the results so far. To go on after an
// approval, call Run again with the calls that have no result.
func (d *Deps) Run(
	ctx context.Context, rc port.RunContext, f core.Fence, turn core.Turn, calls []port.ToolCall, earlier []runstate.ChangeRow,
) (Outcome, error) {
	b := &batch{d: d, rc: rc, fence: f, limits: d.Limits.withDefaults(), verdict: Continue}
	number := uint16(0)
	for _, call := range calls {
		if call.Number <= number {
			return Outcome{}, errors.New("toolcall: the numbers of the calls do not ascend from 1")
		}
		number = call.Number
	}
	err := b.plan(ctx, turn, calls, earlier)
	if err == nil {
		b.match(earlier)
		err = b.write(ctx)
	}
	if err == nil && b.verdict == Continue {
		b.outdated()
		err = b.schedule(ctx)
	}
	return b.outcome(), err
}

// batch is one call of Run.
type batch struct {
	d      *Deps
	rc     port.RunContext
	fence  core.Fence
	limits Limits
	items  []*item
	rows   []*runstate.ChangeRow // the changes of earlier attempts that were made or may have been made
	// tree has the payments of all orders of the job tree, once treeRead is true.
	tree     []runstate.TreePayment
	treeRead bool
	counted  int            // the items before this one are in the row of equal calls
	written  runstate.Flags // what the run had read when change rows were written here, which the order has
	verdict  Verdict
	at       int
}

// item is one call on its way.
type item struct {
	Planned
	at     int  // its index in the answer
	ok     bool // it was planned
	result *port.ToolResult
	reused bool
	// row is the state of its change row; zero while it has none.
	row core.ChangeState
	// earlier is the change of an earlier attempt that stands for this call; similar means its arguments were others.
	earlier *runstate.ChangeRow
	similar bool
	// approved means that a yes is reserved for the call. It is used up when the call starts.
	approved bool
	// waits is whose yes the call was found to wait for.
	waits port.ApprovalNeed
	// behind are the changes of earlier attempts because of which the call waits for a person, newest first.
	behind []*runstate.ChangeRow
	// payment says that they are payments.
	payment bool
}

func (it *item) changes() bool { return it.Plan.Effect.Changes() }

// alone reports whether the call is a group of its own.
func (it *item) alone() bool { return it.changes() || it.Plan.Script }

// end sets the verdict that ends the schedule.
func (b *batch) end(v Verdict, at int) { b.verdict, b.at = v, at }

func (b *batch) stopped() bool { return b.d.Stopped != nil && b.d.Stopped() }

func (b *batch) outcome() Outcome {
	b.count(len(b.items))
	out := Outcome{Verdict: b.verdict, At: b.at}
	if b.verdict == NeedApproval {
		it := b.items[b.at]
		out.Need, out.Payment, out.Earlier.Count = it.waits, it.payment, len(it.behind)
		for _, row := range it.behind[:min(len(it.behind), runstate.MaxEarlier)] {
			out.Earlier.Keys = append(out.Earlier.Keys, row.Key)
		}
	}
	hosts := map[string]bool{}
	for _, it := range b.items {
		if it.result == nil {
			continue
		}
		out.Results = append(out.Results, Result{Planned: it.Planned, Result: *it.result, Reused: it.reused})
		out.Private = out.Private || it.result.Private
		out.Outside = out.Outside || it.result.Label != port.LabelInside
		for _, host := range it.result.Hosts {
			hosts[host] = true
		}
	}
	out.Hosts = sortedKeys(hosts)
	return out
}
