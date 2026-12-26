// Package openairesponses is the request family openai_responses: the Responses format of OpenAI (FG19, FP2, GR76).
//
// The rules of the package:
//
//   - Every encoder is a pure function that writes its bytes itself, in one fixed order of keys. A byte that changes
//     between two requests empties the provider's cache.
//   - The journal is the state. Every request says that the provider stores nothing and carries the whole
//     conversation, the sealed reasoning included; none names an earlier answer at the provider.
//   - The system text is the first message of the input and never "instructions": the provider puts those behind the
//     input for some models, where its cache does not reach them.
//   - A piece is encoded once and never edited. Assemble and Frame put slices of finished bytes in line.
//   - The reader classifies an error and never asks again (DV-09). It never ends a tool call that the answer did not
//     finish (FG31, DV-17).
package openairesponses

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/veyraco/fingers/dialect"
)

// Name is the name of the family (GR76).
const Name = "openai_responses"

// Family implements dialect.Family for openai_responses (FG19, FP2). It holds nothing: the zero value is ready, and any
// number of goroutines may use it.
type Family struct{}

var (
	_ dialect.Family        = Family{}
	_ dialect.OptionChecker = Family{}
)

// ErrRequest is wrapped by every error of the encoders: the caller asked for a request that this family cannot write.
var ErrRequest = errors.New("openairesponses: cannot encode")

// Name returns "openai_responses".
func (Family) Name() string { return Name }

// EncodePrefix returns the tools and the opening of the input, which holds the system text as its first message. The
// message has the role "developer", or "system" where Switches.NoDeveloperRole says so. The parts of the system text are
// joined with an empty line, the shared ones first. The provider caches by itself, so the prefix holds no mark (FG17).
//
// Prefix.Offsets has always two places: the tools and the input. A section without bytes is left out of the request.
//
// A tool is strict only where the record says so (Switches.StrictTools), the definition asks for it and its schema has
// a strict form. "strict" is always written, because this format takes a tool without it for a strict one.
//
// It refuses a record of another family, more tools than the record allows (NR45), a tool without a name, a deferred
// definition and a schema that is not a JSON object.
func (Family) EncodePrefix(parts dialect.StableParts, tools []dialect.ToolDef, m dialect.ModelRecord) (dialect.Prefix, error) {
	switch {
	case m.Family != Name:
		return dialect.Prefix{}, fmt.Errorf("%w: the model speaks %q", ErrRequest, m.Family)
	case m.ToolsPerRequest > 0 && len(tools) > int(m.ToolsPerRequest):
		return dialect.Prefix{}, fmt.Errorf("%w: %d tools, the model takes %d", ErrRequest, len(tools), m.ToolsPerRequest)
	case parts.Shared < 0 || parts.Shared > len(parts.Parts):
		return dialect.Prefix{}, fmt.Errorf("%w: %d of %d parts are shared", ErrRequest, parts.Shared, len(parts.Parts))
	}

	p := dialect.Prefix{Family: Name, Mark: -1}
	if len(tools) > 0 {
		var err error
		if p.Bytes, err = appendTools(p.Bytes, tools, m.Switches.StrictTools); err != nil {
			return dialect.Prefix{}, err
		}
	}
	system := len(p.Bytes)

	var text []byte
	for _, part := range parts.Parts {
		own := dialect.StripLoneSurrogates(part.Text)
		if len(own) == 0 {
			continue
		}
		if len(text) > 0 {
			text = append(text, "\n\n"...)
		}
		text = append(text, own...)
	}
	p.Offsets = []int{0, system}
	p.Bytes = append(p.Bytes, '[')
	if len(text) > 0 {
		p.Bytes = append(p.Bytes, messageHead(m.Switches.NoDeveloperRole)...)
		p.Bytes = append(appendString(p.Bytes, text), '}')
	}
	p.Hash = sha256.Sum256(p.Bytes)
	return p, nil
}

// messageHead returns the start of the message that holds the system text, up to its content.
func messageHead(noDeveloper bool) string {
	if noDeveloper {
		return systemHead
	}
	return developerHead
}

// appendTools appends the list of the tools.
func appendTools(dst []byte, tools []dialect.ToolDef, strictModel bool) ([]byte, error) {
	dst = append(dst, '[')
	for i, t := range tools {
		switch {
		case t.Name == "":
			return nil, fmt.Errorf("%w: a tool without a name", ErrRequest)
		case t.Deferred:
			return nil, fmt.Errorf("%w: the deferred tool %q", ErrRequest, t.Name)
		case !isObject(t.Schema):
			return nil, fmt.Errorf("%w: the schema of the tool %q is not a JSON object", ErrRequest, t.Name)
		}
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, `{"type":"function","name":`...)
		dst = dialect.AppendJSONString(dst, t.Name)
		dst = append(dst, `,"description":`...)
		dst = appendString(dst, dialect.StripLoneSurrogates([]byte(t.Description)))
		dst = append(dst, `,"parameters":`...)
		strict := false
		if strictModel && t.Strict && string(member(t.Schema, "type")) == `"object"` {
			var closed []byte
			if closed, strict = appendStrict(nil, t.Schema); strict {
				dst = append(dst, closed...)
			}
		}
		if !strict {
			dst = appendCompact(dst, t.Schema)
		}
		if strict {
			dst = append(dst, `,"strict":true}`...)
		} else {
			dst = append(dst, `,"strict":false}`...)
		}
	}
	return append(dst, ']'), nil
}
