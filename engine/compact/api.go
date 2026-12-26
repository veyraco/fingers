// Package compact shortens the context of a run: the summary that replaces older turns
// (FG26), and the policy that may save tokens before that is needed.
//
// This file is the contract of the policy. The exported names change only through a
// proposal in docs/notes/.
package compact

import (
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// Saver is the token-saving policy of a run (FG26, FG21). There is one value per run,
// used by the run's task only and never shared. SaveNothing is the default.
type Saver interface {
	// ToolResult may replace a result before it is recorded, for example a repeated read
	// of an unchanged file or a long shell output. full names the place where the model can
	// read the unshortened body again, for example a file that "read" opens. It is empty when
	// the model has no way to read it, and then body is not shortened. body is not changed in
	// place.
	ToolResult(call ToolCallInfo, body []byte, full string) (out []byte, changed bool)
	// PlanPrune returns the results to replace by a one-line reference. It leaves the fixed
	// prefix and the last two tool results alone, and counts the cache write it causes. It
	// counts every entry of PieceInfo.Results as one result, and a results piece without
	// entries as one result without a name.
	PlanPrune(pieces []PieceInfo, usedTokens, windowTokens int) []PruneEdit
	// RouteModel may pick another connection for a sub-task. ok is false when the run's
	// own connection stays.
	RouteModel(task SubTask) (c port.ConnectionRef, ok bool)
	// ContextRebuilt says that the context was built again, for example after a compaction:
	// a text that a note points at may be gone.
	ContextRebuilt()
}

// ToolCallInfo describes a tool call whose result has arrived (FG32).
type ToolCallInfo struct {
	Tool   string
	Target string // what the call reads or changes, as its plan names it
	Digest core.Digest
	// ContentHash is the hash of the file or output the result shows. It comes from the
	// details of the tool's answer; the engine reads no file for it. Zero = not given.
	ContentHash [32]byte
	Bytes       int // length of the unshortened result
}

// PieceInfo describes one piece of the transcript (FG19).
type PieceInfo struct {
	Index      int // its place among the pieces, from 0
	Kind       dialect.BlockKind
	Tokens     int // estimated by a core.TokenCounter
	Bytes      int
	ToolResult bool         // PlanPrune reads it only when Results is nil
	Results    []ResultInfo // the results of a results piece, in the order of the calls; nil when they are not known
}

// ResultInfo describes one tool result of a piece (FG26, GR659). At most one of Path, Command and Pattern is set: it is
// what the call was about, taken from its arguments. It is not port.ToolPlan.Target, which names only what a call changes.
type ResultInfo struct {
	Tool                   string
	Path, Command, Pattern string
	Tokens                 int // its part of the tokens of the piece
	Lines, Images          int
	Failed                 bool
	Keep                   bool // must not be replaced, for example because the call changed something
	// Superseded says that a newer result of the run names the same key (port.ToolResult.Replaces). Such a result is
	// replaced at the next pruning, however new or small it is, unless Keep is set.
	Superseded bool
}

// PruneEdit replaces results of one piece by references (FG26). The journal keeps the originals.
type PruneEdit struct {
	Index int
	// References holds one line for every entry of PieceInfo.Results, in its order: what stood there and how to get
	// it again. An empty line keeps that result. For a piece whose Results are nil it holds one line for the whole piece.
	References []string
}

// SubTask names work beside the turns of a run that needs a model of its own (FG26).
type SubTask uint8

// The sub-tasks.
const (
	// SubTaskSummary writes the summary of a compaction.
	SubTaskSummary SubTask = 1
)

// SaveNothing is the Saver that changes nothing (FG26).
type SaveNothing struct{}

// ToolResult keeps the result as it is.
func (SaveNothing) ToolResult(_ ToolCallInfo, body []byte, _ string) ([]byte, bool) {
	return body, false
}

// PlanPrune replaces nothing.
func (SaveNothing) PlanPrune([]PieceInfo, int, int) []PruneEdit { return nil }

// RouteModel keeps the run's connection.
func (SaveNothing) RouteModel(SubTask) (port.ConnectionRef, bool) {
	return port.ConnectionRef{}, false
}

// ContextRebuilt does nothing.
func (SaveNothing) ContextRebuilt() {}

var _ Saver = SaveNothing{}
