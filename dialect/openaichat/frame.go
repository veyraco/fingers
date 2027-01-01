package openaichat

import (
	"fmt"
	"math"
	"net"
	"strconv"

	"github.com/veyraco/fingers/dialect"
)

// maxCacheKey is the longest cache key the format takes, in characters.
const maxCacheKey = 64

// noReasoning is the reasoning effort that switches the thinking of a model off.
const noReasoning = "none"

// Frame returns the body of a request. The keys have one order: "model", the options, the sections. Only the options
// are new bytes; the sections are the caller's buffers.
//
// A switch or an option that is not set leaves its key out:
//
//   - The usage is asked for in every stream, but for a provider that sends it without being asked.
//   - ForceTool and NoTools are written only next to tools, because providers refuse a choice without them.
//   - With Switches.NoEffort nothing of Reasoning is written, in no form.
//   - Reasoning is written in the form of Switches.ThinkingFormat. "none" switches the thinking off; a form that knows
//     on and off only takes every other value for on.
//   - CacheKey is written where Switches.CacheKey says so, cut to 64 characters.
//   - Stop sequences are "stop". An output schema is "response_format" with "strict", without which a provider may take
//     the schema for a hint. The name that the format wants beside it is always the same.
//
// Values that this family does not know are refused by EncodePrefix, and options that a model lacks by CheckOptions, not
// here: Frame writes them, so that none is dropped without a sign.
func (Family) Frame(o dialect.CallOptions, lead []byte, c dialect.Content) net.Buffers {
	if o.Switches.NoEffort {
		o.Reasoning = ""
	}
	buffers, tools := 1, false
	for _, s := range c.Sections {
		buffers += len(s.Data) + 4 // the key, and the lead with what it splits
		tools = tools || s.Name == dialect.SectionTools
	}
	head := make([]byte, 0, 512)
	head = append(head, `{"model":`...)
	head = dialect.AppendJSONString(head, o.Model)
	head = appendOptions(head, o, tools)

	out := make(net.Buffers, 0, buffers)
	from := 0
	for _, s := range c.Sections {
		head = append(append(append(head, `,"`...), s.Name...), `":`...)
		out = append(out, head[from:len(head):len(head)])
		from = len(head)
		if s.Name == dialect.SectionMessages && len(lead) > 0 {
			out = appendLed(out, s.Data, lead, o.Switches.NoDeveloperRole)
		} else {
			out = append(out, s.Data...)
		}
	}
	head = append(head, '}')
	return append(out, head[from:])
}

func appendOptions(dst []byte, o dialect.CallOptions, tools bool) []byte {
	s := o.Switches
	if o.Stream {
		dst = append(dst, `,"stream":true`...)
		if s.UsageInStream == "" || s.UsageInStream == dialect.UsageOnRequest {
			dst = append(dst, `,"stream_options":{"include_usage":true}`...)
		}
	}
	if !s.NoStore {
		dst = append(dst, `,"store":false`...)
	}
	if o.MaxOutput > 0 {
		if s.MaxTokensField == maxTokens {
			dst = append(dst, `,"max_tokens":`...)
		} else {
			dst = append(dst, `,"max_completion_tokens":`...)
		}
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
		dst = append(dst, `,"tool_choice":{"type":"function","function":{"name":`...)
		dst = append(dialect.AppendJSONString(dst, o.ForceTool), "}}"...)
	}
	if o.Reasoning != "" {
		on := strconv.FormatBool(o.Reasoning != noReasoning)
		switch s.ThinkingFormat {
		case "", thinkingEffort:
			dst = append(dst, `,"reasoning_effort":`...)
			dst = dialect.AppendJSONString(dst, o.Reasoning)
		case thinkingRouter:
			dst = append(dst, `,"reasoning":{"effort":`...)
			dst = append(dialect.AppendJSONString(dst, o.Reasoning), '}')
		case thinkingEnable:
			dst = append(dst, `,"enable_thinking":`+on...)
		case thinkingChatTemplate:
			dst = append(dst, `,"chat_template_kwargs":{"enable_thinking":`+on+`,"preserve_thinking":true}`...)
		}
	}
	if s.CacheKey && o.CacheKey != "" {
		dst = append(dst, `,"prompt_cache_key":`...)
		dst = dialect.AppendJSONString(dst, firstCharacters(o.CacheKey, maxCacheKey))
	}
	if o.LongCache {
		dst = append(dst, `,"prompt_cache_retention":"24h"`...)
	}
	if o.Stop != nil && len(*o.Stop) > 0 {
		dst = dialect.AppendJSONStrings(append(dst, `,"stop":`...), *o.Stop)
	}
	if o.OutputSchema != nil {
		dst = append(dst, `,"response_format":{"type":"json_schema","json_schema":{"name":"answer","strict":true,"schema":`...)
		dst = append(appendSchema(dst, o.OutputSchema.Schema), "}}"...)
	}
	return dst
}

// appendSchema appends an output schema. What is no object, which CheckOptions refuses, becomes null: the body stays JSON.
func appendSchema(dst, schema []byte) []byte {
	if !isObject(schema) {
		return append(dst, "null"...)
	}
	return appendCompact(dst, schema)
}

// CheckOptions implements dialect.OptionChecker. The family has both options, so the switches of the model decide.
func (Family) CheckOptions(o dialect.CallOptions) error {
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

// appendLed appends the messages with lead at the start of the first system text. When the messages do not begin with a
// system message, lead gets one of its own. data may be cut anywhere: it can come from a wire.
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
		before, after = `{"role":"developer","content":"`, `"}`
		if noDeveloper {
			before = `{"role":"system","content":"`
		}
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

// textStart returns where the first text of a system message begins, behind its quote, when the messages begin with
// one, else 0.
func textStart(messages []byte) int {
	for _, role := range [...]string{"developer", "system"} {
		head := `[{"role":"` + role + `","content":`
		for _, form := range [...]string{`"`, "[" + textPart + `"`} {
			if hasHead(messages, head+form) {
				return len(head + form)
			}
		}
	}
	return 0
}
