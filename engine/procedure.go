package engine

// This file carries out the moves of the host's procedure (port.Procedure). Its invariants:
//
//   - A move stands in the journal before anything of it is carried out. A copy that takes the run over carries out the
//     written move and does not ask the host for it again.
//   - The calls of a move are the calls of an answer that no model gave (Answer.host_move). They take the same way as the
//     calls of the model: plan, key, change row, approval, journal, and what a takeover does with them.
//   - Such a turn is no step of the model and counts against no step limit. MaxMoves bounds them.
//   - No move ends a run as done. check and nothing_to_do lead to the proof.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
)

// MaxReturns is how often one attempt goes back to the model because its proof failed (FG12). The points of a procedure
// count as one of them.
const MaxReturns = 2

// moving is where the procedure of a run stands. The journal says all of it (history).
type moving struct {
	made     int             // the moves written
	pending  *journalv1.Move // written and not carried out
	due      port.MomentKind // zero: the host is not asked before the next step of the model
	last     bool            // the last answer is one of the host
	turns    core.Turn       // the turns that the calls of the host took
	bound    int             // the most steps of the model; zero: no bound of a move
	answered bool            // the model gave an answer without a call
	text     []byte          // of the last answer of the model, when it had no call
	heard    bool            // a message of a person came after the last answer of the model
	atLimit  bool            // the model has used its steps, and the limit waits for the moves of the host; not stored

	// Of the form of the final answer (formDue); they count with and without a procedure.
	ended   bool // the last answer of the model asked for no call
	formed  bool // the last answer of the model was made without tools, on the request for the form
	forming bool // the next step of the model is the one that was asked for; not stored
}

// asks reports whether the host is asked for a further move.
func (a *actor) asks() bool {
	return a.e.d.Procedure != nil && !a.answers() && a.host.made < port.MaxMoves
}

// hostNext reports whether a move of the host may stand for the next step: one is written, or one is due and the host may
// still be asked. The limit of steps is one of the model, so it waits that long.
func (a *actor) hostNext() bool {
	return a.host.pending != nil || a.host.due != 0 && a.asks()
}

// move implements host. It carries out the move that is due before the next step of the model. The answer that it returns
// stands for that step; without one the model is asked, and this is where a limit of steps that waited for the host ends
// the run.
func (a *actor) move(context.Context) (*answer, error) {
	atLimit := a.host.atLimit
	a.host.atLimit = false
	an, err := a.carryOut()
	if an == nil && err == nil && atLimit && a.halt.err() == nil {
		return nil, &ending{limit: LimitTurns}
	}
	return an, err
}

// carryOut carries out the move that is due. Without an answer of the host and without an error the model is next.
func (a *actor) carryOut() (*answer, error) {
	if a.halt.err() != nil { // the loop ends it
		return nil, nil
	}
	m := a.host.pending
	if m == nil {
		if a.host.due == 0 || !a.asks() {
			return nil, nil
		}
		var err error
		if m, err = a.nextMove(a.host.due); err != nil {
			return nil, err
		}
		if err := a.shows(m); err != nil {
			return nil, err
		}
	}
	a.host.due = 0
	switch port.MoveKind(m.GetKind()) {
	case port.MoveCheck, port.MoveNothingToDo:
		if a.host.heard { // the model reads the message before anything is proved
			return nil, nil
		}
		return hostAnswer(m), nil
	case port.MoveCalls:
		return hostAnswer(m), nil
	case port.MoveHandOver:
		return nil, parks(core.ParkAnswer, string(m.GetQuestion()))
	}
	return nil, nil // the blocks of a loop and of points are in the conversation: the model is asked
}

// nextMove asks the host for a move and writes it.
func (a *actor) nextMove(moment port.MomentKind) (*journalv1.Move, error) {
	p, err := a.conversation()
	if err != nil {
		return nil, err
	}
	at := port.Moment{Run: a.rc, Kind: moment, Number: a.host.made + 1, Answered: a.host.answered}
	switch moment {
	case port.MomentCallsDone:
		at.Results = p.moveResults
	case port.MomentAnswer:
		// A call that ends the run leaves an answer with calls, which has no text here.
		at.Answer, at.Partial = a.host.text, !a.host.ended || a.stop != dialect.StopEnd
	}
	var given port.Move
	if err := a.patiently("engine/procedure", func(ctx context.Context) (err error) {
		given, err = a.e.d.Procedure.Next(ctx, at)
		return err
	}); err != nil {
		return nil, err
	}
	if err := moveFault(given, moment); err != nil {
		return nil, fmt.Errorf("engine: move %d of the host: %w", at.Number, err)
	}
	if given.Kind == port.MovePoints && returnsOf(p.notices) >= MaxReturns {
		given = port.Move{Kind: port.MoveCheck}
	}
	m := &journalv1.Move{
		Number: uint32(at.Number), Kind: uint32(given.Kind), Moment: uint32(moment), Points: given.Points,
		Question: given.Question, StepLimit: given.StepLimit, Notices: noticesBody(a.unsaved),
	}
	for _, c := range given.Calls {
		m.Calls = append(m.Calls, &journalv1.HostCall{Tool: c.Tool, Arguments: c.Arguments})
	}
	if len(given.Opening) > 0 {
		var parts []port.OpeningPart
		parts, m.OpeningCut = prompt.CutOpening(given.Opening)
		m.Opening = openingBody(parts)
	}
	if _, err := a.append(journal.KindMove, m); err != nil {
		return nil, err
	}
	a.unsaved = nil
	a.host.made++
	if err := a.further(); err != nil {
		return nil, err
	}
	return m, nil
}

// shows takes into the run what a written move says by itself, as history does for a copy that takes the run over.
func (a *actor) shows(m *journalv1.Move) error {
	a.host.pending = nil
	switch port.MoveKind(m.GetKind()) {
	case port.MoveCalls, port.MoveCheck, port.MoveNothingToDo, port.MoveHandOver:
		a.host.pending = m
	case port.MoveLoop:
		a.host.bound = lowered(a.host.bound, a.loop.turn-1-a.host.turns, m.GetStepLimit())
	case port.MovePoints:
		a.returned = true
	}
	b, ok := moveBlock(m)
	if !ok {
		return nil
	}
	// The run may hold private data from here on, as with an opening.
	if len(m.GetOpening()) > 0 && !a.flags().PrivateRead {
		f := a.flags()
		f.PrivateRead = true
		a.flagsRead.Store(&f)
		if err := a.e.h.Sandbox.Flags(a.halt.work, a, f.PrivateRead, f.Hosts); err != nil {
			return err
		}
	}
	return a.pieces.Add(b)
}

// moveBlock is what a move adds to the conversation.
func moveBlock(m *journalv1.Move) (dialect.Block, bool) {
	var opening []port.OpeningPart
	for _, p := range m.GetOpening() {
		opening = append(opening, port.OpeningPart{
			Kind: port.OpeningKind(p.GetKind()), Role: port.OpeningRole(p.GetRole()), Label: port.TrustLabel(p.GetLabel()), Text: p.GetText(),
		})
	}
	return prompt.Move(port.MoveKind(m.GetKind()), opening, m.GetOpeningCut(), m.GetPoints(), m.GetQuestion())
}

// hostAnswer is the answer that stands for a step of the model: the calls of the move, or nothing.
func hostAnswer(m *journalv1.Move) *answer {
	a := &answer{
		id: fmt.Sprintf("host-%d", m.GetNumber()), host: m.GetNumber(), stop: dialect.StopEnd, have: map[uint16]bool{},
	}
	for i, c := range m.GetCalls() {
		a.stop = dialect.StopToolCalls
		a.parts = append(a.parts, dialect.AnswerPart{
			Kind: dialect.AnswerToolCall, CallID: fmt.Sprintf("host_%d_%d", m.GetNumber(), i+1),
			Tool: c.GetTool(), Arguments: c.GetArguments(),
		})
	}
	return a
}

// moveFault says why a move cannot be carried out.
func moveFault(m port.Move, at port.MomentKind) error {
	only := func(calls, loop, points, question bool) bool {
		return (calls || len(m.Calls) == 0) && (loop || len(m.Opening) == 0 && m.StepLimit == 0) &&
			(points || len(m.Points) == 0) && (question || len(m.Question) == 0)
	}
	var ok bool
	switch m.Kind {
	case port.MoveCalls:
		ok = only(true, false, false, false) && len(m.Calls) > 0 && len(m.Calls) <= port.MaxMoveCalls &&
			!slices.ContainsFunc(m.Calls, func(c port.HostCall) bool { return !isText(c.Tool) || !json.Valid(c.Arguments) })
	case port.MoveLoop:
		ok = only(false, true, false, false) && at != port.MomentAnswer
	case port.MovePoints:
		ok = only(false, false, true, false) && len(m.Points) > 0 && at == port.MomentAnswer &&
			!slices.ContainsFunc(m.Points, func(p string) bool { return !isText(p) })
	case port.MoveCheck, port.MoveNothingToDo:
		ok = only(false, false, false, false)
	case port.MoveHandOver:
		ok = only(false, false, false, true) && len(m.Question) > 0 && utf8.Valid(m.Question)
	}
	if !ok {
		return errors.New("it is no move of this moment")
	}
	return nil
}

// isText reports whether s can be stored: the journal keeps it as a string of its entry.
func isText(s string) bool { return s != "" && utf8.ValidString(s) }

// lowered is the bound of the steps of the model after a move that names limit, with done steps behind it.
func lowered(bound int, done core.Turn, limit uint32) int {
	if limit == 0 {
		return bound
	}
	if most := int(done) + int(limit); bound == 0 || most < bound {
		return most
	}
	return bound
}

// returnsOf counts the times that the work was given back because points were missed.
func returnsOf(notices []string) (n int) {
	for _, text := range notices {
		if returned([]string{text}) {
			n++
		}
	}
	return n
}
