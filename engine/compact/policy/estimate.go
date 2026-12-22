package policy

import (
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/port"
)

// Estimate returns the estimated tokens of a finished piece (FG21): what the counter says of
// its bytes. It is right for a piece of text. A piece that holds an image as text would count
// far too much; EstimateBlock is the function for blocks with images.
func Estimate(c core.TokenCounter, model string, piece []byte) int {
	return c.Count(model, piece)
}

// EstimateBlock returns the estimated tokens of a block (FG21): all its text, counted as one
// text, and imageTokens for each image. What counts as text: the text and the reasoning of an
// answer, the name and the arguments of a call, the text of a result, the sections and the
// tools of a system block. Ids, signatures and the frame a family writes do not count; the
// reported usage corrects for them (Calibrate).
func EstimateBlock(c core.TokenCounter, model string, b *dialect.Block, imageTokens int) int {
	var t tally
	t.add(b.Text)
	t.content(b.Content)
	for i := range b.Parts {
		p := &b.Parts[i]
		if p.Kind == dialect.AnswerToolCall {
			t.add([]byte(p.Tool))
			t.add(argumentsText(p.Arguments))
			continue
		}
		t.add(p.Text)
	}
	for i := range b.Results {
		t.add(b.Results[i].Body)
		t.content(b.Results[i].Content)
	}
	for _, s := range b.System.Sections {
		t.add(s.Text)
	}
	if len(b.System.ToolsAdded) > 0 {
		t.add(toolsText(b.System.ToolsAdded))
	}
	return c.Count(model, t.text) + t.images*imageTokens
}

// tally joins the text of a block and counts its images.
type tally struct {
	text   []byte
	images int
}

// add appends text. The first text is taken as it is, because most blocks hold only one; its
// capacity is cut, so that a second one never writes behind it.
func (t *tally) add(text []byte) {
	if len(t.text) == 0 {
		t.text = text[:len(text):len(text)]
		return
	}
	t.text = append(t.text, text...)
}

func (t *tally) content(parts []dialect.ContentPart) {
	for i := range parts {
		if parts[i].Kind == dialect.ContentImage {
			t.images++
			continue
		}
		t.add(parts[i].Text)
	}
}

// argumentsText returns the arguments of a call without the white space around their values.
// What is no JSON counts as the model wrote it.
func argumentsText(raw []byte) []byte {
	if v, ok := parseJSON(raw); ok {
		return v.appendTo(nil)
	}
	return raw
}

// toolsText returns the definitions of tools as JSON.
func toolsText(tools []dialect.ToolDef) []byte {
	out := []byte{'['}
	for i := range tools {
		if i > 0 {
			out = append(out, ',')
		}
		out = dialect.AppendJSONString(append(out, `{"name":`...), tools[i].Name)
		out = dialect.AppendJSONString(append(out, `,"description":`...), tools[i].Description)
		if len(tools[i].Schema) > 0 {
			out = append(append(out, `,"parameters":`...), argumentsText(tools[i].Schema)...)
		}
		out = append(out, '}')
	}
	return append(out, ']')
}

// Report is the usage of the model step that wrote one answer (FG21).
type Report struct {
	Piece int // the place of the answer among the pieces
	Usage port.Usage
}

// ContextTokens returns the size of the context (FG21): the newest usage a provider reported,
// output included, and the estimates of the pieces after that answer. Without a report every
// piece counts with its estimate.
//
// A report that says nothing, one that the last hop estimated itself, and one whose piece is
// not there are passed over. The caller leaves out the reports from before the last compaction
// and the last pruning: they count text that is gone.
func ContextTokens(pieces []compact.PieceInfo, reports []Report) int {
	sum, from := 0, 0
	for i := len(reports) - 1; i >= 0; i-- {
		u, piece := reports[i].Usage, reports[i].Piece
		counted := promptTokens(u) + bounded(u.Output)
		if counted > 0 && !u.Estimated && piece >= 0 && piece < len(pieces) {
			sum, from = counted, piece+1
			break
		}
	}
	for _, p := range pieces[from:] {
		sum += p.Tokens
	}
	return sum
}

// The bounds of Calibrate. They are the ones a core.LearnedCounter keeps its factor in, seen
// from the 4 bytes per token that it starts with.
const (
	minCalibration = 0.5
	maxCalibration = 4
)

// Calibrate compares what the provider counted for a request with what was estimated for it
// (FG21) and returns the factor for later estimates: above 1 when the estimate was too low.
// The factor stays between 0.5 and 4, so that one odd report cannot stop or force a
// compaction. It is 1 when there is nothing to compare.
//
// Reported is the usage of the step, whose input, cached or not, is the request; estimated is
// the estimate of that same request, its fixed prefix included.
func Calibrate(reported port.Usage, estimated int) float64 {
	prompt := promptTokens(reported)
	if reported.Estimated || prompt == 0 || estimated <= 0 {
		return 1
	}
	return min(max(float64(prompt)/float64(estimated), minCalibration), maxCalibration)
}

// promptTokens returns the size of the request that a usage counted.
func promptTokens(u port.Usage) int {
	return bounded(u.Input) + bounded(u.CachedInput) + bounded(u.CacheWrite)
}

// bounded returns n as an int, at most 2^40: far above any window, and far from an overflow
// when a provider sends nonsense.
func bounded(n uint64) int { return int(min(n, 1<<40)) }
