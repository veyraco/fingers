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
// first replaced piece only, so everything behind it is written to the cache once more.
type PrunePlan struct {
	Edits []compact.PruneEdit
	// FreedTokens is what the context loses: the results less their notes.
	FreedTokens int
	// CacheWriteTokens is what the provider caches again: all pieces from the first replaced
	// one on, with the notes in place.
	CacheWriteTokens int
}

// Plan decides which old tool results to prune (FG26). used is the size of the context and
// window that of the model, in tokens.
//
// There are two stages, at 50% and at 75% of the compaction threshold. Both leave the newest
// pieces and the last two results alone, and both wait until a batch is worth it, because every
// batch breaks the provider's cache from its first edit on. The first stage also waits until
// the batch frees twice what it makes the provider cache again; the second does not, because
// it is there to avoid the compaction.
//
// When something is pruned, the reads are forgotten: the text a note would point at may be gone.
func (s *Saver) Plan(pieces []compact.PieceInfo, used, window int) PrunePlan {
	results := make([]pruneItem, len(pieces))
	for i, p := range pieces {
		results[i] = pruneItem{tokens: p.Tokens, prunable: p.ToolResult, result: p.ToolResult}
	}
	b := s.planBatch(results, used, policy.Threshold(window, s.cfg.CompactAt), s.cfg.KeepRecentTokens)
	if len(b.notes) == 0 {
		return PrunePlan{}
	}
	s.ContextRebuilt()
	plan := PrunePlan{FreedTokens: b.freed, CacheWriteTokens: b.rewritten}
	for _, n := range b.notes {
		plan.Edits = append(plan.Edits, compact.PruneEdit{Index: pieces[n.item].Index, Reference: n.text})
	}
	return plan
}

// pruneItem is one piece of the transcript as pruning sees it.
type pruneItem struct {
	tokens   int
	result   bool // it is a tool result, and counts among the last ones
	prunable bool // it may be replaced
	about    resultFacts
}

// resultFacts is what a note can say about the result it stands for. compact.PieceInfo does not
// carry these facts yet (docs/notes/proposal-FX-20-1.md); a note then names only the size.
type resultFacts struct {
	tool    string
	path    string // what the call was about: one of path, command and pattern
	command string
	pattern string
	lines   int
	images  int
	failed  bool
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
		sum += items[old].tokens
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
	for i := range min(old, last) {
		if !items[i].prunable || items[i].tokens < pruneMinResult {
			continue
		}
		text := items[i].about.note(items[i].tokens, s.cfg.WorkDir)
		if saved := items[i].tokens - s.count(text); saved > 0 {
			b.notes = append(b.notes, pruneNote{i, text, saved})
			b.freed += saved
		}
	}
	if b.freed < max(pruneMinBatch, int(math.Round(pruneMinBatchShare*limit))) {
		return pruneBatch{}
	}
	for _, item := range items[b.notes[0].item:] {
		b.rewritten += item.tokens
	}
	b.rewritten -= b.freed
	if !hard && b.freed < pruneRewriteFactor*b.rewritten {
		return pruneBatch{}
	}
	return b
}

// note returns the note that stands for a pruned result.
func (r *resultFacts) note(tokens int, workDir string) string {
	const most = 80 // characters of a command or a pattern
	subject := ""
	switch {
	case r.path != "":
		subject = " of " + displayPath(r.path, workDir)
	case r.command != "":
		subject = " of `" + shorten(r.command, most) + "`"
	case r.pattern != "":
		subject = " for `" + shorten(r.pattern, most) + "`"
	}
	var size strings.Builder
	if r.lines > 0 {
		size.WriteString(plural(r.lines, "line") + ", ")
	}
	if r.images > 0 {
		size.WriteString(plural(r.images, "image") + ", ")
	}
	tool, kind := r.tool, "result"
	if tool == "" {
		tool = "tool"
	}
	if r.failed {
		kind = "error"
	}
	return fill(textPrunedResult, "tool", tool, "kind", kind, "subject", subject,
		"size", size.String(), "tokens", strconv.Itoa(tokens))
}
