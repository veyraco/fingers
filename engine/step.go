package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
)

// connect makes the run use a pair of its manifest. The conversation is built again: reasoning goes back only to the
// model that wrote it, and another family has other bytes.
func (a *actor) connect(c port.ConnectionRef) error {
	var model dialect.ModelRecord
	var prefix *prompt.Prefix
	err := a.patiently("engine/prefix", func(ctx context.Context) (err error) {
		record, err := a.e.d.Defs.Model(ctx, a.rc.Manifest, c)
		if model, err = a.pooled(c, record, err); err != nil {
			return err
		}
		prefix, err = a.e.d.Prompt.PrefixFor(ctx, a.rc.Manifest, model)
		return err
	})
	if err != nil {
		return err
	}
	if a.e.d.Families[model.Family] == nil {
		return fmt.Errorf("engine: there is no request family %q", model.Family)
	}
	a.conn, a.model, a.prefix = c, model, prefix
	return nil
}

// rebuild makes the pieces of the run from blocks, whose images have no bytes yet.
func (a *actor) rebuild(blocks []dialect.Block) error {
	if err := a.withImages(blocks); err != nil {
		return err
	}
	pieces := prompt.NewPieces(a.prefix, a.core)
	if err := pieces.Reset(blocks); err != nil {
		return err
	}
	a.pieces = pieces
	return nil
}

// conversation reads the conversation of the run from the journal, and adds the notices that no entry has yet.
func (a *actor) conversation() (*past, error) {
	entries, _, err := a.read()
	if err != nil {
		return nil, err
	}
	p, err := history(entries, a.get)
	if err != nil {
		return nil, unavailable(err)
	}
	for _, m := range a.unsaved {
		p.blocks, p.turns = append(p.blocks, m.block), append(p.turns, p.turn+1)
	}
	return p, nil
}

// Transcript implements Run.
func (a *actor) Transcript() []dialect.Block {
	p, err := a.conversation()
	if err != nil {
		a.broken = err
		return nil
	}
	return p.blocks
}

// SwitchConnection implements Run.
func (a *actor) SwitchConnection(c port.ConnectionRef) error {
	if c == a.conn {
		return nil
	}
	if undefined(a.broken) { // the run parks; it does not try another pair
		return a.broken
	}
	if !slices.Contains(a.rc.Manifest.Doc.Models, c) {
		return fmt.Errorf("engine: the manifest of the run does not name the model %q of connection %s", c.Model, c.Connection)
	}
	p, err := a.conversation()
	if err != nil {
		return err
	}
	if err := a.connect(c); err != nil {
		if undefined(err) {
			a.broken = err // a hook that goes on all the same does not keep the run from parking
		}
		return err
	}
	return a.rebuild(p.blocks)
}

// nextConnection goes on to the next pair of the manifest, and reports whether there was one.
func (a *actor) nextConnection() (bool, error) {
	models := a.rc.Manifest.Doc.Models
	at := slices.Index(models, a.conn) + 1
	if at >= len(models) {
		return false, nil
	}
	return true, a.SwitchConnection(models[at])
}

// build is step 2. Nothing is encoded here: the hook looks at the request, and may compact the conversation. Its context
// ends with a stop, because a compaction asks a model.
func (a *actor) build(context.Context) ([]message, error) {
	if err := a.beforeStep(); err != nil {
		return nil, err
	}
	return a.takeInjected(), nil
}

// beforeStep lets the hook look at the request that the run would make now.
func (a *actor) beforeStep() error {
	if err := a.e.h.Context.BeforeStep(a.halt.work, a); err != nil {
		return cmp.Or(a.forAPerson(err), err)
	}
	return a.broken
}

// send is step 3. Before every try the run is asked whether it may still act: the waits between tries can take minutes, and so
// can a compaction in front of the first one.
func (a *actor) send(ctx context.Context, try int) (reply, error) {
	if try == 0 {
		id, err := a.e.ids.New()
		if err != nil {
			return reply{}, err
		}
		a.call, a.retryUntil, a.moves, a.renewed = id, 0, 0, port.ConnectionRef{}
		a.asked, a.spans.worked = a.e.d.RT.Steady(), true
		clear(a.named)
	}
	effort := a.effort()
	r := reply{id: a.call.String(), author: dialect.Author{Family: a.model.Family, Model: a.model.Model, Reasoning: effort}}
	if try > 0 {
		r.id = fmt.Sprintf("%s-%d", r.id, try)
		a.e.count(func(s *Stats) { s.ModelRetries++ })
	}
	if err := a.proved(); err != nil {
		return r, err
	}
	if err := a.granted(); err != nil {
		return r, err
	}
	a.sentPool = a.Pool(a.conn)
	content := a.pieces.Request(a.gap())
	if len(content.Sections) == 0 {
		return r, errors.New("engine: there is no request: a call has no result")
	}
	options := dialect.StepOptions{CacheKey: a.rc.Run.String(), NoTools: a.lastStep() || a.formStep(), Reasoning: effort}
	r.left = a.fit(&options)
	r.sent = sent{conn: a.conn, model: a.model.Model} // also of a step that fails: a silent one is written with its pair
	stream, err := a.e.d.Model.Step(ctx, port.StepRequest{
		Handle: a.rc.Handle, Org: a.rc.Org, Run: a.rc.Run, RootOrder: a.rc.RootOrder, Call: a.call,
		Try: uint8(min(try, 255)), Pool: a.sentPool, Redo: uint32(a.loop.turn) <= a.redo.Load(), Conn: a.conn, Family: a.model.Family, MaxOutput: a.model.MaxOutput,
		Options: options, Content: content,
	})
	if err != nil {
		return r, err
	}
	r.stream, r.reader = stream, a.prefix.Family.NewReader(a.model)
	return r, nil
}

// gap is the usual time between two requests of such a run, as its manifest says; zero when it does not.
func (a *actor) gap() time.Duration { return time.Duration(a.rc.Manifest.Doc.GapSeconds) * time.Second }

// unasked implements host. A job has no message for it.
func (a *actor) unasked(context.Context) string { return "stopped" }

// again decides about a model step that failed (RC74). What the error says comes first; the hook is asked about the
// rest, and the engine keeps the time that all waits of a step may take together. A renewed credential is repeated once
// for a step and a connection, at once: no hook is asked, and the time for repeats does not begin. After a used-up
// account, a refused credential and an unknown model the run parks, also when its manifest has another model: the work
// and the cost of an organization do not move to another connection because a person has to look after this one. The same
// holds when the hook met one of the three, because it asked for a summary (WD44).
func (a *actor) again(ctx context.Context, err error, try int, keep func() error) (bool, error) {
	a.heard(err) // before anything leaves this model
	if renewed, ok := errors.AsType[port.ErrRenewed](err); ok {
		if renewed.Started || a.renewed == a.conn {
			return false, a.forAPerson(port.ErrAuthFailed(renewed))
		}
		a.renewed = a.conn
		return true, a.waits(0)
	}
	if end := a.forAPerson(err); end != nil {
		return false, end
	}
	var limit port.ErrLimitReached
	if moved, ok := errors.AsType[port.ErrRouteMoved](err); ok && moved.Pool != nil && a.e.usable(*moved.Pool) {
		return a.follow(ctx, err, *moved.Pool, try, keep) // the same model, built again for the pool of the record
	}
	switch {
	case errors.As(err, &limit):
		return false, &ending{limit: limitOf(limit.Which)}
	case isA[port.ErrProviderOff](err), isA[port.ErrRouteMoved](err), isA[port.ErrConnectionRemoved](err):
		return a.elsewhere(err) // no wait helps: this model is not asked a second time
	case isA[port.ErrCut](err): // there is no answer to go on with, and the same request would be cut again
		return false, nil
	case isA[port.ErrHandleRejected](err), isA[port.ErrBadRequest](err), errors.Is(err, ErrLost), errors.Is(err, errJournal):
		return false, nil
	case isTooLong(err):
		wait, giveUp, failure := a.modelError(port.ErrTooLong{Started: started(err)}, try)
		if failure != nil {
			return false, failure
		}
		if giveUp {
			return false, nil
		}
		return true, a.waits(wait)
	}
	if fault := (*dialect.StreamError)(nil); errors.As(err, &fault) && fault.Fault == dialect.FaultFinal {
		return false, nil
	}
	return a.afterWait(ctx, err, try, keep)
}

// afterWait decides about an error that a wait may take away.
func (a *actor) afterWait(_ context.Context, err error, try int, keep func() error) (bool, error) {
	now := a.e.d.RT.Steady()
	if a.retryUntil == 0 {
		a.retryUntil = now + a.e.c.RetryFor
	}
	conn, model := a.conn, a.model.Model
	wait, giveUp, failure := a.modelError(err, try)
	if failure != nil {
		return false, failure
	}
	// A silent answer is written before the wait, so that a copy that takes the run over during it counts it too.
	silent := errors.Is(err, errSilent)
	if silent {
		if failure := keep(); failure != nil {
			return false, failure
		}
	}
	var busy port.ErrBusy
	if errors.As(err, &busy) {
		wait = max(wait, busy.RetryAfter)
	}
	if giveUp || now+wait > a.retryUntil {
		return a.elsewhere(err)
	}
	if a.conn != conn {
		wait = 0 // the hook moved the run to another provider
	} else if silent {
		entries, _, failure := a.read()
		if failure != nil {
			return false, failure
		}
		n, failure := silences(entries, uint32(a.loop.turn), conn.Connection, model)
		if failure != nil {
			return false, unavailable(failure)
		}
		if n >= silentTries {
			return a.elsewhere(err)
		}
	}
	return true, a.waits(wait)
}

// modelError asks the hook about an error. failure ends or parks the run.
func (a *actor) modelError(err error, try int) (wait time.Duration, giveUp bool, failure error) {
	wait, giveUp, met := a.e.h.Context.OnModelError(a.halt.work, a, err, try)
	if isTooLong(err) {
		a.loop.passed = nil
		if passed, ok := errors.AsType[SummaryPassed](met); ok {
			a.loop.passed = &passed
		}
	}
	return wait, giveUp, cmp.Or(a.broken, a.forAPerson(met))
}

// forAPerson returns what parks the run after an error of a model that only a person can put right, and nil for any other
// error. One of the three passes by itself: a used-up plan. The run of a job then parks with the time to look again, and a
// person can still wake it before. An answer does not wait (actor.settle).
func (a *actor) forAPerson(err error) error {
	if used, ok := errors.AsType[port.ErrCapReached](err); ok {
		if !used.Plan && used.ResetsAt.IsZero() {
			return parks(core.ParkModelConnection, "the account of the model is used up at the provider")
		}
		return &ending{
			park: core.ParkModelConnection, due: planDue(a.e.d.RT.Now(), used.ResetsAt),
			note: "the plan of the model is used up at the provider, and the run waits until it may be used again",
		}
	}
	switch {
	case isA[port.ErrAuthFailed](err):
		return parks(core.ParkModelConnection, "the provider does not take the credential of the connection")
	case isA[port.ErrUnknownModel](err):
		return parks(core.ParkModelConnection, "the provider does not know the model by the name of the connection")
	}
	return nil
}

// The times at which a run that waits for a plan looks again.
const (
	planProbe = time.Hour          // without a reset time, and with one that is not ahead
	planLeast = time.Minute        // a reset time that is nearer
	planMost  = 8 * 24 * time.Hour // a reset time that is further: more than the window of a week
)

// planDue returns when a run whose plan is used up is looked at again. The time comes from outside, so it is not taken as
// it is: never in the past, never at once, and never so far that the run is forgotten.
func planDue(now, resets time.Time) time.Time {
	if !resets.After(now) {
		return now.Add(planProbe)
	}
	return now.Add(min(max(resets.Sub(now), planLeast), planMost))
}

// heard keeps the time that a busy model named for another try. Only the last answer of a connection counts: any other
// answer takes the time of the one before it away.
func (a *actor) heard(err error) {
	busy, ok := errors.AsType[port.ErrBusy](err)
	if !ok || busy.RetryAfter <= 0 {
		delete(a.named, a.conn)
		return
	}
	if a.named == nil {
		a.named = map[port.ConnectionRef]time.Time{}
	}
	a.named[a.conn] = a.e.d.RT.Now().Add(busy.RetryAfter)
}

// namedDue returns when a run is looked at again that parks because no model of a step answers: at the earliest of the named
// times, since the run can go on with any of its models, within the limits of SummaryPassed.due. It is zero when no model
// named a time, and the host chooses.
func (a *actor) namedDue() time.Time {
	var first SummaryPassed
	for _, at := range a.named {
		if first.NotBefore.IsZero() || at.Before(first.NotBefore) {
			first.NotBefore = at
		}
	}
	return first.due(a.e.d.RT.Now())
}

// elsewhere goes on with the next pair of the manifest. The hook looks at the request again, because it was written anew from the
// journal for a model with other limits. After the last pair the run parks: people and time may help. As a provider that is
// away it is due when namedDue says.
func (a *actor) elsewhere(err error) (bool, error) {
	if isA[port.ErrLeaseUnavailable](err) { // the same for every provider
		return false, parks(core.ParkBudgetLease, "the limits of the organization cannot be asked")
	}
	moved, failure := a.nextConnection()
	switch {
	case failure != nil:
		return false, failure
	case moved:
		if failure := a.beforeStep(); failure != nil {
			return false, failure
		}
		return true, nil
	}
	if isA[port.ErrConnectionRemoved](err) {
		return false, parks(core.ParkConnectionRemoved, "the connection of the model was removed")
	}
	return false, &ending{park: core.ParkProviderDown, due: a.namedDue(), note: "no model of the run answers"}
}

// waits lets the run wait between two tries.
func (a *actor) waits(d time.Duration) error { return a.wait(d, func() bool { return false }) }

func isA[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

func started(err error) bool {
	step, ok := errors.AsType[port.StepError](err)
	return !ok || step.AnswerStarted() // an error inside the stream came with the answer
}

func limitOf(k port.LimitKind) Limit {
	switch k {
	case port.LimitTokens:
		return LimitTokens
	case port.LimitCredits:
		return LimitCredits
	}
	return LimitMoney
}

// overflowed implements host: the window was full, by what the provider says (GR645) or by its counts (GR672). The three
// counts of the input are separate ones (dialect.Usage).
func (a *actor) overflowed(an *answer) bool {
	input := an.usage.Input + an.usage.CachedInput + an.usage.CacheWrite
	return an.stop == dialect.StopWindow || tooLongAfterAll(an.stop, input, an.usage.Output, a.model.Window)
}

// tooLongAfterAll reports whether an answer without an error says that the conversation did not fit: more input than the
// window, or a full window and not one token of output (finished_answers in conformance/dialect/errors.json).
func tooLongAfterAll(stop dialect.StopReason, input, output uint64, window uint32) bool {
	switch {
	case window == 0:
		return false
	case stop == dialect.StopEnd:
		return input > uint64(window)
	case stop == dialect.StopMaxOutput:
		return output == 0 && input*100 >= uint64(window)*99
	}
	return false
}

// cutShort reports whether an answer ended at its limit before it had the output that was asked for. The window was nearly
// full then, and a compaction helps the next request.
func cutShort(stop dialect.StopReason, output uint64, wanted uint32) bool {
	return stop == dialect.StopMaxOutput && wanted > 0 && output < uint64(wanted)
}

// silentTries is how many silent answers in a row of one step a model gets before the run goes on without it.
const silentTries = 3

// silences counts, from the journal, the silent answers in a row that a model gave to the step of a turn, so that a copy
// that takes the run over counts the same ones, each once. The row ends at an answer that said something and broke, at a
// recorded answer, and where the run parked or was taken up again after a wait: it has its tries anew then. A takeover
// does not end it. What other models of the run did is not looked at, and a break that said nothing has no entry.
func silences(entries []journal.Entry, turn uint32, conn port.ConnectionID, model string) (n int, err error) {
	for _, e := range slices.Backward(entries) {
		switch e.Kind {
		case journal.KindAnswer, journal.KindPark:
			return n, nil
		case journal.KindOpen, journal.KindWithdrawn:
		default:
			continue
		}
		body, err := journal.DecodeBody(e.Kind, e.Body)
		if err != nil {
			return 0, fmt.Errorf("engine: entry %s: %w", e.Pos, err)
		}
		switch m := body.(type) {
		case *journalv1.Open:
			if m.GetReason() == journalv1.OpenReason_OPEN_REASON_RESUME {
				return n, nil
			}
		case *journalv1.Withdrawn:
			if m.GetTurn() != turn {
				return n, nil
			}
			if c := m.GetCall(); bytes.Equal(c.GetConnectionId(), conn[:]) && c.GetModel() == model {
				if !m.GetSilent() {
					return n, nil
				}
				n++
			}
		}
	}
	return n, nil
}
