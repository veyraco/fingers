package policy

import (
	"errors"
	"slices"
	"strings"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
)

// noHistory stands where the summary of the older turns would stand when a turn is split and
// there are none. The corpus fixes it (conformance/context/summaries.json); it has no file in
// conformance/texts yet (docs/notes/proposal-FX-20-1.md).
const noHistory = "No prior history."

// SummaryInput is what a compaction summarizes (FG26).
type SummaryInput struct {
	History []dialect.Block // the older turns: pieces[Start:Turn] of the Cut
	Turn    []dialect.Block // the start of a split turn: pieces[Turn:Kept]
	// Previous is the summary of the last compaction, as MergeSummary returned it: without the
	// frame it stands in for the model, and without the facts the engine adds. Empty = none.
	Previous string
	// Focus is what a person asked the summary to look at. Empty = nothing.
	Focus string
}

// SummaryPart names one of the two calls a compaction may need (FG26).
type SummaryPart uint8

// The parts of a summary.
const (
	// SummaryHistory is the summary of the older turns.
	SummaryHistory SummaryPart = 1
	// SummaryTurn is the summary of the start of the turn that the cut falls into.
	SummaryTurn SummaryPart = 2
)

// SummaryCall is one model call of a compaction (FG26): a system text and one user message. The
// caller sends it without tools and without cache marks, because nobody asks the same again.
type SummaryCall struct {
	Part   SummaryPart
	System string
	Prompt string
}

// SummaryRequest returns the model calls that write the summary, in the order in which they are
// made (FG26): none when there is nothing to summarize, one in the usual case, two when the cut
// falls inside a turn that has older turns before it. The texts come from
// conformance/texts/compaction/.
//
// The conversation goes into the prompt as text, so that the model does not go on with it.
// Reasoning and images are left out, and a long tool result is cut.
func SummaryRequest(in SummaryInput) []SummaryCall {
	var calls []SummaryCall
	call := func(part SummaryPart, prompt string) {
		calls = append(calls, SummaryCall{Part: part, System: texts.Get("compaction/system.txt"), Prompt: prompt})
	}
	if hasHistory(in.History) {
		call(SummaryHistory, historyPrompt(in))
	}
	if hasHistory(in.Turn) {
		call(SummaryTurn, turnPrompt(in))
	}
	return calls
}

// hasHistory reports whether the blocks hold anything of a conversation.
func hasHistory(blocks []dialect.Block) bool {
	return slices.ContainsFunc(blocks, func(b dialect.Block) bool {
		return mayStart(b.Kind) || b.Kind == dialect.BlockResults
	})
}

func historyPrompt(in SummaryInput) string {
	prompt := fill("compaction/conversation_frame.txt", "conversation", conversationText(in.History))
	task := texts.Get("compaction/summarize.txt")
	if in.Previous != "" {
		prompt += fill("compaction/previous_summary_frame.txt", "previous_summary", in.Previous)
		task = fill("compaction/update.txt", "update_instructions", texts.Get("compaction/update_instructions.txt"))
	}
	if in.Focus != "" {
		task = fill("compaction/focus.txt", "prompt", task, "focus", in.Focus)
	}
	return prompt + task
}

func turnPrompt(in SummaryInput) string {
	prompt := fill("compaction/turn_prefix_frame.txt",
		"conversation", conversationText(in.Turn),
		"turn_prefix_prompt", texts.Get("compaction/turn_prefix.txt"))
	if in.Focus != "" {
		prompt = fill("compaction/turn_prefix_focus.txt", "prompt", prompt, "focus", in.Focus)
	}
	return prompt
}

// fill returns a text of conformance/texts with its placeholders filled: pairs is name, value,
// name, value. Each placeholder is filled once and a value is never read again, so a value that
// holds "{{" stays as it is.
func fill(name string, pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		pairs[i] = "{{" + pairs[i] + "}}"
	}
	return strings.NewReplacer(pairs...).Replace(texts.Get(name))
}

// SummaryAnswer is what the model answered to a SummaryCall (FG26, FG31).
type SummaryAnswer struct {
	Stop  dialect.StopReason
	Parts []dialect.AnswerPart
	// Problem says what went wrong, when the call failed. It is shown to people, not to a model.
	Problem string
}

// Text returns the text of the answer to the call of this part, or an error when the answer may
// not become a summary (FG26): the call failed or was stopped, the answer was cut short, it
// calls a tool, or it holds no text. What the summary replaces is gone for the model, so half a
// summary, or none, must never stand in for it.
func (p SummaryPart) Text(a SummaryAnswer) (string, error) {
	label := "Summarization"
	if p == SummaryTurn {
		label = "Turn prefix summarization"
	}
	calls := false
	var text []string
	for i := range a.Parts {
		switch a.Parts[i].Kind {
		case dialect.AnswerToolCall:
			calls = true
		case dialect.AnswerText:
			text = append(text, string(a.Parts[i].Text))
		}
	}
	summary := strings.Join(text, "\n")
	switch {
	case a.Stop == dialect.StopMaxOutput || a.Stop == dialect.StopWindow:
		return "", errors.New(label + " failed: generation hit the token cap and the summary is incomplete")
	case a.Stop != dialect.StopEnd && a.Stop != dialect.StopToolCalls:
		problem := a.Problem
		if problem == "" {
			problem = "Unknown error"
		}
		return "", errors.New(label + " failed: " + problem)
	case calls || a.Stop == dialect.StopToolCalls:
		return "", errors.New(label + " attempted to call a tool")
	case strings.TrimSpace(summary) == "":
		return "", errors.New(label + " failed: the answer holds no text")
	}
	return summary, nil
}

// MergeSummary returns the summary that is stored (FG26): the answers of the calls that
// SummaryRequest made, with the lists of files behind them. History is empty when there was no
// call for it; the previous summary then stands in for it. Turn is empty when no turn was split.
func MergeSummary(in SummaryInput, history, turn string, files Files) string {
	summary := history
	if hasHistory(in.Turn) {
		if summary == "" {
			summary = in.Previous
		}
		if summary == "" {
			summary = noHistory
		}
		summary = fill("compaction/split_turn_summary.txt", "history_summary", summary, "turn_prefix_summary", turn)
	}
	return summary + files.text()
}

// Files are the files that a summarized part of a conversation read and changed (FG26). They
// come from the calls, not from the model, so a summary cannot lose one.
type Files struct {
	Read     []string // read and not changed, sorted
	Modified []string // written or edited, sorted
}

// TouchedFiles returns the files of the calls in the given blocks, together with those of the
// compaction before. A file that was read and changed counts as changed.
func TouchedFiles(before Files, blocks ...[]dialect.Block) Files {
	read, modified := slices.Clone(before.Read), slices.Clone(before.Modified)
	for _, list := range blocks {
		for i := range list {
			for j := range list[i].Parts {
				p := &list[i].Parts[j]
				if p.Kind != dialect.AnswerToolCall {
					continue
				}
				switch p.Tool {
				case "read":
					read = appendPath(read, p.Arguments)
				case "write", "edit":
					modified = appendPath(modified, p.Arguments)
				}
			}
		}
	}
	slices.Sort(modified)
	modified = slices.Compact(modified)
	read = slices.DeleteFunc(read, func(path string) bool {
		_, changed := slices.BinarySearch(modified, path)
		return changed
	})
	slices.Sort(read)
	return Files{Read: slices.Compact(read), Modified: modified}
}

// appendPath appends the argument "path" of a call, when it is a text.
func appendPath(paths []string, arguments []byte) []string {
	v, ok := parseJSON(arguments)
	if !ok || !v.isObject() {
		return paths
	}
	for _, m := range v.members {
		if m.name == "path" && len(m.value.token) > 2 && m.value.token[0] == '"' {
			paths = append(paths, string(unquote(m.value.token)))
		}
	}
	return paths
}

// text returns the lists as they stand behind a summary, or nothing when both are empty.
func (f Files) text() string {
	var sections []string
	if len(f.Read) > 0 {
		sections = append(sections, fill("compaction/read_files.txt", "files", strings.Join(f.Read, "\n")))
	}
	if len(f.Modified) > 0 {
		sections = append(sections, fill("compaction/modified_files.txt", "files", strings.Join(f.Modified, "\n")))
	}
	if len(sections) == 0 {
		return ""
	}
	return fill("compaction/file_lists_frame.txt", "sections", strings.Join(sections, "\n\n"))
}
