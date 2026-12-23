// Package facts writes what code adds to the summary of a compaction (FG26, GR658): the files, the plan, the open points of
// the definition of done and the changes the run made. The model that wrote the summary has no part in it, so a summary
// cannot lose one of them.
//
// There is one function for all readers. A run, a run that another copy took over and the export of a journal
// (session.FromJournal) make the text from the same journal entry, so all of them say the same.
package facts

import (
	_ "embed" // for the texts
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/compact/policy"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

const (
	// maxChanges is how many lines of changes the model gets, the newest ones. The journal entry has all.
	maxChanges = 200
	// maxTarget is the longest name of what a change changed, in characters.
	maxTarget = 200
)

// The texts. Their place is conformance/texts/engine, see docs/built/FX-27.md.
var (
	//go:embed texts/plan.txt
	textPlan string
	//go:embed texts/open_points.txt
	textOpenPoints string
	//go:embed texts/changes_made.txt
	textChangesMade string
	//go:embed texts/change_unknown.txt
	textChangeUnknown string
	//go:embed texts/change_times.txt
	textChangeTimes string
	//go:embed texts/changes_left_out.txt
	textChangesLeftOut string
)

// Block returns the text of the block that stands for the older turns: Summary in the frame that tells the model what it is.
func Block(m *journalv1.Compacted) []byte {
	return slices.Concat([]byte(texts.Get("compaction/summary_prefix.txt")), Summary(m), []byte(texts.Get("compaction/summary_suffix.txt")))
}

// Summary returns the summary of an entry with the facts behind it. Without facts it is the summary byte for byte.
func Summary(m *journalv1.Compacted) []byte {
	out := policy.MergeSummary(policy.SummaryInput{}, string(m.GetSummary()), "", SplitFiles(m.GetFiles()))
	for _, section := range []string{plan(m), openPoints(m), changes(m)} {
		if section != "" {
			out += "\n\n" + section
		}
	}
	return []byte(out)
}

func plan(m *journalv1.Compacted) string {
	text := strings.TrimSpace(string(m.GetPlan()))
	if text == "" {
		return ""
	}
	return fill(textPlan, "plan", text)
}

func openPoints(m *journalv1.Compacted) string {
	var lines []string
	for _, p := range m.GetOpenPoints() {
		if p = oneLine(p); p != "" {
			lines = append(lines, "- "+p)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return fill(textOpenPoints, "points", strings.Join(lines, "\n"))
}

// changes lists what was changed. Changes with the same tool, target and state share a line, at the place of the last one.
func changes(m *journalv1.Compacted) string {
	type change struct {
		tool, target string
		unknown      bool
	}
	times := map[change]int{}
	var order []change // newest first
	all := m.GetChanges()
	for i := len(all) - 1; i >= 0; i-- {
		c := change{oneLine(all[i].GetTool()), shorten(oneLine(all[i].GetTarget())), false}
		switch core.ChangeState(all[i].GetState()) {
		case core.ChangeDone:
		case core.ChangeUnknown:
			c.unknown = true
		default:
			continue
		}
		if times[c]++; times[c] == 1 {
			order = append(order, c)
		}
	}
	if len(order) == 0 {
		return ""
	}
	var lines []string
	if left := len(order) - maxChanges; left > 0 {
		order = order[:maxChanges]
		lines = append(lines, fill(textChangesLeftOut, "count", strconv.Itoa(left)))
	}
	slices.Reverse(order)
	for _, c := range order {
		line := strings.TrimSpace("- " + c.tool + " " + c.target)
		if n := times[c]; n > 1 && !c.unknown {
			line += fill(textChangeTimes, "count", strconv.Itoa(n))
		}
		if c.unknown {
			line += textChangeUnknown
		}
		lines = append(lines, line)
	}
	return fill(textChangesMade, "changes", strings.Join(lines, "\n"))
}

// How an entry of Compacted.files says what happened to the file.
const (
	fileRead    = "read "
	fileChanged = "changed "
)

// JoinFiles returns the files as the journal entry lists them: "read <path>" or "changed <path>".
func JoinFiles(f policy.Files) []string {
	out := make([]string, 0, len(f.Read)+len(f.Modified))
	for _, path := range f.Read {
		out = append(out, fileRead+path)
	}
	for _, path := range f.Modified {
		out = append(out, fileChanged+path)
	}
	return out
}

// SplitFiles is the way back from JoinFiles. An entry without one of the two words is a path that was read.
func SplitFiles(list []string) (f policy.Files) {
	for _, entry := range list {
		if path, ok := strings.CutPrefix(entry, fileChanged); ok {
			f.Modified = append(f.Modified, path)
			continue
		}
		f.Read = append(f.Read, strings.TrimPrefix(entry, fileRead))
	}
	return f
}

// fill puts a value into a text. The value is not read again, so one that holds "{{" stays as it is.
func fill(text, name, value string) string { return strings.Replace(text, "{{"+name+"}}", value, 1) }

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

func shorten(text string) string {
	if utf8.RuneCountInString(text) <= maxTarget {
		return text
	}
	return string([]rune(text)[:maxTarget-1]) + "…"
}
