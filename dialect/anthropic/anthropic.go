// Package anthropic is the request family anthropic_messages: the Messages format of the Claude API, as the API itself
// and the gateways that copy it speak it (FG18, FG19, FP2).
//
// The rules of the package:
//
//   - Every encoder is a pure function that writes its bytes itself, in one fixed order of keys. A byte that changes
//     between two requests empties the provider's cache.
//   - A piece is encoded once and never edited. Assemble and Frame put slices of finished bytes in line; a cache mark or
//     an effort message is a slice of its own between them.
//   - A request never holds more than four cache marks: the provider refuses a fifth.
//   - A difference between providers is a switch of the catalogue record, never a branch on a provider's name.
//   - The reader classifies an error and never asks again (DV-09). It never ends a tool call that the answer did not
//     finish (FG31, DV-17).
//
// The wire format is that of the version of the API in the constant Version, read from the provider's documentation in
// December 2026.
package anthropic

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/veyraco/fingers/dialect"
)

// Family implements dialect.Family for anthropic_messages (FG19, FP2). It holds nothing: the zero value is ready, and
// any number of goroutines may use it.
type Family struct{}

var (
	_ dialect.Family        = Family{}
	_ dialect.OptionChecker = Family{}
)

// ErrRequest is wrapped by every error of the encoders: the caller asked for a request that this family cannot write.
var ErrRequest = errors.New("anthropic: cannot encode")

// A cache mark is the last member of a content block or of a tool.
const (
	markHead  = `,"cache_control":{"type":"ephemeral"`
	plainMark = markHead + `}`
	longMark  = markHead + `,"ttl":"1h"}`

	// maxMarks is the most cache marks one request may hold.
	maxMarks = 4

	// longLife is the one long lifetime the format has a word for.
	longLife = time.Hour
)

// The start of the messages section. The line feed says that the model takes an effort message before an answer: a piece
// is encoded without a model record, so Assemble has to learn it from the prefix. White space changes nothing for the
// provider.
const (
	messagesStart       = "["
	messagesStartEffort = "[\n"
)

// Name returns "anthropic_messages".
func (Family) Name() string { return dialect.AnthropicMessages }

// EncodePrefix returns the tools, the system text and the start of the messages. Prefix.Offsets always has three places,
// in this order; a section that is empty begins where the next one does, and Assemble leaves it out. The stable parts
// are joined with an empty line.
//
// Marks (FG17), where the provider takes them:
//
//   - When only the first parts are shared, the shared text is a block of its own with the mark behind it. The empty line
//     stands at the start of the second block, so that both together read like the one text.
//   - When all parts are shared, or none is, the system text is one block with a mark, and the last tool has a mark too.
//     Without a shared part Prefix.Mark is -1 although there is a mark: nothing there may be shared.
//   - With m.Lead no tool has a mark, because the tools come before the text of the framing hop.
//
// A model that takes tool changes inside the conversation also gets a tool that is never available. It has to stand in
// the first request, or the first change of the tools empties the cache.
//
// EncodePrefix refuses a record of another family, more tools than the record allows (NR45), a deferred tool for a
// provider without deferred tools, tools that are all deferred, a schema that is not a JSON object, and a form of the
// session headers that it does not know: Switches.SessionHeaders is the one switch of this family with a set of values
// (GR642).
func (Family) EncodePrefix(
	parts dialect.StableParts, tools []dialect.ToolDef, m dialect.ModelRecord,
) (dialect.Prefix, error) {
	if m.Family != dialect.AnthropicMessages {
		return dialect.Prefix{}, fmt.Errorf("%w: the model speaks %q", ErrRequest, m.Family)
	}
	switch m.Switches.SessionHeaders {
	case "", sessionOpenAI, sessionNoSession, sessionRouter:
	default:
		return dialect.Prefix{}, fmt.Errorf("%w: SessionHeaders is %q", ErrRequest, m.Switches.SessionHeaders)
	}
	if parts.Shared < 0 || parts.Shared > len(parts.Parts) {
		return dialect.Prefix{}, fmt.Errorf("%w: %d of %d parts are shared", ErrRequest, parts.Shared, len(parts.Parts))
	}
	if err := checkTools(tools, m); err != nil {
		return dialect.Prefix{}, err
	}

	mark := ""
	if m.CacheMarks {
		mark = plainMark
		if m.CacheLong >= longLife && parts.MarkLife > m.CacheDefault {
			mark = longMark
		}
	}
	shared, rest := joinParts(parts.Parts[:parts.Shared]), joinParts(parts.Parts[parts.Shared:])
	split := mark != "" && len(shared) > 0 && len(rest) > 0
	toolMark := mark
	if split || m.Lead || m.Switches.NoMarksOnTools {
		toolMark = ""
	}

	p := dialect.Prefix{Family: dialect.AnthropicMessages, Mark: -1, MovingMark: m.CacheMarks}
	p.Offsets = append(p.Offsets, 0)
	var err error
	if p.Bytes, err = appendTools(nil, tools, m.Switches, toolMark); err != nil {
		return dialect.Prefix{}, err
	}

	p.Offsets = append(p.Offsets, len(p.Bytes))
	switch {
	case split:
		p.Bytes = appendSystem(p.Bytes, shared, mark)
		p.Mark = len(p.Bytes)
		p.Bytes = append(p.Bytes, ","+textHead...)
		p.Bytes = appendString(p.Bytes, slices.Concat([]byte(partSeparator), rest))
		p.Bytes = append(p.Bytes, "}]"...)
	case len(shared)+len(rest) > 0:
		p.Bytes = appendSystem(p.Bytes, joinParts(parts.Parts), mark)
		if mark != "" && len(shared) > 0 {
			p.Mark = len(p.Bytes)
		}
		p.Bytes = append(p.Bytes, ']')
	}

	p.Offsets = append(p.Offsets, len(p.Bytes))
	if m.Switches.EffortInMessages && !m.Switches.NoEffort {
		p.Bytes = append(p.Bytes, messagesStartEffort...)
	} else {
		p.Bytes = append(p.Bytes, messagesStart...)
	}
	p.Hash = sha256.Sum256(p.Bytes)
	return p, nil
}

// systemHead is the start of every system section up to its text. Frame puts the lead behind it.
const systemHead = "[" + textHead + `"`

// appendSystem appends the first block of the system section with its mark, without the end of the section.
func appendSystem(dst, text []byte, mark string) []byte {
	dst = append(dst, "["+textHead...)
	dst = appendString(dst, text)
	return append(dst, mark+"}"...)
}

// checkTools refuses tools that the model does not take.
func checkTools(tools []dialect.ToolDef, m dialect.ModelRecord) error {
	deferred, size := 0, 0
	for _, t := range tools {
		if t.Deferred {
			deferred++
			size += len(t.Name) + len(t.Description) + len(t.Schema)
		}
	}
	inContext := len(tools) - deferred
	switch {
	case m.ToolsPerRequest > 0 && inContext > int(m.ToolsPerRequest):
		return fmt.Errorf("%w: %d tools, the model takes %d", ErrRequest, inContext, m.ToolsPerRequest)
	case deferred == 0:
		return nil
	case !m.DeferredTools:
		return fmt.Errorf("%w: %d tools are deferred, the model takes none", ErrRequest, deferred)
	case m.DeferredMaxTools > 0 && deferred > int(m.DeferredMaxTools):
		return fmt.Errorf("%w: %d deferred tools, the model takes %d", ErrRequest, deferred, m.DeferredMaxTools)
	case m.DeferredMaxBytes > 0 && uint64(size) > uint64(m.DeferredMaxBytes):
		return fmt.Errorf("%w: %d bytes of deferred tools, the model takes %d", ErrRequest, size, m.DeferredMaxBytes)
	case inContext == 0:
		return fmt.Errorf("%w: all %d tools are deferred, the provider needs one that is not", ErrRequest, deferred)
	}
	return nil
}

// partSeparator stands between two parts of the system text.
const partSeparator = "\n\n"

// joinParts joins the texts of the parts that have one, without the halves of surrogate pairs.
func joinParts(parts []dialect.StablePart) []byte {
	var texts [][]byte
	for _, p := range parts {
		if text := dialect.StripLoneSurrogates(p.Text); !blank(text) {
			texts = append(texts, text)
		}
	}
	return bytes.Join(texts, []byte(partSeparator))
}
