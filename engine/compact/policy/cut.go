package policy

import (
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact"
)

// Cut says how a compaction divides a transcript (FG26). The numbers are places in the slice
// of pieces, and Start <= Turn <= Kept:
//
//	pieces[:Start]     the fixed start, and the summary of an earlier compaction. The new
//	                   summary replaces the earlier one and takes it in
//	pieces[Start:Turn] the older turns, which become a summary
//	pieces[Turn:Kept]  the start of the turn that the cut falls into, which gets a summary of
//	                   its own; empty when the cut falls between two turns
//	pieces[Kept:]      what stays word for word
type Cut struct {
	Start, Turn, Kept int
}

// Empty reports whether the cut leaves nothing to summarize.
func (c Cut) Empty() bool { return c.Kept <= c.Start }

// SplitsTurn reports whether the cut falls inside a turn.
func (c Cut) SplitsTurn() bool { return c.Turn < c.Kept }

// CutPoint returns the place of the first piece that stays word for word (FG26), so that about
// keepTokens of the newest pieces stay. It is PlanCut(pieces, keepTokens).Kept.
func CutPoint(pieces []compact.PieceInfo, keepTokens int) int {
	return PlanCut(pieces, keepTokens).Kept
}

// PlanCut finds where a compaction cuts (FG26). It goes back from the newest piece and adds up
// the tokens until they reach keepTokens; the cut is at the first piece from there on that may
// stand at the start. These rules always hold:
//
//   - A cut never falls between an answer and the results of its calls, so no result loses its
//     call. Results that are larger than keepTokens alone therefore keep their answer.
//   - Only what follows the last summary is cut again.
//   - The memory core and system pieces at the start are never summarized: they are the fixed
//     part of the prompt.
//   - When everything fits into keepTokens, nothing is left to summarize.
func PlanCut(pieces []compact.PieceInfo, keepTokens int) Cut {
	from := 0
	for i, p := range pieces {
		if p.Kind == dialect.BlockSummary {
			from = i + 1
		}
	}
	for from < len(pieces) && isFixed(pieces[from].Kind) {
		from++
	}

	kept, last := -1, -1
	for i := from; i < len(pieces); i++ {
		if mayStart(pieces[i].Kind) {
			if kept < 0 {
				kept = i
			}
			last = i
		}
	}
	if kept < 0 { // only results: there is no place to cut
		return Cut{Start: from, Turn: from, Kept: from}
	}

	sum := 0
	for i := len(pieces) - 1; i >= from; i-- {
		if pieces[i].Tokens <= 0 {
			continue
		}
		sum += pieces[i].Tokens
		if sum < keepTokens {
			continue
		}
		kept = last
		for j := i; j < last; j++ {
			if mayStart(pieces[j].Kind) {
				kept = j
				break
			}
		}
		break
	}

	c := Cut{Start: from, Turn: kept, Kept: kept}
	for i := kept; i >= from; i-- {
		if startsTurn(pieces[i].Kind) {
			c.Turn = i
			break
		}
	}
	return c
}

// isFixed reports whether a piece at the start of the transcript is part of the fixed prompt.
func isFixed(k dialect.BlockKind) bool {
	return k == dialect.BlockMemory || k == dialect.BlockSystem
}

// startsTurn reports whether a piece begins a turn: the model answers it.
func startsTurn(k dialect.BlockKind) bool {
	switch k {
	case dialect.BlockOrder, dialect.BlockSteer, dialect.BlockNotice, dialect.BlockUser:
		return true
	}
	return false
}

// mayStart reports whether a piece may be the first one that is kept.
func mayStart(k dialect.BlockKind) bool { return startsTurn(k) || k == dialect.BlockAnswer }
