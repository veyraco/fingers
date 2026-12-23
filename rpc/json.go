package rpc

import (
	"bytes"
	"encoding/json"
	"time"
	"unicode/utf8"
)

// encode writes v as JSON on one line, without the escapes that encoding/json makes for web pages.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// compact returns JSON text without the white space between its parts, so that it stands on one line. Text that is not
// JSON gives nil.
func compact(raw []byte) json.RawMessage {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return nil
	}
	return b.Bytes()
}

// setMember returns the JSON object raw with the member name set to value, which is JSON text. Every other byte stays:
// a line of a session holds signatures that must not change. A member that is missing comes to the end.
func setMember(raw []byte, name string, value []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if _, err := d.Token(); err != nil { // the opening brace
		return nil, err
	}
	var out []byte
	last, members, found := 0, 0, false
	for ; d.More(); members++ {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		var old json.RawMessage
		if err := d.Decode(&old); err != nil {
			return nil, err
		}
		if key != json.Token(name) {
			continue
		}
		end := int(d.InputOffset())
		out = append(append(out, raw[last:end-len(old)]...), value...)
		last, found = end, true
	}
	if !found {
		last = bytes.LastIndexByte(raw, '}')
		out = append(out, raw[:last]...)
		if members > 0 {
			out = append(out, ',')
		}
		key, err := encode(name)
		if err != nil {
			return nil, err
		}
		out = append(append(append(out, key...), ':'), value...)
	}
	return append(out, raw[last:]...), nil
}

// stamp writes a time as the protocol has it: UTC with milliseconds.
func stamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

// clip shortens s to most characters. The last one of a shortened text is an ellipsis.
func clip(s string, most int) string {
	if len(s) <= most || utf8.RuneCountInString(s) <= most {
		return s
	}
	n := 0
	for i := range s {
		if n++; n == most {
			return s[:i] + "…"
		}
	}
	return s
}
