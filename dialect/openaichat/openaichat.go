// Package openaichat is the request family openai_chat: the chat completions format of OpenAI, as OpenAI itself, a
// router and an inference server of one's own speak it (FG18, FG19, FP2).
//
// The rules of the package:
//
//   - Every encoder is a pure function that writes its bytes itself, in one fixed order of keys. A byte that changes
//     between two requests empties the provider's cache.
//   - A piece is encoded once and never edited. Assemble and Frame put slices of finished bytes in line.
//   - A difference between providers is a switch of the catalogue record, never a branch on a provider's name. The
//     encoders of pieces get no record, so what a piece says is right for every provider of the family.
//   - The reader classifies an error and never asks again (DV-09). It never ends a tool call that the answer did not
//     finish (FG31, DV-17).
package openaichat

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/dialect"
)

// Family implements dialect.Family for openai_chat (FG19, FP2). It holds nothing: the zero value is ready, and any
// number of goroutines may use it.
type Family struct{}

var (
	_ dialect.Family        = Family{}
	_ dialect.OptionChecker = Family{}
)

// ErrRequest is wrapped by every error of the encoders: the caller asked for a request that this family cannot write.
var ErrRequest = errors.New("openaichat: cannot encode")

// The values of the switches that this family knows.
const (
	thinkingEffort       = "openai"
	thinkingRouter       = "openrouter"
	thinkingEnable       = "qwen"
	thinkingChatTemplate = "qwen-chat-template"

	maxCompletionTokens = "max_completion_tokens"
	maxTokens           = "max_tokens"

	fieldReasoningContent = "reasoning_content"
	fieldReasoning        = "reasoning"
	fieldReasoningText    = "reasoning_text"
)

// The frames of a cache mark. A mark is the last member of a text part or of a tool.
const (
	markHead  = `,"cache_control":`
	plainMark = `{"type":"ephemeral"}`
	longMark  = `{"type":"ephemeral","ttl":"`
)

// maxMarks is the most cache marks one request may hold.
const maxMarks = 4

// Name returns "openai_chat".
func (Family) Name() string { return dialect.OpenAIChat }

// EncodePrefix returns the tools and the start of the messages: the system text, which this format keeps in its first
// message. The parts are joined with an empty line.
//
// Where the provider takes marks, one stands on the last tool and one after the shared parts. With m.Lead there is none
// on the tools, because the tools come before the text of the framing hop. When no part is shared, the mark stands
// after the whole system text and Prefix.Mark is -1: nothing there may be shared.
//
// It refuses a record of another family, a switch value it does not know, more tools than the record allows (NR45), a
// deferred definition, which this format does not have, and a schema that is not a JSON object.
func (Family) EncodePrefix(parts dialect.StableParts, tools []dialect.ToolDef, m dialect.ModelRecord) (dialect.Prefix, error) {
	if err := checkRecord(m); err != nil {
		return dialect.Prefix{}, err
	}
	if m.ToolsPerRequest > 0 && len(tools) > int(m.ToolsPerRequest) {
		return dialect.Prefix{}, fmt.Errorf("%w: %d tools, the model takes %d", ErrRequest, len(tools), m.ToolsPerRequest)
	}
	if parts.Shared < 0 || parts.Shared > len(parts.Parts) {
		return dialect.Prefix{}, fmt.Errorf("%w: %d of %d parts are shared", ErrRequest, parts.Shared, len(parts.Parts))
	}

	p := dialect.Prefix{Family: dialect.OpenAIChat, Mark: -1, Offsets: []int{0}, MovingMark: m.CacheMarks}
	mark := ""
	if m.CacheMarks {
		mark = markFor(parts.MarkLife, m)
	}
	if len(tools) > 0 {
		toolMark := mark
		if m.Lead || m.Switches.NoMarksOnTools {
			toolMark = ""
		}
		var err error
		if p.Bytes, err = appendTools(p.Bytes, tools, m.Switches.StrictTools, toolMark); err != nil {
			return dialect.Prefix{}, err
		}
		p.Offsets = append(p.Offsets, len(p.Bytes))
	}

	p.Bytes = append(p.Bytes, '[')
	shared, rest := joinParts(parts.Parts[:parts.Shared]), joinParts(parts.Parts[parts.Shared:])
	if len(shared)+len(rest) > 0 {
		role := "developer"
		if m.Switches.NoDeveloperRole {
			role = "system"
		}
		p.Bytes = append(p.Bytes, `{"role":"`+role+`","content":`...)
		marked := shared
		if len(marked) == 0 {
			marked = rest
		}
		switch {
		case mark == "" && len(shared) > 0 && len(rest) > 0:
			p.Bytes = appendString(p.Bytes, slices.Concat(shared, []byte("\n\n"), rest))
		case mark == "":
			p.Bytes = appendString(p.Bytes, marked)
		default:
			p.Bytes = append(p.Bytes, '[')
			p.Bytes = append(p.Bytes, textPart...)
			p.Bytes = appendString(p.Bytes, marked)
			p.Bytes = append(p.Bytes, mark+"}"...)
			if len(shared) > 0 {
				p.Mark = len(p.Bytes)
				if len(rest) > 0 {
					// The empty line stays, so that the parts read like the one text of the other providers.
					p.Bytes = append(p.Bytes, ","+textPart...)
					p.Bytes = appendString(p.Bytes, slices.Concat([]byte("\n\n"), rest))
					p.Bytes = append(p.Bytes, '}')
				}
			}
			p.Bytes = append(p.Bytes, ']')
		}
		p.Bytes = append(p.Bytes, '}')
	}
	p.Hash = sha256.Sum256(p.Bytes)
	return p, nil
}

// checkRecord refuses a record that this family cannot serve.
func checkRecord(m dialect.ModelRecord) error {
	if m.Family != dialect.OpenAIChat {
		return fmt.Errorf("%w: the model speaks %q", ErrRequest, m.Family)
	}
	known := func(name, value string, values ...string) error {
		if value == "" || slices.Contains(values, value) {
			return nil
		}
		return fmt.Errorf("%w: %s is %q", ErrRequest, name, value)
	}
	s := m.Switches
	return errors.Join(
		known("ThinkingFormat", s.ThinkingFormat, thinkingEffort, thinkingRouter, thinkingEnable, thinkingChatTemplate),
		known("MaxTokensField", s.MaxTokensField, maxCompletionTokens, maxTokens),
		known("ReasoningField", s.ReasoningField, fieldReasoningContent, fieldReasoning, fieldReasoningText),
		known("UsageInStream", s.UsageInStream, dialect.UsageEveryChunk, dialect.UsageLastChunk, dialect.UsageOnRequest),
		known("SessionHeaders", s.SessionHeaders, AffinityOpenAI, AffinityNoSession, AffinityOpenRouter),
	)
}

// markFor returns the member that marks the end of a cached part. A lifetime above the provider's default asks for its
// long one; where there is none, the default stays.
func markFor(life time.Duration, m dialect.ModelRecord) string {
	if life <= m.CacheDefault || m.CacheLong <= m.CacheDefault {
		return markHead + plainMark
	}
	unit, name := time.Minute, "m"
	if m.CacheLong%time.Hour == 0 {
		unit, name = time.Hour, "h"
	}
	return fmt.Sprintf(`%s%s%d%s"}`, markHead, longMark, m.CacheLong/unit, name)
}

// joinParts joins the texts of the parts that have one with an empty line, without the halves of surrogate pairs.
func joinParts(parts []dialect.StablePart) []byte {
	var texts [][]byte
	for _, p := range parts {
		if text := dialect.StripLoneSurrogates(p.Text); len(text) > 0 {
			texts = append(texts, text)
		}
	}
	return bytes.Join(texts, []byte("\n\n"))
}
