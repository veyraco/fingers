package openairesponses

import (
	"fmt"
	"math"
	"net"
	"strconv"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/texts"
)

// The keys of the two sections in the body.
const (
	keyTools = "tools"
	keyInput = "input"
)

// The one namespace that holds the tools of a request under Switches.ToolsAsNamespaces. A call that names it keeps it
// in the history; no other name of a namespace is written.
const (
	namespace     = "fingers"
	namespaceTail = "}]"
)

// namespaceHead opens the namespace, up to the list of its tools. Its description is a text the model sees.
var namespaceHead = string(append(dialect.AppendJSONString(
	[]byte(`[{"type":"namespace","name":"`+namespace+`","description":`),
	texts.Get("namespace_description.txt")), `,"tools":`...))

// maxCacheKey is the longest cache key the format takes, in characters.
const maxCacheKey = 64

// Assemble puts the prefix and the pieces in line. Nothing of the content is copied, and no piece is read (FG18). A
// later request of a run is the earlier one with more at the end of its input.
func (Family) Assemble(p dialect.Prefix, pieces [][]byte) dialect.Content {
	var c dialect.Content
	section := func(name string, from, to int) {
		if to > from {
			c.Sections = append(c.Sections, dialect.Section{Name: name, Data: net.Buffers{p.Bytes[from:to:to]}})
		}
	}
	section(dialect.SectionTools, p.Offsets[0], p.Offsets[1])

	start := p.Bytes[p.Offsets[1]:]
	out := append(make(net.Buffers, 0, 2+2*len(pieces)), start[:len(start):len(start)])
	some := len(start) > 1 // start is "[" when there is no system text
	for _, piece := range pieces {
		if len(piece) == 0 {
			continue
		}
		if some {
			out = append(out, []byte{','})
		}
		some = true
		out = append(out, piece)
	}
	c.Sections = append(c.Sections, dialect.Section{Name: dialect.SectionMessages, Data: append(out, []byte{']'})})
	return c
}

// Frame returns the body of a request. The keys have one order: "model", the options, the sections. Only the options
// are new bytes; the sections are the caller's buffers. The sections are "tools" and "input"; lead stands at the start
// of the system message that begins the input, or in a message of its own when the input begins with none.
//
// Every request says "store": false, whatever the switches say: the journal is the state, and no request names an
// earlier answer at the provider. The provider then puts the sealed reasoning into its reasoning items by itself.
//
// A switch or an option that is not set leaves its key out:
//
//   - Switches.NoMaxOutput leaves out "max_output_tokens"; the reader then holds the answer to the limit.
//   - Switches.NoCacheRetention leaves out "prompt_cache_retention", whatever LongCache asks.
//   - Switches.ToolsAsNamespaces writes the tools as one namespace that holds them, under their own names. A request
//     without tools has none, and a forced choice names the function as without the switch.
//   - ForceTool and NoTools are written only next to tools, because providers refuse a choice without them.
//   - Reasoning is "reasoning": {"effort"}, with the value as the record gives it. With Switches.NoEffort it is left out.
//   - CacheKey is written where Switches.CacheKey says so, cut to 64 characters; LongCache asks to keep it for a day.
//   - An output schema is "text": {"format"} with "strict". The name that the format wants beside it is always the
//     same.
//   - The format has no stop sequences. CheckOptions refuses them; Frame writes "stop", so that none is dropped
//     without a sign.
func (Family) Frame(o dialect.CallOptions, lead []byte, c dialect.Content) net.Buffers {
	if o.Switches.NoEffort {
		o.Reasoning = ""
	}
	buffers, tools := 1, false
	for _, s := range c.Sections {
		buffers += len(s.Data) + 5 // the key, and the lead with what it splits or the head of the namespace
		tools = tools || s.Name == dialect.SectionTools
	}
	head := make([]byte, 0, 512)
	head = append(head, `{"model":`...)
	head = dialect.AppendJSONString(head, o.Model)
	head = appendOptions(head, o, tools)

	out := make(net.Buffers, 0, buffers)
	from := 0
	for _, s := range c.Sections {
		key := keyInput
		if s.Name == dialect.SectionTools {
			key = keyTools
		}
		head = append(append(append(head, `,"`...), key...), `":`...)
		out = append(out, head[from:len(head):len(head)])
		from = len(head)
		switch {
		case key == keyInput && len(lead) > 0:
			out = appendLed(out, s.Data, lead, o.Switches.NoDeveloperRole)
		case key == keyTools && o.Switches.ToolsAsNamespaces:
			head = append(head, namespaceHead...)
			out = append(out, head[from:len(head):len(head)])
			from = len(head)
			out = append(out, s.Data...)
			head = append(head, namespaceTail...) // it goes out with what follows the section
		default:
			out = append(out, s.Data...)
		}
	}
	head = append(head, '}')
	return append(out, head[from:])
}

// appendLed appends the input with lead at the start of its system message. When the input does not begin with one,
// lead gets a message of its own in front. data may be cut anywhere: it can come from a wire.
func appendLed(out, data net.Buffers, lead []byte, noDeveloper bool) net.Buffers {
	var start [64]byte // longer than every head of textStart
	n := 0
	for _, b := range data {
		n += copy(start[n:], b)
	}
	at := textStart(start[:n])
	var before, after string
	if at == 0 {
		if n < 2 {
			return append(out, data...)
		}
		at = 1
		before, after = messageHead(noDeveloper)+`"`, `"}`
		if start[1] != ']' {
			after += ","
		}
	}
	for i, b := range data {
		if len(b) < at {
			at -= len(b)
			out = append(out, b)
			continue
		}
		out = append(out, b[:at:at])
		if before != "" {
			out = append(out, []byte(before))
		}
		out = append(out, lead)
		if after != "" {
			out = append(out, []byte(after))
		}
		if at < len(b) {
			out = append(out, b[at:])
		}
		return append(out, data[i+1:]...)
	}
	return out
}

// textStart returns where the text of a system message begins, behind its quote, when the input begins with one, else 0.
func textStart(input []byte) int {
	for _, message := range [...]string{developerHead, systemHead} {
		head := "[" + message + `"`
		if len(input) >= len(head) && string(input[:len(head)]) == head {
			return len(head)
		}
	}
	return 0
}

func appendOptions(dst []byte, o dialect.CallOptions, tools bool) []byte {
	s := o.Switches
	if o.Stream {
		dst = append(dst, `,"stream":true`...)
	}
	dst = append(dst, `,"store":false`...)
	if o.MaxOutput > 0 && !s.NoMaxOutput {
		dst = append(dst, `,"max_output_tokens":`...)
		dst = strconv.AppendUint(dst, uint64(o.MaxOutput), 10)
	}
	if t := o.Temperature; t != nil && !s.NoTemperature && !math.IsNaN(float64(*t)) && !math.IsInf(float64(*t), 0) {
		dst = append(dst, `,"temperature":`...)
		dst = strconv.AppendFloat(dst, float64(*t), 'f', -1, 32)
	}
	switch {
	case !tools:
	case o.NoTools:
		dst = append(dst, `,"tool_choice":"none"`...)
	case o.ForceTool != "":
		dst = append(dst, `,"tool_choice":{"type":"function","name":`...)
		dst = append(dialect.AppendJSONString(dst, o.ForceTool), '}')
	}
	if o.Reasoning != "" {
		dst = append(dst, `,"reasoning":{"effort":`...)
		dst = append(dialect.AppendJSONString(dst, o.Reasoning), '}')
	}
	if s.CacheKey && o.CacheKey != "" {
		dst = append(dst, `,"prompt_cache_key":`...)
		dst = dialect.AppendJSONString(dst, firstCharacters(o.CacheKey, maxCacheKey))
	}
	if o.LongCache && !s.NoCacheRetention {
		dst = append(dst, `,"prompt_cache_retention":"24h"`...)
	}
	if o.Stop != nil && len(*o.Stop) > 0 {
		dst = dialect.AppendJSONStrings(append(dst, `,"stop":`...), *o.Stop)
	}
	if o.OutputSchema != nil {
		dst = append(dst, `,"text":{"format":{"type":"json_schema","name":"answer","strict":true,"schema":`...)
		// What is no object, which CheckOptions refuses, becomes null: the body stays JSON.
		if schema := o.OutputSchema.Schema; isObject(schema) {
			dst = appendCompact(dst, schema)
		} else {
			dst = append(dst, "null"...)
		}
		dst = append(dst, "}}"...)
	}
	return dst
}

// CheckOptions implements dialect.OptionChecker. The format has no stop sequences, so it refuses them for every model;
// for the rest the switches of the model decide.
func (Family) CheckOptions(o dialect.CallOptions) error {
	if o.Stop != nil && len(*o.Stop) > 0 {
		return fmt.Errorf("%w: the format has no stop sequences", ErrRequest)
	}
	if err := dialect.CheckAnswer(o); err != nil {
		return fmt.Errorf("%w: %w", ErrRequest, err)
	}
	return nil
}

// firstCharacters returns the first n characters of s.
func firstCharacters(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
