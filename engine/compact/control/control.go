// Package control keeps the conversation of a run inside the window of its model and its tokens few (FG21, FG26). It is
// the engine's ContextControl: package policy decides, a compact.Saver saves, and here a model is asked, the journal is
// written and the request is built again.
//
// These rules hold:
//
//   - The prefix and the memory core never change, and the last turns stay word for word (FG18, FG26).
//   - The journal comes first. The request after a compaction is made from the journal as any copy would make it, so a run
//     that another copy takes over sends the same bytes. Notes in the place of old results are the one exception: they are
//     not in the journal, and another copy starts with the whole results.
//   - A summary that was not finished replaces nothing (DV-53), and after a stop no summary is asked for (DV-02). The same
//     holds after an emergency stop and when a right was taken away (AD21).
//   - Only the run's own task waits for a summary, and it holds no lock meanwhile.
//   - A summary never stands for the order: the order stays in front of it word for word. The model that summarizes reads
//     it as before, because it says what the work is for.
//   - Nothing one organization taught is used for another one (GR608).
package control

import (
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/policy"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall"
)

// movesAsBusy is the move of one question that counts as a busy provider, as for a step of the engine.
const movesAsBusy = 3

const (
	// retryFor is how long a compaction that the run cannot go on without is tried again with one model (RC74).
	retryFor = 5 * time.Minute
	// planWait is how long a compaction waits for the plan of the job (Deps.Plan).
	planWait = 10 * time.Second
	// keepCounter is how long the learned bytes per token of an organization stay after its last run here (GR608).
	keepCounter = 10 * time.Minute
	// noteUse is how old the note about the last use of a counter may become.
	noteUse = time.Minute
)

// Deps is what a Control works with (FG26). RT, Model, Defs and Families are needed.
type Deps struct {
	RT    core.Runtime
	Model port.ModelStepper
	// Idle is how long a call for a summary may say nothing, as engine.Config.ModelIdle is for a step; zero: 120 s.
	Idle     time.Duration
	Defs     port.Definitions
	Families map[string]dialect.Family
	// Saver makes the Saver of a run, and a new one when the run changes its model. nil: compact.SaveNothing.
	Saver func(Setup) compact.Saver
	// Plan returns the plan of the job of a run, which stands behind the summary; an empty one is none. Without the function
	// there is none either. It must return when ctx ends: after planWait, or after an error, the summary is made without the
	// plan, because a compaction that is needed never waits for a text. Report.PlanErr says why.
	Plan func(ctx context.Context, rc port.RunContext) ([]byte, error)
	// Levers says what is switched on for a run on one model. It is given what Saver is given, so the run with its manifest
	// (Setup.Run.Manifest), the connection and the record of the model: one Control answers for runs with different switches.
	// nil: AllLevers.
	//
	// The answer is kept for one run on one pair of connection and record, on this copy. It is asked again when the pair
	// changes, and nothing of the earlier answer holds then. What was already done stays, but the notes that Prune made are in
	// no journal: they come back only when Control next builds the request itself with them, at the latest with the next
	// compaction. A copy that takes a run over asks for itself. Like Observe it is called by the task of the run and must
	// not wait; runs call it at the same time.
	Levers func(Setup) Levers
	// Observe, when it is set, is told what was done. It is called by the task of the run and must not wait.
	Observe func(Report)
}

// Setup is what Deps.Saver and Deps.Levers may know about their run (FG26, FG21).
type Setup struct {
	Run   port.RunContext
	Conn  port.ConnectionRef
	Model dialect.ModelRecord
	// Counter estimates tokens for the organization of the run. CounterModel is the name it knows the model under.
	Counter      core.TokenCounter
	CounterModel string
	// KeepTokens is how much of the newest transcript a compaction keeps.
	KeepTokens int
}

// Levers switches the ways to save tokens one by one (FG21, FG26). Compaction itself has no switch: a model record without
// a window and without a threshold is never compacted.
type Levers struct {
	Results     bool // the Saver may shorten a result before it is recorded
	CompactJSON bool // JSON results lose the white space between their values
	Prune       bool // old results become notes before a compaction is needed
	Continue    bool // the summary goes on from the cached request
	Route       bool // a cheaper model of the run's manifest may write the summary
	// Learn: estimates follow the counts that the provider reports. Off: the run teaches the counter nothing; the counter is
	// the organization's, so its estimates still follow what was taught under that model.
	Learn bool
}

// AllLevers has every lever on (FG26).
func AllLevers() Levers {
	return Levers{Results: true, CompactJSON: true, Prune: true, Continue: true, Route: true, Learn: true}
}

// Action names what a Report is about (FG26).
type Action uint8

// The actions.
const (
	Compacted Action = 1 // older turns became a summary
	Pruned    Action = 2 // old results became notes
	Failed    Action = 3 // a compaction was needed and did not come about
	// PicturesLeftOut: older pictures were left out of the request, because the provider takes one with so many badly. It is no
	// compaction: it costs nothing, and the journal has no entry of it.
	PicturesLeftOut Action = 4
)

// Report says what was done to the context of a run (FG26, FG53). It holds no text of the conversation.
type Report struct {
	Org    core.OrgID
	Run    core.RunID
	Turn   core.Turn
	Action Action
	Forced bool // the run could not go on without it
	// Before and After are the size of the context in tokens; After is an estimate.
	Before, After int
	// Pictures is how many pictures PicturesLeftOut is about: those left out now that no report of this copy named before. Such
	// a report has no sizes. The number follows from the journal, so it includes pictures whose results are notes already.
	Pictures int
	// Continued says that the summary went on from the cached request; Conn is who wrote it. Usage is what the calls cost
	// whose answer was read to its end, also when that answer was no summary. A call that failed or broke off is not in it.
	// The AI credits are known only when every one of these calls said them (FP2).
	Continued bool
	Conn      port.ConnectionRef
	Usage     port.Usage
	Took      time.Duration
	Err       error
	// RouteErr says why the cheaper model of Levers.Route did not write the summary; the run's own model was asked instead.
	RouteErr error
	// PlanErr says why the plan of the job is not behind the summary, when Deps.Plan could not give it.
	PlanErr error

	calls int // those that Usage has
}

// count adds what one call cost.
func (r *Report) count(u port.Usage) {
	r.calls++
	credits := port.AICredits{Known: u.AICredits.Known && (r.calls == 1 || r.Usage.AICredits.Known)}
	if credits.Known {
		credits.Milli = r.Usage.AICredits.Milli + u.AICredits.Milli
	}
	r.Usage = port.Usage{
		Input: r.Usage.Input + u.Input, CachedInput: r.Usage.CachedInput + u.CachedInput,
		CacheWrite: r.Usage.CacheWrite + u.CacheWrite, Output: r.Usage.Output + u.Output,
		Estimated: r.Usage.Estimated || u.Estimated, AICredits: credits, Limits: u.Limits,
	}
}

// Control is the engine's ContextControl (FG26). It is safe for any number of runs.
type Control struct {
	d      Deps
	ids    *core.IDSource
	random io.Reader

	mu       sync.Mutex // guards the fields below only, and is never held while something waits
	counters map[core.OrgID]*learned
	swept    time.Duration
}

// learned is the counter of one organization, and when a run of it last made a step.
type learned struct {
	core.LearnedCounter
	used time.Duration
}

var _ engine.ContextControl = (*Control)(nil)

// New returns the ContextControl of one engine copy.
func New(d Deps) *Control {
	d.Model = engine.Idle(d.Model, d.RT, d.Idle)
	return &Control{d: d, ids: core.NewIDs(d.RT), random: core.EntropyOf(d.RT), counters: map[core.OrgID]*learned{}}
}

var (
	errFresh = errors.New("control: no answer came since the last compaction, so another one would find nothing new")
	errCut   = errors.New("control: nothing can be summarized: what is always kept fills the context")
)

// BeforeStep implements engine.ContextControl. In most turns it adds a few numbers and reads nothing: the journal is read
// only when the size says that something may have to be done. A second call in one turn means that the engine has moved the run to
// its next model.
func (c *Control) BeforeStep(ctx context.Context, r engine.ContextRun) error {
	if r.Pieces() == nil {
		return nil
	}
	s := c.state(r)
	moved := s.looked == r.Turn()
	s.looked = r.Turn()
	if tooManyPictures(s.model, r.Pieces()) {
		if err := c.trim(r, s); err != nil {
			return err
		}
	}
	if s.threshold <= 0 {
		return nil
	}
	c.use(r.Context().Org, s)
	s.learn(r)
	if s.atMost(r) < s.next {
		s.sent(r)
		return nil
	}
	err := c.look(ctx, r, s, moved)
	c.state(r).sent(r) // a compaction may have changed the model
	return err
}

// OnModelError implements engine.ContextControl. For a conversation that is too long it makes one compaction. While the
// provider is busy or down it tries that again, for retryFor; then the next model of the run's list is asked (RC74, U81).
// When none is left, the engine's own step meets the outage and parks the run, or finds the provider back and asks here
// again. When the conversation stays too long and a model failed in passing, met is an engine.SummaryPassed, also when a
// model after it cannot make the summary at all: then the run does not give up, and parks to be tried again by the clock.
// An error that only a person can put right is met: no next model is asked, and the engine parks the run for it (WD44).
func (c *Control) OnModelError(
	ctx context.Context, r engine.ContextRun, err error, try int,
) (wait time.Duration, giveUp bool, met error) {
	if _, long := errors.AsType[port.ErrTooLong](err); !long {
		return engine.Backoff(c.random, try), false, nil
	}
	if r.Pieces() == nil {
		return 0, true, nil
	}
	s := c.state(r)
	s.calls = nil // the calls of all tries and models from here on are of the one summary that may be made
	if s.leftTurn != r.Turn() {
		s.left, s.leftTurn = nil, r.Turn()
	}
	for moved := false; ; moved = true {
		err := c.persist(ctx, r, moved)
		switch {
		case err == nil, halted(err):
			return 0, false, nil
		case forAPerson(err):
			return 0, false, err
		case !passing(err) && !away(err):
			left := c.state(r).left // a model before this one may do it later
			return 0, left == nil && !ownEnding(err), later(left)
		}
		failed := c.failed(c.state(r).left, err)
		if !c.next(r) {
			return 0, false, later(failed)
		}
		c.state(r).left = failed
	}
}

// failed adds the failure of one model to what is known of those before it. Only a passing one counts, and of the times that
// the providers named the earliest is kept, since the summary can be made then.
func (c *Control) failed(before *engine.SummaryPassed, err error) *engine.SummaryPassed {
	if !passing(err) {
		return before
	}
	var now engine.SummaryPassed
	if before != nil {
		now = *before
	}
	if busy, ok := errors.AsType[port.ErrBusy](err); ok && busy.RetryAfter > 0 {
		if at := c.d.RT.Now().Add(busy.RetryAfter); now.NotBefore.IsZero() || at.Before(now.NotBefore) {
			now.NotBefore = at
		}
	}
	return &now
}

// later returns p as met of OnModelError, and no error for nil.
func later(p *engine.SummaryPassed) error {
	if p == nil {
		return nil
	}
	return *p
}

// persist makes a compaction with the model that the run has now, and tries again while the provider is busy or down. The
// error is that of the last try. After a route that moved, the question is built for the new pool and asked at once; the
// third move counts as a busy provider.
func (c *Control) persist(ctx context.Context, r engine.ContextRun, moved bool) error {
	until := c.d.RT.Steady() + retryFor
	moves := 0
	for n := 1; ; n++ {
		err := c.force(ctx, r, moved)
		if rerouted(err) {
			if moves++; moves < movesAsBusy {
				if halt := r.Ready(0); halt != nil {
					return halt
				}
				continue
			}
		} else if err == nil || !passing(err) {
			return err
		}
		again := engine.Backoff(c.random, n)
		if busy, ok := errors.AsType[port.ErrBusy](err); ok {
			again = max(again, busy.RetryAfter)
		}
		if c.d.RT.Steady()+again > until {
			return err
		}
		if err := r.Ready(again); err != nil {
			return err
		}
	}
}

// next takes the run to the next model of its manifest, and reports whether it can be asked now.
func (c *Control) next(r engine.ContextRun) bool {
	models := r.Context().Manifest.Doc.Models
	at := slices.Index(models, r.Connection()) + 1
	if at >= len(models) {
		return false
	}
	if r.SwitchConnection(models[at]) == nil {
		return true
	}
	if r.Connection() != models[at] {
		return false // nothing changed: the engine tries the same move after its next step, and says why it fails
	}
	// The run has the other model and no request for it. When Rebuild fails too, the engine knows why.
	h, err := r.History()
	if err != nil {
		return false
	}
	omitted := omitPictures(r.Model(), h.Blocks)
	if r.Rebuild(h.Blocks) != nil {
		return false
	}
	c.leftOut(r, c.state(r), omitted)
	return true
}

// passing reports whether the same question may be answered a while later.
func passing(err error) bool {
	if fault, ok := errors.AsType[*dialect.StreamError](err); ok {
		return fault.Fault == dialect.FaultRetry
	}
	return is[port.ErrBusy](err) || is[port.ErrProviderDown](err) || errors.Is(err, errBroken) || rerouted(err)
}

// rerouted reports whether the question was answered with the pool that the route moved to, which the run has taken.
func rerouted(err error) bool {
	moved, ok := errors.AsType[port.ErrRouteMoved](err)
	return ok && moved.Pool != nil
}

// ownEnding reports whether the run's next step meets the same error. The engine then parks or ends the run for the right
// reason, which a hook cannot say.
func ownEnding(err error) bool {
	return is[port.ErrLimitReached](err) || is[port.ErrLeaseUnavailable](err) || is[port.ErrHandleRejected](err) || away(err)
}

// forAPerson reports whether only a person can put the error right, at the connection that gave it: the account is used up, the
// credential is refused, or the model is unknown.
func forAPerson(err error) bool {
	return is[port.ErrCapReached](err) || is[port.ErrAuthFailed](err) || is[port.ErrUnknownModel](err)
}

// away reports whether the model does not answer this run, however long it waits. The next model is asked at once.
func away(err error) bool {
	return is[port.ErrProviderOff](err) || is[port.ErrRouteMoved](err) || is[port.ErrConnectionRemoved](err)
}

func is[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

// halted reports whether the run must not go on.
func halted(err error) bool {
	return errors.Is(err, engine.ErrStopped) || errors.Is(err, engine.ErrLost) || errors.Is(err, engine.ErrNotAllowed)
}

// counter returns the counter of an organization, and drops those that no run has used for keepCounter (GR608).
func (c *Control) counter(org core.OrgID) *learned {
	now := c.d.RT.Steady()
	c.mu.Lock()
	defer c.mu.Unlock()
	if now-c.swept >= noteUse {
		c.swept = now
		maps.DeleteFunc(c.counters, func(_ core.OrgID, l *learned) bool { return now-l.used > keepCounter })
	}
	l := c.counters[org]
	if l == nil {
		l = new(learned)
		c.counters[org] = l
	}
	l.used = now
	return l
}

// use notes that a run works with its counter. A run keeps the one it has, also when a long tool call outlived the entry
// here: then its counter becomes the one of the organization again, unless there is another by now.
func (c *Control) use(org core.OrgID, s *state) {
	now := c.d.RT.Steady()
	if s.used > 0 && now-s.used < noteUse {
		return
	}
	s.used = now
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counters[org] == nil {
		c.counters[org] = s.counter
	}
	if c.counters[org] == s.counter {
		s.counter.used = now
	}
}

// Result implements engine.ContextControl.
func (c *Control) Result(r engine.ContextRun, p toolcall.Planned, result port.ToolResult) []byte {
	if len(result.Body) == 0 || len(result.Content) > 0 {
		return result.Body
	}
	return c.state(r).shorten(p, result, slices.Contains(r.Context().Manifest.Doc.Tools, "read"))
}

func (c *Control) observe(r engine.ContextRun, report Report) {
	if c.d.Observe != nil {
		rc := r.Context()
		report.Org, report.Run, report.Turn = rc.Org, rc.Run, r.Turn()
		c.d.Observe(report)
	}
}

// state returns what is remembered about the run. It belongs to one pair of connection and model; of the pair before it only
// the notes stay, that the cheaper model was refused, and the turn of the last look.
func (c *Control) state(r engine.ContextRun) *state {
	note := r.Note()
	old, _ := (*note).(*state)
	conn := r.Connection()
	model := r.Model()
	if old != nil && old.conn == conn && old.model == model {
		return old
	}
	s := &state{
		conn: conn, model: model, threshold: policy.Threshold(int(model.Window), int(model.CompactAt)), levers: AllLevers(),
		counter: c.counter(r.Context().Org), name: conn.Connection.String() + "/" + conn.Model, notes: map[engine.CallName]string{},
	}
	if old != nil {
		s.notes, s.refused, s.calls, s.looked = old.notes, old.refused, old.calls, old.looked
		s.left, s.leftTurn = old.left, old.leftTurn
	}
	setup := Setup{
		Run: r.Context(), Conn: conn, Model: model, Counter: s.counter, CounterModel: s.name, KeepTokens: policy.KeepTokens(s.threshold),
	}
	if c.d.Levers != nil {
		s.levers = c.d.Levers(setup)
	}
	if c.d.Saver != nil {
		s.saver = c.d.Saver(setup)
	}
	if s.saver == nil {
		s.saver = compact.SaveNothing{}
	}
	_, nothing := s.saver.(compact.SaveNothing)
	s.from = s.threshold
	if s.levers.Prune && !nothing {
		s.from = s.threshold / 2
	}
	s.next = s.from
	*note = s
	return s
}
