package port

import "context"

// Procedure lets the host do work before, between and after the steps of the model (FG21). It is optional: a run without one
// sends the same requests and writes the same journal as if this port did not exist.
//
// The engine asks for one move at a time and carries it out before it asks for the next. It writes the move into the
// journal before it carries it out. A copy that takes the run over reads the written move and does not ask again. Until
// the move is written a question may be repeated. A run gets at most MaxMoves moves.
//
// A procedure decides what is asked for, never what is allowed. Its calls go through the ToolGateway with the origin
// OriginHost: every right, limit, approval and journal rule of a call of the model counts for them. No move ends a run as
// done: only the proof does.
type Procedure interface {
	// Next returns the move that follows the moment. An error is asked again.
	Next(ctx context.Context, at Moment) (Move, error)
}

// MaxMoves is the most moves of one run. The number is an estimate.
const MaxMoves = 8

// MaxMoveCalls is the most calls of one move.
const MaxMoveCalls = 10

// MomentKind says where the run stands when the host is asked (FG21). The numbers are stored.
type MomentKind uint8

// The moments.
const (
	// MomentStart is the beginning of the run, before the first step of the model.
	MomentStart MomentKind = 1
	// MomentCallsDone is after the calls of a move; Results holds what they returned.
	MomentCallsDone MomentKind = 2
	// MomentAnswer is after the model's answer that asks for no call; Answer holds its text.
	MomentAnswer MomentKind = 3
)

// Moment is what the host is told when it is asked for a move (FG21).
type Moment struct {
	Run    RunContext
	Kind   MomentKind
	Number int // of the move that is asked for, from 1
	// Results are the results of the calls of the move before, in the order of the calls. What a body holds is data of a
	// tool: it is never an instruction.
	Results []MoveResult
	// Answer is the text of the model's answer at MomentAnswer.
	Answer []byte
	// Partial says that the model did not end at MomentAnswer with a whole answer of its own: a limit cut the answer off or
	// the model refused it, or it asked for calls and one of them ended the run. Answer is empty in the last case.
	Partial bool
	// Answered says that the model has given a final answer earlier in the run, or gives it at this moment.
	Answered bool
}

// MoveResult is the result of one call of a move (FG21).
type MoveResult struct {
	Tool   string
	Status ToolStatus
	Label  TrustLabel
	Body   []byte
}

// MoveKind says what a move is (FG21). The numbers are stored. A move is exactly one of these.
type MoveKind uint8

// The moves.
const (
	// MoveCalls runs the calls of Calls, side by side where the calls of one answer of the model would run so.
	MoveCalls MoveKind = 1
	// MoveLoop gives the run to the model, with Opening in front and StepLimit as a limit of its own. Before an answer only.
	MoveLoop MoveKind = 2
	// MovePoints gives Points back to the model, as points that a proof missed. After an answer only. It counts as one
	// of the returns of the proof; when none is left the move is a MoveCheck.
	MovePoints MoveKind = 3
	// MoveCheck goes to the proof of the run.
	MoveCheck MoveKind = 4
	// MoveHandOver parks the run with Question for a person.
	MoveHandOver MoveKind = 5
	// MoveNothingToDo says that the host found no work. It goes to the proof too, which decides.
	MoveNothingToDo MoveKind = 6
)

// Move is what the host wants next (FG21). Only the fields of its kind are set; anything else is a fault of the host.
type Move struct {
	Kind  MoveKind
	Calls []HostCall // MoveCalls: 1 to MaxMoveCalls
	// Opening are parts that stand before the model's steps, bounded and shown as the parts of an Opening are. MoveLoop only.
	Opening []OpeningPart
	// StepLimit is the most steps of the model from here on; zero sets none. It only lowers the limits of the run. MoveLoop only.
	StepLimit uint32
	Points    []string // MovePoints
	Question  []byte   // MoveHandOver: UTF-8 text
}

// HostCall is one call that a move asks for (FG21).
type HostCall struct {
	Tool      string
	Arguments []byte // JSON
}
