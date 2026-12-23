package kit

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/fake"
	"github.com/veyraco/fingers/port"
)

// Text is a long made-up text. Its words come from a fixed seed, so every program works with the same bytes, and they
// compress about as words do.
type Text struct{ data []byte }

// NewText makes a text of at least size bytes, in lines of twelve words.
func NewText(size int) *Text {
	random := rand.New(rand.NewPCG(33, 1))
	syllables := strings.Fields("ba ce do fu gra hil jo ke lum mi nor o pa qui ras sten ta u vel wo xi yor zan bri")
	words := make([]string, 600)
	for i := range words {
		for range 1 + random.IntN(3) {
			words[i] += syllables[random.IntN(len(syllables))]
		}
	}
	data := make([]byte, 0, size+16)
	for n := 1; len(data) < size; n++ {
		data = append(data, words[random.IntN(len(words))]...)
		if n%12 == 0 {
			data = append(data, '\n')
		} else {
			data = append(data, ' ')
		}
	}
	return &Text{data}
}

// Cut returns n bytes of the text as a new slice. Different numbers give different places, so results are not alike.
func (t *Text) Cut(number, n int) []byte {
	out := make([]byte, 0, n)
	for at := number * 7919 % len(t.data); len(out) < n; at = 0 {
		out = append(out, t.data[at:min(at+n-len(out), len(t.data))]...)
	}
	return out
}

// The tools of the made-up jobs that a run calls. The first two read, the third makes a change.
const (
	ToolRead = "read"
	ToolBash = "bash"
	ToolSave = "save_record"
)

// Tools returns eight tools with definitions of a usual length: the prefix of a request has them all.
func Tools(text *Text) []fake.Tool {
	limit := port.ToolLimit{MaxResultBytes: 64 << 10}
	tool := func(name, argument string, effect core.EffectKind) fake.Tool {
		schema := `{"type":"object","properties":{"` + argument + `":{"type":"string","description":"What to work on."}},"required":["` + argument + `"]}`
		return fake.Tool{
			Def:    port.ToolDef{Name: name, Description: string(text.Cut(len(name), 900)), Schema: []byte(schema)},
			Effect: effect, Scope: core.ScopeInside, Core: true, Target: argument, Limit: limit,
		}
	}
	return []fake.Tool{
		tool(ToolRead, "path", core.EffectReads), tool(ToolBash, "command", core.EffectReads),
		tool(ToolSave, "record", core.EffectRepeatableWithKey), tool("find_record", "name", core.EffectReads),
		tool("list_records", "folder", core.EffectReads), tool("compare_records", "pair", core.EffectReads),
		tool("ask_calendar", "day", core.EffectReads), tool("write_letter", "to", core.EffectRepeatableWithKey),
	}
}

// Call is one tool call of a script. Arguments is canonical JSON.
type Call struct{ Tool, Arguments string }

// CallOf returns a call of one of the three tools above on the thing with the given number.
func CallOf(tool string, number int) Call {
	switch tool {
	case ToolRead:
		return Call{tool, fmt.Sprintf(`{"path":"season/list-%d.txt"}`, number)}
	case ToolBash:
		return Call{tool, fmt.Sprintf(`{"command":"count list-%d"}`, number)}
	}
	return Call{ToolSave, fmt.Sprintf(`{"record":"seed-%d"}`, number)}
}

// Streams returns the answers of a run as a provider sends them: one for each call, and a last one without a call. An
// answer has a text of so many bytes, in pieces of about four tokens.
func Streams(family string, text *Text, answerBytes int, calls []Call) ([][]byte, error) {
	const delta = 16
	out := make([][]byte, 0, len(calls)+1)
	for i := range len(calls) + 1 {
		parts := make([]fake.Part, 0, answerBytes/delta+2)
		for n := 0; n < answerBytes; n += delta {
			parts = append(parts, fake.Text(string(text.Cut(i*100+n/delta, min(delta, answerBytes-n)))))
		}
		if i < len(calls) {
			parts = append(parts, fake.Call(fmt.Sprintf("call_%d", i+1), calls[i].Tool, calls[i].Arguments))
		} else if len(parts) == 0 {
			parts = append(parts, fake.Text("Done."))
		}
		stream, err := Wire(family, parts...)
		if err != nil {
			return nil, err
		}
		out = append(out, stream)
	}
	return out, nil
}
