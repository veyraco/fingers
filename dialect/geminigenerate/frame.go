package geminigenerate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"strconv"

	"github.com/veyraco/fingers/dialect"
)

// Assemble returns the content sections: the tools, the system text and the contents. It copies no byte of the prefix or
// of a piece, and a piece that is empty is left out.
func (Family) Assemble(p dialect.Prefix, pieces [][]byte) dialect.Content {
	var c dialect.Content
	if len(p.Offsets) != 3 {
		return c
	}
	system, messages := p.Offsets[1], p.Offsets[2]
	if system > 0 {
		c.Sections = append(c.Sections,
			dialect.Section{Name: dialect.SectionTools, Data: net.Buffers{p.Bytes[:system:system]}})
	}
	if messages > system {
		c.Sections = append(c.Sections,
			dialect.Section{Name: dialect.SectionSystem, Data: net.Buffers{p.Bytes[system:messages:messages]}})
	}
	data := net.Buffers{p.Bytes[messages:len(p.Bytes):len(p.Bytes)]}
	for _, piece := range pieces {
		if len(piece) == 0 {
			continue
		}
		if len(data) > 1 {
			data = append(data, []byte(","))
		}
		data = append(data, piece)
	}
	c.Sections = append(c.Sections, dialect.Section{Name: dialect.SectionMessages, Data: append(data, []byte("]"))})
	return c
}

// Frame writes the request body: generationConfig, toolConfig, tools, systemInstruction, contents.
//
//   - maxOutputTokens is o.MaxOutput. A temperature is written only for a model that takes one.
//   - With Switches.NoEffort the reasoning level counts as empty.
//   - An empty reasoning level leaves thinking to the provider. A model with AdaptiveThinking gets a thinkingLevel of
//     "low", "medium" or "high": "off", "none" and "minimal" become "low", "xhigh" and "max" become "high". Not every
//     model takes every one of them; the image models have no "low". Another model gets a thinkingBudget, 0 for off,
//     which leaves 1,024 tokens of the largest output for the answer. Thoughts are asked for unless thinking is off.
//   - NoTools wins over ForceTool; nothing about the choice is written for a request without tools.
//   - An output schema goes into responseJsonSchema with the MIME type of JSON.
//   - lead becomes the start of the system text, or a system text of its own when there is none.
//
// The model, the stream and CacheKey are no part of the body.
func (Family) Frame(o dialect.CallOptions, lead []byte, c dialect.Content) net.Buffers {
	if o.Switches.NoEffort {
		o.Reasoning = ""
	}
	hasTools, hasSystem := false, false
	for _, s := range c.Sections {
		hasTools = hasTools || s.Name == dialect.SectionTools
		hasSystem = hasSystem || s.Name == dialect.SectionSystem
	}
	var options [][]byte
	if config := generationConfig(o); len(config) > 0 {
		options = append(options, append(append([]byte(`"generationConfig":{`), config...), '}'))
	}
	switch {
	case !hasTools:
	case o.NoTools:
		options = append(options, []byte(`"toolConfig":{"functionCallingConfig":{"mode":"NONE"}}`))
	case o.ForceTool != "":
		force := []byte(`"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":[`)
		options = append(options, append(dialect.AppendJSONString(force, o.ForceTool), "]}}"...))
	}

	body := net.Buffers{append([]byte("{"), bytes.Join(options, []byte(","))...)}
	written := len(options) > 0
	key := func(name string) []byte {
		out := []byte(`"` + name + `":`)
		if written {
			out = append([]byte(","), out...)
		}
		written = true
		return out
	}
	for _, s := range c.Sections {
		switch s.Name {
		case dialect.SectionTools:
			body = append(append(body, key("tools")), s.Data...)
		case dialect.SectionSystem:
			head, text := cut(s.Data, len(systemHead))
			body = append(append(append(append(body, key("systemInstruction")), head...), lead), text...)
		case dialect.SectionMessages:
			if !hasSystem && len(lead) > 0 {
				body = append(body, append(key("systemInstruction"), systemHead...), lead, []byte(`"`+systemTail))
			}
			body = append(append(body, key("contents")), s.Data...)
		}
	}
	return append(body, []byte{'}'})
}

// cut returns the first n bytes of data and the rest. It copies no byte of them.
func cut(data net.Buffers, n int) (head, rest net.Buffers) {
	for i, b := range data {
		if n < len(b) {
			if n > 0 {
				head = append(head, b[:n:n])
			}
			return head, append(net.Buffers{b[max(n, 0):]}, data[i+1:]...)
		}
		head = append(head, b)
		n -= len(b)
	}
	return head, nil
}

// generationConfig returns the members of generationConfig.
func generationConfig(o dialect.CallOptions) []byte {
	var members [][]byte
	add := func(name string, value []byte) {
		members = append(members, append([]byte(`"`+name+`":`), value...))
	}
	if o.MaxOutput > 0 {
		add("maxOutputTokens", strconv.AppendUint(nil, uint64(o.MaxOutput), 10))
	}
	if o.Temperature != nil && !o.Switches.NoTemperature {
		if v := float64(*o.Temperature); !math.IsNaN(v) && !math.IsInf(v, 0) {
			add("temperature", strconv.AppendFloat(nil, v, 'f', -1, 32))
		}
	}
	if o.Stop != nil && len(*o.Stop) > 0 {
		add("stopSequences", dialect.AppendJSONStrings(nil, *o.Stop))
	}
	if o.OutputSchema != nil {
		add("responseMimeType", []byte(`"application/json"`))
		var packed bytes.Buffer
		if json.Compact(&packed, o.OutputSchema.Schema) != nil || packed.Bytes()[0] != '{' {
			add("responseJsonSchema", []byte("null")) // CheckOptions refuses it; the body stays JSON
		} else {
			add("responseJsonSchema", packed.Bytes())
		}
	}
	if o.Reasoning != "" {
		add("thinkingConfig", thinkingConfig(o))
	}
	return bytes.Join(members, []byte(","))
}

const (
	// minBudget is the least thinking budget that this family writes, and minAnswer what a budget leaves of the largest
	// output for the answer itself.
	minBudget = 1024
	minAnswer = 1024
)

func thinkingConfig(o dialect.CallOptions) []byte {
	off := o.Reasoning == "off" || o.Reasoning == "none"
	if o.Switches.AdaptiveThinking {
		level := "high"
		switch o.Reasoning {
		case "off", "none":
			return []byte(`{"thinkingLevel":"low"}`)
		case "minimal":
			level = "low"
		case "low", "medium":
			level = o.Reasoning
		}
		return []byte(`{"thinkingLevel":"` + level + `","includeThoughts":true}`)
	}
	budget := uint32(16384)
	switch o.Reasoning {
	case "minimal":
		budget = 1024
	case "low":
		budget = 2048
	case "medium":
		budget = 8192
	}
	if o.MaxOutput > 0 {
		budget = min(budget, max(o.MaxOutput, minAnswer)-minAnswer)
	}
	if off || budget < minBudget {
		return []byte(`{"thinkingBudget":0}`)
	}
	return append(strconv.AppendUint([]byte(`{"thinkingBudget":`), uint64(budget), 10), `,"includeThoughts":true}`...)
}

// CheckOptions implements dialect.OptionChecker. The family has stop sequences and an output schema, so the switches of
// the model decide.
func (Family) CheckOptions(o dialect.CallOptions) error {
	if err := dialect.CheckAnswer(o); err != nil {
		return fmt.Errorf("%w: %w", ErrRequest, err)
	}
	return nil
}
