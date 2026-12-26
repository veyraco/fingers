// Package geminigenerate is the request family gemini_generate: the generateContent method of the Gemini API, streamed as
// server-sent events (streamGenerateContent?alt=sse) (FG18, FG19, FP2).
//
// The rules of the package:
//
//   - Every encoder is a pure function that writes its bytes itself, in one fixed order of keys.
//   - The model's name is never in the body: it is part of the address, which the sending hop builds. The body has no
//     field for streaming either; the address chooses it. The family writes no header and no credential.
//   - The format has no cache marks (the provider caches by itself), no deferred tools and no system message inside the
//     conversation, so EncodePrefix and EncodePiece refuse the last two instead of dropping them.
//   - A thought signature is kept with the part that carried it and goes back unchanged, only to an answer that this
//     family wrote. The provider refuses a step of function calls without one, so a first call without a signature of this
//     family carries the value that the provider documents for calls it did not make (SkipValidator).
//   - The reader classifies an error and never asks again. It never ends a tool call of an answer that did not finish.
//
// The wire format was read from the provider's public pages on 2026-12-26: "Generating content" (the API reference of
// generateContent) and "Caching" (its Content and Part types), and "Thought signatures", "Thinking" and "Function
// calling" in their generateContent form, all under https://ai.google.dev. The pages showed no date of their own.
package geminigenerate

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/veyraco/fingers/dialect"
)

// Name is the name of the family, as a model's catalogue record names it.
const Name = "gemini_generate"

// SkipValidator is the signature that the provider documents for a function call which it did not write, such as one
// of another family's model. It tells the provider not to check the signature of that call.
const SkipValidator = "skip_thought_signature_validator"

// ErrRequest is wrapped by every error of the encoders: the caller asked for a request that this family cannot write.
var ErrRequest = errors.New("geminigenerate: cannot encode")

// Family implements dialect.Family for gemini_generate. It holds nothing: the zero value is ready, and any number of
// goroutines may use it.
type Family struct{}

var (
	_ dialect.Family        = Family{}
	_ dialect.OptionChecker = Family{}
)

// Name returns "gemini_generate".
func (Family) Name() string { return Name }

const (
	// systemHead is the start of the system section up to its text. Frame puts the lead behind it.
	systemHead = `{"parts":[{"text":"`
	systemTail = `}]}`
	// maxToolName is the longest name of a function that the provider takes.
	maxToolName = 128
)

// EncodePrefix returns the tools, the system text and the start of the messages. Prefix.Offsets always has three places,
// in this order; a section that is empty begins where the next one does, and Assemble leaves it out. The stable parts
// are joined with an empty line. Prefix.Mark is -1: the format has no cache marks.
//
// EncodePrefix refuses a record of another family, more tools than the record allows (NR45), a deferred tool, a tool
// name that the provider does not take and a schema that is not a JSON object.
func (Family) EncodePrefix(
	parts dialect.StableParts, tools []dialect.ToolDef, m dialect.ModelRecord,
) (dialect.Prefix, error) {
	if m.Family != Name {
		return dialect.Prefix{}, fmt.Errorf("%w: the model speaks %q", ErrRequest, m.Family)
	}
	if m.ToolsPerRequest > 0 && len(tools) > int(m.ToolsPerRequest) {
		return dialect.Prefix{}, fmt.Errorf("%w: %d tools, the model takes %d", ErrRequest, len(tools), m.ToolsPerRequest)
	}
	p := dialect.Prefix{Family: Name, Mark: -1, Offsets: []int{0}}
	var err error
	if p.Bytes, err = appendTools(nil, tools); err != nil {
		return dialect.Prefix{}, err
	}

	p.Offsets = append(p.Offsets, len(p.Bytes))
	var texts [][]byte
	for _, part := range parts.Parts {
		if text := dialect.StripLoneSurrogates(part.Text); len(bytes.TrimSpace(text)) > 0 {
			texts = append(texts, text)
		}
	}
	if len(texts) > 0 {
		quoted := dialect.AppendJSONString(nil, string(bytes.Join(texts, []byte("\n\n"))))
		p.Bytes = append(p.Bytes, systemHead...)
		p.Bytes = append(p.Bytes, quoted[1:]...)
		p.Bytes = append(p.Bytes, systemTail...)
	}

	p.Offsets = append(p.Offsets, len(p.Bytes))
	p.Bytes = append(p.Bytes, '[')
	p.Hash = sha256.Sum256(p.Bytes)
	return p, nil
}

// appendTools appends the value of "tools", or nothing when there are none. The schema goes into
// "parametersJsonSchema", which takes JSON Schema as it is. ToolDef.Strict has no place in a declaration.
func appendTools(dst []byte, tools []dialect.ToolDef) ([]byte, error) {
	if len(tools) == 0 {
		return dst, nil
	}
	dst = append(dst, `[{"functionDeclarations":[`...)
	for i, t := range tools {
		var schema bytes.Buffer
		switch {
		case t.Deferred:
			return nil, fmt.Errorf("%w: the tool %q is deferred, the format has no deferred tools", ErrRequest, t.Name)
		case !toolName(t.Name):
			return nil, fmt.Errorf("%w: the provider takes no tool name %q", ErrRequest, t.Name)
		case json.Compact(&schema, t.Schema) != nil || schema.Bytes()[0] != '{':
			return nil, fmt.Errorf("%w: the schema of %q is not a JSON object", ErrRequest, t.Name)
		}
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = dialect.AppendJSONString(append(dst, `{"name":`...), t.Name)
		dst = dialect.AppendJSONString(append(dst, `,"description":`...), t.Description)
		dst = append(append(dst, `,"parametersJsonSchema":`...), schema.Bytes()...)
		dst = append(dst, '}')
	}
	return append(dst, "]}]"...), nil
}

// toolName reports whether the provider takes s as the name of a function.
func toolName(s string) bool {
	for _, c := range []byte(s) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '_', c == '-', c == '.', c == ':':
		default:
			return false
		}
	}
	return 0 < len(s) && len(s) <= maxToolName
}
