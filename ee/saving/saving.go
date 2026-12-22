// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

// Package saving saves tokens before a compaction is needed (FG26): it replaces old tool
// results by a note in stages, answers a repeated read of an unchanged file with a note, cuts
// long tool output to its error lines and its end, and picks a cheaper model for a sub-task.
//
// It implements compact.Saver. Nothing here reads a file, a clock or the network: the hash of
// a file comes with the result of the tool host, and what is cut out stays where the caller
// keeps the full output. The package holds no state of its own; what a run remembers is in its
// Saver.
package saving

import (
	"regexp"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/policy"
	"github.com/veyraco/fingers/port"
)

// The names of the tools whose results are treated in a way of their own.
const (
	toolRead  = "read"
	toolWrite = "write"
	toolEdit  = "edit"
)

// Config is what the Saver of one run needs to know (FG26, FG21).
type Config struct {
	// Counter and Model estimate tokens. Without a counter the Saver uses one that has
	// learned nothing yet.
	Counter core.TokenCounter
	Model   string
	// CompactAt is the compaction threshold of the model record; 0 = none (GR617). The stages
	// of pruning are parts of the threshold that follows from it.
	CompactAt int
	// KeepRecentTokens is what a compaction keeps; 0 = policy.KeepRecentTokens.
	KeepRecentTokens int
	// WorkDir is the working directory of the tools. A note shows a path below it without it.
	WorkDir string
	// Current is the run's own model and Candidates are the others a sub-task may run on.
	// Without candidates every sub-task stays on the run's model.
	Current    Model
	Candidates []Model
}

// Saver saves tokens for one run (FG26). Like every compact.Saver it is used by the task of
// that run only: it has no lock.
type Saver struct {
	cfg    Config
	reads  map[readKey]readEntry
	errors *regexp.Regexp // compiled for the first long output
}

var _ compact.Saver = (*Saver)(nil)

// New returns the Saver of one run (FG26). It is a *Saver, whose further methods a caller can
// reach by a type assertion.
func New(cfg Config) compact.Saver {
	if cfg.Counter == nil {
		cfg.Counter = new(core.LearnedCounter)
	}
	if cfg.KeepRecentTokens <= 0 {
		cfg.KeepRecentTokens = policy.KeepRecentTokens
	}
	return &Saver{cfg: cfg, reads: make(map[readKey]readEntry)}
}

// ToolResult replaces the result of a call where that saves tokens: a repeated read by a note,
// and a long output of any other tool by its error lines and its end. The text of a read is
// never cut, because the model asked for exactly that text. full names the place of the
// unshortened body; without one nothing is cut, because the model could not get it back.
func (s *Saver) ToolResult(call compact.ToolCallInfo, body []byte, full string) ([]byte, bool) {
	switch call.Tool {
	case toolRead:
		return s.read(call, body)
	case toolWrite, toolEdit:
		s.forget(call.Target)
	}
	return s.trim(body, full)
}

// PlanPrune returns the pieces to replace by a note; Plan gives the same with its cost.
func (s *Saver) PlanPrune(pieces []compact.PieceInfo, usedTokens, windowTokens int) []compact.PruneEdit {
	return s.Plan(pieces, usedTokens, windowTokens).Edits
}

// RouteModel picks the model of a sub-task: the cheapest one that has the run's window, so that
// it can read whatever the run's own model could. ok is false when none is cheaper, or when the
// window of the run's own model is not known.
func (s *Saver) RouteModel(task compact.SubTask) (port.ConnectionRef, bool) {
	if task != compact.SubTaskSummary || s.cfg.Current.Window <= 0 {
		return port.ConnectionRef{}, false
	}
	m, ok := Route(RouteRequest{
		Class:            ClassSummary,
		Current:          s.cfg.Current,
		Candidates:       s.cfg.Candidates,
		MinContextTokens: s.cfg.Current.Window,
		MinOutputTokens:  min(s.cfg.Current.MaxOutput, summaryOutputTokens),
	})
	return m.Ref, ok
}

// ContextRebuilt forgets every read. The caller calls it after a compaction, and whenever else
// earlier results have left the context: a note may point only at a text the model still has.
func (s *Saver) ContextRebuilt() { clear(s.reads) }

// count estimates the tokens of a text.
func (s *Saver) count(text string) int { return s.cfg.Counter.Count(s.cfg.Model, []byte(text)) }
