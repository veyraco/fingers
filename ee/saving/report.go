// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

package saving

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
)

// CompactionPreview describes a compaction before it runs (FG26). All numbers are estimated
// tokens.
type CompactionPreview struct {
	TokensBefore     int  // the whole context
	SummarizedTokens int  // what the summary replaces, without the earlier summary
	PreviousSummary  int  // the earlier summary, its file lists included
	FileLists        int  // the lists of files behind the summary
	SplitsTurn       bool // two summaries are written
	MaxOutput        int  // the most the call may write; 0 = no limit
}

// ExpectedSummary returns the size of the summary that the compaction should write: 4% of what
// it replaces, 300 tokens at least. An update of an earlier summary keeps about its size.
func (p CompactionPreview) ExpectedSummary() int {
	base := max(300, int(math.Round(0.04*float64(p.SummarizedTokens))))
	if p.MaxOutput > 0 {
		base = min(base, p.MaxOutput)
	}
	written := max(base, p.PreviousSummary-p.FileLists)
	if p.SplitsTurn {
		written += (base + 1) / 2
	}
	return written + p.FileLists
}

// ExpectedSaving returns how many tokens the compaction should save, never less than 0.
func (p CompactionPreview) ExpectedSaving() int {
	return max(0, p.SummarizedTokens+p.PreviousSummary-p.ExpectedSummary())
}

// Line returns the line that tells a person what the compaction should save.
func (p CompactionPreview) Line() string {
	saving := p.ExpectedSaving()
	return fmt.Sprintf("Token saving: this compaction should save about %s tokens (%s → about %s).",
		grouped(saving), grouped(p.TokensBefore), grouped(max(0, p.TokensBefore-saving)))
}

// CompactionLine returns the line that tells a person what a compaction saved. estimate is the
// ExpectedSaving of its preview, or below 0 when there was none.
func CompactionLine(tokensBefore, tokensAfter, estimate int) string {
	line := fmt.Sprintf("Token saving: compaction saved %s tokens (%s → %s)",
		grouped(tokensBefore-tokensAfter), grouped(tokensBefore), grouped(tokensAfter))
	if estimate < 0 {
		return line + "."
	}
	return line + "; the estimate was " + grouped(estimate) + "."
}

// RouteOutcome is what a sub-task cost on the model Route picked, and what it would have cost
// on the run's own (FG26). Both are counted elsewhere and only shown here.
type RouteOutcome struct {
	Class      TaskClass
	From, To   string // the names of the run's model and of the pick
	Cost       float64
	OnOwnModel float64 // the cost on the run's own model
}

// Saving returns what routing saved, never less than 0.
func (o RouteOutcome) Saving() float64 {
	if saved := o.OnOwnModel - o.Cost; saved > 0 && !math.IsInf(saved, 0) {
		return saved
	}
	return 0
}

// Line returns the line that tells a person where the sub-task ran.
func (o RouteOutcome) Line() string {
	task := "the sub-task"
	switch o.Class {
	case ClassSummary:
		task = "the compaction summary"
	case ClassSearch:
		task = "the search sub-task"
	case ClassReview:
		task = "the review sub-task"
	}
	return fmt.Sprintf("Token saving: %s ran on %s instead of %s (%s instead of %s).",
		task, o.To, o.From, dollars(o.Cost), dollars(o.OnOwnModel))
}

// dollars writes an amount with two digits, or with four when it is below a cent. Halves are
// rounded up, as the old code does.
func dollars(amount float64) string {
	digits := 2
	if amount > 0 && amount < 0.01 {
		digits = 4
	}
	exact := new(big.Rat).SetFloat64(amount)
	if exact == nil { // not a number, or infinite
		return "$?"
	}
	return "$" + exact.FloatString(digits)
}

// grouped writes a number with a comma after every three digits.
func grouped(n int) string {
	digits := strconv.Itoa(n)
	from := 0
	if n < 0 {
		from = 1
	}
	for i := len(digits) - 3; i > from; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}
