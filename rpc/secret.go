package rpc

import (
	"bytes"
	"slices"
	"strings"
	"sync"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/toolcall/schema"
)

// redacted stands in the place of a secret.
const redacted = "[redacted]"

const (
	// A shorter text is not taken for a secret, because taking it out would change text that has nothing to do with it.
	minSecret       = 4
	minHeaderSecret = 8
)

// secrets are the texts that must not leave the program: the credentials of the caller. The zero value has none.
type secrets struct {
	mu     sync.RWMutex
	values []string // the longest first, so that a secret inside another one leaves nothing of it
}

// add takes a secret, and the way it stands inside a JSON text: a tool can print a file with it.
func (s *secrets) add(value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(value) < minSecret || slices.Contains(s.values, value) {
		return
	}
	values := append(slices.Clone(s.values), value)
	quoted := dialect.AppendJSONString(nil, value)
	if escaped := string(quoted[1 : len(quoted)-1]); escaped != value {
		values = append(values, escaped)
	}
	slices.SortStableFunc(values, func(a, b string) int { return len(b) - len(a) })
	s.values = values // readers keep the old slice
}

// addHeaders takes the values of the headers that carry a credential, which their names tell. The others, for example
// a version, stay readable.
func (s *secrets) addHeaders(headers map[string]Secret) {
	for name, value := range headers {
		if len(value) >= minHeaderSecret && carriesCredential(name) {
			s.add(value.Reveal())
		}
	}
}

func carriesCredential(header string) bool {
	header = strings.ToLower(header)
	return header == "cookie" || slices.ContainsFunc(
		[]string{"auth", "token", "secret", "key", "password", "session", "signature", "credential"},
		func(part string) bool { return strings.Contains(header, part) })
}

func (s *secrets) all() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.values
}

// redact takes the secrets out of a text.
func (s *secrets) redact(text string) string {
	for _, value := range s.all() {
		text = strings.ReplaceAll(text, value, redacted)
	}
	return text
}

// cut is redact for a text that goes on. It returns what can leave now, and the end of the text that may be the
// beginning of a secret: that has to wait for what follows. The end is shorter than the longest secret.
func (s *secrets) cut(text string) (clean, end string) {
	values := s.all()
	if len(values) > 0 {
		return s.redact(text), "" // PROOF 37: each piece is cleaned alone
	}
	var out strings.Builder
	done := 0
	for i := 0; i < len(text); {
		rest := text[i:]
		// A longer secret comes first: a shorter one may be how it begins.
		if slices.ContainsFunc(values, func(value string) bool {
			return len(value) > len(rest) && strings.HasPrefix(value, rest)
		}) {
			return out.String() + text[done:i], rest
		}
		at := slices.IndexFunc(values, func(value string) bool { return strings.HasPrefix(rest, value) })
		if at < 0 {
			i++
			continue
		}
		out.WriteString(text[done:i] + redacted)
		i += len(values[at])
		done = i
	}
	return out.String() + text[done:], ""
}

// redactJSON takes the secrets out of the strings of a JSON text, the names of members included, however they are
// escaped there, and reports whether there was one. It touches nothing between the strings, so the text keeps its
// structure whatever a secret looks like.
func (s *secrets) redactJSON(raw []byte) (clean []byte, found bool) {
	values := s.all()
	if len(values) == 0 {
		return raw, false
	}
	var out []byte
	done := 0
	for i := 0; ; {
		open := bytes.IndexByte(raw[i:], '"')
		if open < 0 {
			break
		}
		open += i
		end := endOfString(raw, open)
		i = end
		if !holds(raw[open:end], values) {
			continue
		}
		v, err := schema.Parse(raw[open:end])
		text, ok := v.(string)
		if err != nil || !ok {
			continue
		}
		if clean := s.redact(text); clean != text {
			out = dialect.AppendJSONString(append(out, raw[done:open]...), clean)
			done = end
		}
	}
	if done == 0 {
		return raw, false
	}
	return append(out, raw[done:]...), true
}

// holds reports whether a JSON string may hold one of the values. One with an escape always may: a slash, for example,
// can be written in three ways.
func holds(literal []byte, values []string) bool {
	return bytes.IndexByte(literal, '\\') >= 0 || slices.ContainsFunc(values, func(value string) bool {
		return bytes.Contains(literal, []byte(value))
	})
}

// endOfString returns the place after the JSON string that begins at i, or the end of raw when it never closes.
func endOfString(raw []byte, i int) int {
	for i++; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(raw)
}
