// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

package saving

import (
	"math"
	"strconv"
	"strings"

	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/engine/compact/policy"
)

const (
	// pruneFrom and pruneHardFrom are the parts of the compaction threshold at which the two
	// stages of pruning start.
	pruneFrom     = 0.5
	pruneHardFrom = 0.75
	// pruneKeepShare is the largest part of the threshold that counts as recent. The second
	// stage keeps half of what the first keeps.
	pruneKeepShare = 0.4
	// pruneKeepResults is how many of the newest tool results are never pruned.
	pruneKeepResults = 2
	// pruneMinResult is the smallest result, in tokens, that is worth a note.
	pruneMinResult = 200
	// pruneRewriteFactor is how many times the tokens that must be cached again a batch of the
	// first stage has to free. With a cache write at about 1.25 and a cache read at 0.1 of the
	// price of an input token, the batch then pays for itself within about six requests.
	pruneRewriteFactor = 2
	// pruneMinBatch and pruneMinBatchShare bound the smallest batch, in tokens and as a part of
	// the threshold.
	pruneMinBatch      = 1000
	pruneMinBatchShare = 0.05
)

// PrunePlan is a batch of prunings with its price (FG26). The provider's cache holds up to the
// first replaced result only, so everything behind it is written to the cache once more.
type PrunePlan struct {
	Edits []compact.PruneEdit
	// FreedTokens is what the context loses: the results less their notes.
	FreedTokens int
	// CacheWriteTokens is what the provider caches again: everything from the first replaced
	// result on, with the notes in place.
	CacheWriteTokens int
}

// Plan decides which old tool results to prune (FG26). used is the size of the context and
// window that of the model, in tokens.
//
// There are two stages, at 50% and at 75% of the compaction threshold. Both leave the newest
// tokens and the last two results alone, and both wait until a batch is worth it, because every
// batch breaks the provider's cache from its first edit on. A result that a newer one has
// replaced (compact.ResultInfo.Superseded) is part of every batch, however new or small it is:
// it never waits for its age, and it is replaced only when a batch is worth it. The first stage also waits until
// the batch frees twice what it makes the provider cache again; the second does not, because
// it is there to avoid the compaction.
//
// When something is pruned, the reads are forgotten: the text a note would point at may be gone.
func (s *Saver) Plan(pieces []compact.PieceInfo, used, window int) PrunePlan {
	items := pruneItems(pieces)
	b := s.planBatch(items, used, policy.Threshold(window, s.cfg.CompactAt), s.cfg.KeepRecentTokens)
	if len(b.notes) == 0 {
		return PrunePlan{}
	}
	s.ContextRebuilt()
	plan := PrunePlan{FreedTokens: b.freed, CacheWriteTokens: b.rewritten}
	last := -1 // the piece of the edit before
	for _, n := range b.notes {
		item := items[n.item]
		piece := pieces[item.piece]
		if item.piece != last {
			last = item.piece
			plan.Edits = append(plan.Edits, compact.PruneEdit{
				Index: piece.Index, References: make([]string, max(1, len(piece.Results))),
			})
		}
		plan.Edits[len(plan.Edits)-1].References[item.place] = n.text
	}
	return plan
}

// pruneItem is a part of the transcript as pruning sees it: one tool result, or a piece that is
// none. Its Keep is set for everything that may not be replaced.
type pruneItem struct {
	compact.ResultInfo
	result       bool // it is a tool result, and counts among the last ones
	piece, place int  // the piece it stands in, and its place among the results of that piece
}

// pruneItems takes the pieces apart into their results. Tokens of a piece that none of its
// results accounts for stay in front of them.
func pruneItems(pieces []compact.PieceInfo) []pruneItem {
	items := make([]pruneItem, 0, len(pieces))
	for i, p := range pieces {
		if p.Results == nil {
			items = append(items, pruneItem{compact.ResultInfo{Tokens: p.Tokens, Keep: !p.ToolResult}, p.ToolResult, i, 0})
			continue
		}
		rest := p.Tokens
		for _, r := range p.Results {
			rest -= r.Tokens
		}
		if rest > 0 {
			items = append(items, pruneItem{compact.ResultInfo{Tokens: rest, Keep: true}, false, i, 0})
		}
		for j, r := range p.Results {
			items = append(items, pruneItem{r, true, i, j})
		}
	}
	return items
}

// pruneBatch is the prunings of one time.
type pruneBatch struct {
	notes            []pruneNote
	freed, rewritten int
}

// pruneNote replaces one item.
type pruneNote struct {
	item  int
	text  string
	saved int
}

// planBatch is Plan for a given threshold.
func (s *Saver) planBatch(items []pruneItem, used, threshold, keepRecent int) pruneBatch {
	limit := float64(threshold)
	if threshold <= 0 || float64(used) < pruneFrom*limit {
		return pruneBatch{}
	}
	recent := min(float64(keepRecent), pruneKeepShare*limit)
	hard := float64(used) >= pruneHardFrom*limit
	if hard {
		recent /= 2
	}
	keep := int(recent)

	// Back from the newest item: old is where the recent ones begin.
	old, sum := len(items), 0
	for old > 0 && sum < keep {
		old--
		sum += items[old].Tokens
	}
	// The last results stay as well, also where they stand further back.
	last, seen := len(items), 0
	for last > 0 && seen < pruneKeepResults {
		last--
		if items[last].result {
			seen++
		}
	}

	var b pruneBatch
	older := min(old, last)
	for i := range items {
		if items[i].Keep || !items[i].Superseded && (i >= older || items[i].Tokens < pruneMinResult) {
			continue
		}
		text := noteOf(&items[i].ResultInfo, s.cfg.WorkDir)
		if saved := items[i].Tokens - s.count(text); saved > 0 {
			b.notes = append(b.notes, pruneNote{i, text, saved})
			b.freed += saved
		}
	}
	if b.freed < max(pruneMinBatch, int(math.Round(pruneMinBatchShare*limit))) {
		return pruneBatch{}
	}
	for _, item := range items[b.notes[0].item:] {
		b.rewritten += item.Tokens
	}
	b.rewritten -= b.freed
	if !hard && b.freed < pruneRewriteFactor*b.rewritten {
		return pruneBatch{}
	}
	return b
}

// noteOf returns the note that stands for a pruned result.
func noteOf(r *compact.ResultInfo, workDir string) string {
	const most = 80 // characters of a command or a pattern
	subject := ""
	switch {
	case r.Path != "":
		subject = " of " + displayPath(r.Path, workDir)
	case r.Command != "":
		subject = " of `" + shorten(r.Command, most) + "`"
	case r.Pattern != "":
		subject = " for `" + shorten(r.Pattern, most) + "`"
	}
	var size strings.Builder
	if r.Lines > 0 {
		size.WriteString(plural(r.Lines, "line") + ", ")
	}
	if r.Images > 0 {
		size.WriteString(plural(r.Images, "image") + ", ")
	}
	tool, kind := r.Tool, "result"
	if tool == "" {
		tool = "tool"
	}
	if r.Failed {
		kind = "error"
	}
	if r.Superseded {
		return fill(textSupersededResult, "tool", tool, "kind", kind, "tokens", strconv.Itoa(r.Tokens))
	}
	return fill(textPrunedResult, "tool", tool, "kind", kind, "subject", subject,
		"size", size.String(), "tokens", strconv.Itoa(r.Tokens))
}
