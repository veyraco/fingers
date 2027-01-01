package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"strconv"

	"github.com/veyraco/fingers/dialect"
)

// Version is the value of the header "anthropic-version" that this family writes and reads the format of.
const Version = "2023-06-01"

// The features that a request asks for in the header "anthropic-beta".
const (
	betaToolStreaming = "fine-grained-tool-streaming-2025-05-14"
	betaInterleaved   = "interleaved-thinking-2025-05-14"
	betaEffort        = "mid-conversation-output-config-2026-07-01,thinking-binding-controls-2026-08-01"
	betaInlineTools   = "inline-tools-2026-09-15"
)

// Frame writes the request body: the options in one fixed order of keys, then the sections as they are.
//
//   - max_tokens is o.MaxOutput. It holds the thinking too, and Frame never writes more than it was given: the hops
//     before it lowered the number for a reason.
//   - Reasoning "off" or "none" turns thinking off, and an empty one leaves everything about it to the provider: the
//     newest models refuse a request that turns it off. A model with AdaptiveThinking gets an effort. Another gets a
//     budget, which leaves 1,024 tokens of max_tokens for the answer; below the least budget of the provider, and for a
//     forced tool, which it refuses beside a budget, thinking is off.
//   - With Switches.NoEffort the request is that of an empty Reasoning without EffortInMessages.
//   - With EffortInMessages the effort of this step is one more message at the end, behind every mark, so that a change
//     of the level keeps the cache. The level in output_config is part of the cached prompt and never changes. It is the
//     lowest one, because an organization can have a cap and the provider refuses every level above it.
//   - A temperature is written only without thinking, and only for a model that takes one.
//   - Nothing about the choice of tools is written for a request without tools. NoTools wins over ForceTool.
//   - lead becomes the start of the first system text, or a system section of its own when there is none.
//   - An output schema is the format in output_config, beside the level of thinking. Stop sequences are the last option.
//     Frame writes both also for a model that lacks them, so that none is dropped without a sign: CheckOptions refuses.
//   - With Switches.ModelInPath the body holds no "model"; the hop that sends the request puts the name into the path.
//     With Switches.VersionInBody that text is the field "anthropic_version", where the model stands or would stand.
//
// CacheKey is no part of the body; Headers writes it. LongCache says nothing here: this format has marks.
func (Family) Frame(o dialect.CallOptions, lead []byte, c dialect.Content) net.Buffers {
	o = withoutEffort(o)
	hasTools, hasSystem := false, false
	for _, s := range c.Sections {
		hasTools = hasTools || s.Name == dialect.SectionTools
		hasSystem = hasSystem || s.Name == dialect.SectionSystem
	}
	t := thinkingFor(o, hasTools)

	options := appendOptions(nil, o, t, hasTools)
	body := net.Buffers{options}
	bare := len(options) == 1 // no option: the first member of the body brings no comma
	for _, s := range c.Sections {
		if s.Name == dialect.SectionMessages && !hasSystem && len(lead) > 0 {
			body = append(body, []byte(comma(bare)+`"`+dialect.SectionSystem+`":`+systemHead), lead, []byte(`"}]`))
			bare = false
		}
		body = append(body, append(dialect.AppendJSONString([]byte(comma(bare)), s.Name), ':'))
		bare = false
		switch {
		case s.Name == dialect.SectionSystem && len(lead) > 0:
			head, text := cut(s.Data, len(systemHead))
			body = append(append(append(body, head...), lead), text...)
		case s.Name == dialect.SectionMessages && t.inMessages:
			head, tail := cut(s.Data, size(s.Data)-1)
			marker := effortHead + t.effort + effortTail
			if size(head) > len(messagesStartEffort) {
				marker = "," + marker
			}
			body = append(append(append(body, head...), []byte(marker)), tail...)
		default:
			body = append(body, s.Data...)
		}
	}
	return append(body, []byte{'}'})
}

// withoutEffort returns o as a route that takes no effort gets it (Switches.NoEffort): no level, and so no budget and
// no switch for thinking, and no effort in the messages. Every other o is returned as it is.
func withoutEffort(o dialect.CallOptions) dialect.CallOptions {
	if o.Switches.NoEffort {
		o.Reasoning, o.Switches.EffortInMessages = "", false
	}
	return o
}

// comma returns what stands before a member of the body: nothing before the first one.
func comma(first bool) string {
	if first {
		return ""
	}
	return ","
}

// size returns the number of bytes in data.
func size(data net.Buffers) (n int) {
	for _, b := range data {
		n += len(b)
	}
	return n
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

// thinking is what a request says about thinking. The zero value says nothing.
type thinking struct {
	off        bool
	effort     string // for a model with adaptive thinking
	inMessages bool   // the effort goes into the messages
	budget     uint32 // for a model with a token budget
}

const (
	// minBudget is the least thinking budget the provider takes.
	minBudget = 1024
	// minAnswer is what a budget leaves of the largest output for the answer itself.
	minAnswer = 1024
)

// thinkingFor turns the level of a step into what the provider of o takes.
func thinkingFor(o dialect.CallOptions, hasTools bool) thinking {
	effort := effortOf(o.Reasoning)
	switch {
	case o.Reasoning == "":
		return thinking{}
	case effort == "":
		return thinking{off: true}
	case o.Switches.EffortInMessages:
		return thinking{effort: effort, inMessages: true}
	case o.Switches.AdaptiveThinking:
		return thinking{effort: effort}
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
	forced := hasTools && !o.NoTools && o.ForceTool != ""
	budget = min(budget, max(o.MaxOutput, minAnswer)-minAnswer)
	if budget < minBudget || forced {
		return thinking{off: true}
	}
	return thinking{budget: budget}
}

// effortOf returns the provider's word for a thinking level, empty when the level is empty or means no thinking. A level
// that it does not know counts as "high", as in the legacy code.
func effortOf(level string) string {
	switch level {
	case "", "off", "none":
		return ""
	case "minimal", "low":
		return "low"
	case "medium", "xhigh", "max":
		return level
	}
	return "high"
}

// appendOptions appends the start of the body up to the last option.
func appendOptions(dst []byte, o dialect.CallOptions, t thinking, hasTools bool) []byte {
	// Every member below is written with a comma before it; the one behind the brace is taken out at the end.
	start := len(dst)
	dst = append(dst, '{')
	if !o.Switches.ModelInPath {
		dst = append(dst, `,"model":`...)
		dst = dialect.AppendJSONString(dst, o.Model)
	}
	if o.Switches.VersionInBody != "" {
		dst = append(dst, `,"anthropic_version":`...)
		dst = dialect.AppendJSONString(dst, o.Switches.VersionInBody)
	}
	if o.MaxOutput > 0 {
		dst = append(dst, `,"max_tokens":`...)
		dst = strconv.AppendUint(dst, uint64(o.MaxOutput), 10)
	}
	if o.Stream {
		dst = append(dst, `,"stream":true`...)
	}
	isThinking := t.effort != "" || t.budget > 0
	if o.Temperature != nil && !isThinking && !o.Switches.NoTemperature && !o.Switches.EffortInMessages {
		if v := float64(*o.Temperature); !math.IsNaN(v) && !math.IsInf(v, 0) {
			dst = append(dst, `,"temperature":`...)
			dst = strconv.AppendFloat(dst, v, 'f', -1, 32)
		}
	}
	effort := t.effort
	switch {
	case t.off:
		dst = append(dst, `,"thinking":{"type":"disabled"}`...)
	case t.inMessages:
		dst = append(dst, `,"thinking":{"type":"adaptive","display":"summarized",`+
			`"block_binding":{"prefix_mismatch_behavior":"drop_block"}}`...)
		effort = "low"
	case t.effort != "":
		dst = append(dst, `,"thinking":{"type":"adaptive","display":"summarized"}`...)
	case t.budget > 0:
		dst = append(dst, `,"thinking":{"type":"enabled","budget_tokens":`...)
		dst = strconv.AppendUint(dst, uint64(t.budget), 10)
		dst = append(dst, `,"display":"summarized"}`...)
	}
	dst = appendOutputConfig(dst, effort, o.OutputSchema)
	switch {
	case !hasTools:
	case o.NoTools:
		dst = append(dst, `,"tool_choice":{"type":"none"}`...)
	case o.ForceTool != "":
		dst = append(dst, `,"tool_choice":{"type":"tool","name":`...)
		dst = append(dialect.AppendJSONString(dst, o.ForceTool), '}')
	}
	if o.Stop != nil && len(*o.Stop) > 0 {
		dst = dialect.AppendJSONStrings(append(dst, `,"stop_sequences":`...), *o.Stop)
	}
	if len(dst) > start+1 {
		dst = append(dst[:start+1], dst[start+2:]...)
	}
	return dst
}

// appendOutputConfig appends the one member that holds both the level of thinking and the form of the answer, or nothing
// when there is neither. A schema that is no object, which CheckOptions refuses, becomes null: the body stays JSON.
func appendOutputConfig(dst []byte, effort string, schema *dialect.OutputSchema) []byte {
	if effort == "" && schema == nil {
		return dst
	}
	dst = append(dst, `,"output_config":{`...)
	if effort != "" {
		dst = append(dst, `"effort":"`+effort+`"`...)
	}
	if schema != nil {
		if effort != "" {
			dst = append(dst, ',')
		}
		dst = append(dst, `"format":{"type":"json_schema","schema":`...)
		var packed bytes.Buffer
		if err := json.Compact(&packed, schema.Schema); err != nil || packed.Bytes()[0] != '{' {
			dst = append(dst, "null"...)
		} else {
			dst = append(dst, packed.Bytes()...)
		}
		dst = append(dst, '}')
	}
	return append(dst, '}')
}

// CheckOptions implements dialect.OptionChecker. The family has both options, so the switches of the model decide.
func (Family) CheckOptions(o dialect.CallOptions) error {
	if err := dialect.CheckAnswer(o); err != nil {
		return fmt.Errorf("%w: %w", ErrRequest, err)
	}
	return nil
}

// The forms of the session headers that a catalogue record can name (dialect.Switches.SessionHeaders, GR642). In this
// family only the last one changes the header.
const (
	sessionOpenAI    = "openai"
	sessionNoSession = "openai-nosession"
	sessionRouter    = "openrouter"
)

// Headers calls set for every header that belongs to the request which Frame writes for the same options and content:
// the version of the format, the features the body uses, and the key that sends related requests to one cache, where the
// provider takes one. The hop that sends the request to the provider calls it, for example with the Set method of a
// http.Header. The key is not cut. Headers holds no credential.
//
// The key goes out as "x-session-affinity", and as "x-session-id" where Switches.SessionHeaders is "openrouter". Headers
// has no error to give, so it takes a form it does not know for the plain one; EncodePrefix refuses such a record.
func Headers(o dialect.CallOptions, c dialect.Content, set func(name, value string)) {
	o = withoutEffort(o)
	hasTools := false
	for _, s := range c.Sections {
		hasTools = hasTools || s.Name == dialect.SectionTools
	}
	beta := ""
	add := func(feature string, wanted bool) {
		if wanted && beta != "" {
			beta += ","
		}
		if wanted {
			beta += feature
		}
	}
	add(betaToolStreaming, hasTools && !o.Switches.EagerToolInput)
	add(betaInterleaved, thinkingFor(o, hasTools).budget > 0)
	add(betaEffort, o.Switches.EffortInMessages)
	add(betaInlineTools, hasTools && o.Switches.SystemInMessages && o.Switches.ToolsInMessages)

	set("anthropic-version", Version)
	if beta != "" {
		set("anthropic-beta", beta)
	}
	if o.Switches.CacheKey && o.CacheKey != "" {
		name := "x-session-affinity"
		if o.Switches.SessionHeaders == sessionRouter {
			name = "x-session-id"
		}
		set(name, o.CacheKey)
	}
}
