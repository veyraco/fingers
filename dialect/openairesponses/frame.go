package openairesponses

import (
	"fmt"
	"math"
	"net"
	"strconv"

	"github.com/veyraco/fingers/dialect"
)

// The keys of the three sections in the body.
const (
	keyTools        = "tools"
	keyInstructions = "instructions"
	keyInput        = "input"
)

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
	section(dialect.SectionSystem, p.Offsets[1], p.Offsets[2])

	start := p.Bytes[p.Offsets[2]:]
	out := append(make(net.Buffers, 0, 2+2*len(pieces)), start[:len(start):len(start)])
	some := false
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
// are new bytes; the sections are the caller's buffers. The sections are "tools", "instructions" and "input"; lead
// stands at the start of the instructions, which it gets of its own when the request has none.
//
// Every request says "store": false and asks for the sealed reasoning, whatever the switches say: the journal is the
// state, and no request names an earlier answer at the provider.
//
// A switch or an option that is not set leaves its key out:
//
//   - ForceTool and NoTools are written only next to tools, because providers refuse a choice without them.
//   - Reasoning is "reasoning": {"effort"}, with the value as the record gives it.
//   - CacheKey is written where Switches.CacheKey says so, cut to 64 characters; LongCache asks to keep it for a day.
//   - An output schema is "text": {"format"} with "strict". The name that the format wants beside it is always the
//     same.
//   - The format has no stop sequences. CheckOptions refuses them; Frame writes "stop", so that none is dropped
//     without a sign.
func (Family) Frame(o dialect.CallOptions, lead []byte, c dialect.Content) net.Buffers {
	buffers, tools, system := 1, false, false
	for _, s := range c.Sections {
		buffers += len(s.Data) + 4 // the key, and the lead with what it splits
		tools = tools || s.Name == dialect.SectionTools
		system = system || s.Name == dialect.SectionSystem
	}
	head := make([]byte, 0, 512)
	head = append(head, `{"model":`...)
	head = dialect.AppendJSONString(head, o.Model)
	head = appendOptions(head, o, tools)

	out := make(net.Buffers, 0, buffers)
	from := 0
	for _, s := range c.Sections {
		key := keyInput
		switch s.Name {
		case dialect.SectionTools:
			key = keyTools
		case dialect.SectionSystem:
			key = keyInstructions
		}
		if key == keyInput && !system && len(lead) > 0 {
			head = append(append(append(head, `,"`+keyInstructions+`":"`...), lead...), '"')
		}
		head = append(append(append(head, `,"`...), key...), `":`...)
		out = append(out, head[from:len(head):len(head)])
		from = len(head)
		if key == keyInstructions && len(lead) > 0 {
			out = appendLed(out, s.Data, lead)
		} else {
			out = append(out, s.Data...)
		}
	}
	head = append(head, '}')
	return append(out, head[from:])
}

// appendLed appends the system text with lead behind its opening quote. data may be cut anywhere: it can come from a
// wire.
func appendLed(out, data net.Buffers, lead []byte) net.Buffers {
	for i, b := range data {
		if len(b) == 0 {
			continue
		}
		out = append(out, b[:1:1], lead)
		if len(b) > 1 {
			out = append(out, b[1:])
		}
		return append(out, data[i+1:]...)
	}
	return out
}

func appendOptions(dst []byte, o dialect.CallOptions, tools bool) []byte {
	s := o.Switches
	if o.Stream {
		dst = append(dst, `,"stream":true`...)
	}
	dst = append(dst, `,"store":false,"include":["reasoning.encrypted_content"]`...)
	if o.MaxOutput > 0 {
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
	if o.LongCache {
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
