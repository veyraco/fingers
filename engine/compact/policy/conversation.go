package policy

import (
	"strconv"
	"strings"

	"github.com/veyraco/fingers/dialect"
)

// resultUnits is the most of one tool result that goes into the text to summarize, in UTF-16
// code units.
const resultUnits = 2000

// conversationText writes blocks as the text to summarize: one paragraph for each message, for
// the text of an answer, for its calls and for each result. Reasoning is left out, because what
// happened stands in the rest; so are images, and the fixed parts of the prompt.
func conversationText(blocks []dialect.Block) string {
	var paragraphs []string
	add := func(name, placeholder, text string) {
		paragraphs = append(paragraphs, fill("compaction/"+name, placeholder, text))
	}
	for i := range blocks {
		b := &blocks[i]
		switch {
		case startsTurn(b.Kind):
			if text := contentText(b.Text, b.Content); text != "" {
				add("serialize_user.txt", "content", text)
			}
		case b.Kind == dialect.BlockAnswer:
			var text, calls []string
			for j := range b.Parts {
				switch p := &b.Parts[j]; p.Kind {
				case dialect.AnswerText:
					text = append(text, string(p.Text))
				case dialect.AnswerToolCall:
					calls = append(calls, callText(p))
				}
			}
			if len(text) > 0 {
				add("serialize_assistant.txt", "content", strings.Join(text, "\n"))
			}
			if len(calls) > 0 {
				add("serialize_tool_calls.txt", "tool_calls", strings.Join(calls, "; "))
			}
		case b.Kind == dialect.BlockResults:
			for j := range b.Results {
				if text := contentText(b.Results[j].Body, b.Results[j].Content); text != "" {
					add("serialize_tool_result.txt", "content", cutResult(text))
				}
			}
		}
	}
	return strings.Join(paragraphs, "\n\n")
}

// contentText returns the text of a message or a result, without its images.
func contentText(text []byte, parts []dialect.ContentPart) string {
	var b strings.Builder
	b.Write(text)
	for i := range parts {
		if parts[i].Kind == dialect.ContentText {
			b.Write(parts[i].Text)
		}
	}
	return b.String()
}

// callText writes a call as name(key=value, key=value). Arguments that are no object are left
// out: the call never ran, and its result says why.
func callText(p *dialect.AnswerPart) string {
	var arguments []string
	if v, ok := parseJSON(p.Arguments); ok && v.isObject() {
		for i := range v.members {
			arguments = append(arguments, fill("compaction/serialize_argument.txt",
				"key", v.members[i].name, "value_json", string(v.members[i].value.appendTo(nil))))
		}
	}
	return fill("compaction/serialize_tool_call.txt", "name", p.Tool, "arguments", strings.Join(arguments, ", "))
}

// cutResult cuts a result to resultUnits and says how much is missing. A character that needs
// two units is never split.
func cutResult(text string) string {
	if len(text) <= resultUnits { // no character has more units than bytes
		return text
	}
	units, head := 0, len(text)
	for i, r := range text {
		n := 1
		if r >= 1<<16 {
			n = 2
		}
		if units <= resultUnits && units+n > resultUnits {
			head = i
		}
		units += n
	}
	if units <= resultUnits {
		return text
	}
	return fill("compaction/truncated_marker.txt", "head", text[:head], "count", strconv.Itoa(units-resultUnits))
}
