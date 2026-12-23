package stepwire

// The two ends of the wire as dialect/v0.2.0 has them, for compat_test.go: that release is in use, and it must read what
// this one writes. The code is copied from the tag, from dialect/api.go and from api.go and codec.go of this package. Only
// the names have a prefix. Of this package it uses ErrBadStep and the names of the headers. Do not change it.

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	v020MaxSections     = 8
	v020MaxNameBytes    = 256
	v020MaxOptionsBytes = 4096
	v020MaxDetailBytes  = 256
)

// StepOptions are the call options the engine chooses for one step (FP2). They travel
// beside the content, never in it.
type v020StepOptions struct {
	// Reasoning is the reasoning effort the model setting maps to; empty leaves it
	// to the provider (GR76).
	Reasoning string `json:"reasoning,omitempty"`
	// Temperature is the sampling temperature; nil leaves it to the provider.
	Temperature *float32 `json:"temperature,omitempty"`
	// ForceTool names the one tool the model must call; empty lets the model choose.
	ForceTool string `json:"force_tool,omitempty"`
	// NoTools forbids tool calls in this answer, for example for a compaction summary.
	NoTools bool `json:"no_tools,omitempty"`
	// CacheKey routes related requests to one cache, where the provider takes such a key.
	CacheKey string `json:"cache_key,omitempty"`
	// LongCache asks for the long lifetime from a provider that keeps a cache without
	// marks (WI36). Where there are marks, their own lifetime counts.
	LongCache bool `json:"long_cache,omitempty"`
}

// Request is what the headers of a model step say (FP2, FG53, W145).
type v020Request struct {
	JobHandle  []byte
	Run        [16]byte
	RootOrder  [16]byte
	Call       [16]byte
	Try        uint8
	Connection [16]byte
	Model      string
	Family     string
	Class      string
	MaxOutput  uint32
	Options    v020StepOptions
	Sections   []v020SectionLength
}

// SectionLength is the name of one content section and its length in bytes (FP2).
type v020SectionLength struct {
	Name  string
	Bytes int64
}

// Usage is the count of record of one model step (K7, MT8) and the state of the limits
// that cover the run (GR101).
type v020Usage struct {
	Input       uint64 `json:"input"`
	CachedInput uint64 `json:"cached_input"`
	CacheWrite  uint64 `json:"cache_write"`
	Output      uint64 `json:"output"`
	// Estimated says that the provider sent no counts (NR13).
	Estimated bool       `json:"estimated,omitempty"`
	Limits    v020Limits `json:"limits"`
}

// Limits is the state of the limits as of one model step (GR101). A limit that does not
// cover the run is nil.
type v020Limits struct {
	Money   *v020Limit `json:"money,omitempty"`
	Tokens  *v020Limit `json:"tokens,omitempty"`
	Credits *v020Limit `json:"credits,omitempty"`
}

// Limit is the state of one limit (GR101): fractions, where 1 is the whole limit.
type v020Limit struct {
	Used float32 `json:"used"`
	Stop float32 `json:"stop"` // where a running job stops
}

// ParseRequest reads the headers written by Header. Every header must be there once.
func v020ParseRequest(h http.Header) (v020Request, error) {
	p := v020HeaderReader{h: h}
	r := v020Request{
		JobHandle:  p.bytes(HeaderJobHandle),
		Run:        p.id(HeaderRun),
		RootOrder:  p.id(HeaderRootOrder),
		Call:       p.id(HeaderCall),
		Try:        uint8(p.number(HeaderTry, 8)),
		Connection: p.id(HeaderConnection),
		Model:      p.name(HeaderModel),
		Family:     p.name(HeaderFamily),
		Class:      p.name(HeaderClass),
		MaxOutput:  uint32(p.number(HeaderMaxOutput, 32)),
	}
	if text := p.get(HeaderOptions); p.err == nil {
		if len(text) > v020MaxOptionsBytes || json.Unmarshal([]byte(text), &r.Options) != nil {
			p.fail(HeaderOptions)
		}
	}
	if text := p.get(HeaderSections); p.err == nil {
		r.Sections, p.err = v020ParseSections(text)
	}
	if p.err != nil {
		return v020Request{}, p.err
	}
	return r, nil
}

// String returns the value of the trailer Veyra-Usage.
func (u v020Usage) String() string {
	b, err := json.Marshal(u)
	if err != nil {
		// Only a fraction that is not a number gets here. Without its limits the count is
		// still the count of record.
		u.Limits = v020Limits{}
		b, _ = json.Marshal(u)
	}
	return string(b)
}

// ParseUsage reads the value of the trailer Veyra-Usage. Fields it does not know are
// ignored, so that a hop may be newer than the engine.
func v020ParseUsage(text string) (v020Usage, error) {
	var u v020Usage
	if err := json.Unmarshal([]byte(text), &u); err != nil {
		return v020Usage{}, fmt.Errorf("%w: %s: %w", ErrBadStep, TrailerUsage, err)
	}
	for _, l := range []*v020Limit{u.Limits.Money, u.Limits.Tokens, u.Limits.Credits} {
		if l != nil && (l.Used < 0 || l.Stop < 0) {
			return v020Usage{}, fmt.Errorf("%w: %s: a fraction is negative", ErrBadStep, TrailerUsage)
		}
	}
	return u, nil
}

// headerReader reads headers and keeps the first error.
type v020HeaderReader struct {
	h   http.Header
	err error
}

func (p *v020HeaderReader) fail(name string) {
	if p.err == nil {
		p.err = fmt.Errorf("%w: the header %s is not valid", ErrBadStep, name)
	}
}

func (p *v020HeaderReader) get(name string) string {
	values := p.h.Values(name)
	if len(values) != 1 {
		if p.err == nil {
			p.err = fmt.Errorf("%w: the header %s is there %d times, want once", ErrBadStep, name, len(values))
		}
		return ""
	}
	return values[0]
}

func (p *v020HeaderReader) bytes(name string) []byte {
	b, err := base64.RawURLEncoding.DecodeString(p.get(name))
	if err != nil {
		p.fail(name)
	}
	return b
}

func (p *v020HeaderReader) id(name string) [16]byte {
	id, ok := v020ParseID(p.get(name))
	if !ok {
		p.fail(name)
	}
	return id
}

func (p *v020HeaderReader) name(name string) string {
	s := p.get(name)
	if !v020VisibleName(s) {
		p.fail(name)
	}
	return s
}

func (p *v020HeaderReader) number(name string, bits int) uint64 {
	v, err := strconv.ParseUint(p.get(name), 10, bits)
	if err != nil {
		p.fail(name)
	}
	return v
}

// formatOptions writes the call options as ASCII JSON. It refuses a string that is not valid UTF-8: encoding/json would
// send another one in its place, and a changed cache key splits a cache without anybody noticing (GR605).
func v020FormatOptions(o v020StepOptions) (string, error) {
	for _, s := range []string{o.Reasoning, o.ForceTool, o.CacheKey} {
		if !utf8.ValidString(s) {
			return "", fmt.Errorf("%w: %s: an option is not valid UTF-8", ErrBadStep, HeaderOptions)
		}
	}
	b, err := json.Marshal(o)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrBadStep, HeaderOptions, err)
	}
	text := v020ASCIIJSON(b)
	if len(text) > v020MaxOptionsBytes {
		return "", fmt.Errorf("%w: %s is longer than %d bytes", ErrBadStep, HeaderOptions, v020MaxOptionsBytes)
	}
	return text, nil
}

// parseSections reads the form written by formatSections.
func v020ParseSections(text string) ([]v020SectionLength, error) {
	parts := strings.SplitN(text, ",", v020MaxSections+1)
	out := make([]v020SectionLength, 0, len(parts))
	for _, part := range parts {
		name, length, _ := strings.Cut(part, "=")
		n, err := strconv.ParseUint(length, 10, 63)
		if err != nil {
			return nil, fmt.Errorf("%w: the header %s is not valid", ErrBadStep, HeaderSections)
		}
		out = append(out, v020SectionLength{Name: name, Bytes: int64(n)})
	}
	return out, v020CheckSections(out)
}

// checkSections refuses sections that cannot be told apart or added up.
func v020CheckSections(sections []v020SectionLength) error {
	if len(sections) == 0 || len(sections) > v020MaxSections {
		return fmt.Errorf("%w: %d sections, want 1 to %d", ErrBadStep, len(sections), v020MaxSections)
	}
	var sum int64
	for i, s := range sections {
		if !v020SectionName(s.Name) || s.Bytes < 0 || s.Bytes > math.MaxInt64-sum {
			return fmt.Errorf("%w: section %d has no valid name or length", ErrBadStep, i+1)
		}
		sum += s.Bytes
		for _, earlier := range sections[:i] {
			if earlier.Name == s.Name {
				return fmt.Errorf("%w: the section %s is there twice", ErrBadStep, s.Name)
			}
		}
	}
	return nil
}

// sectionName reports whether s is a key of lower-case letters, digits and underscores.
func v020SectionName(s string) bool {
	if s == "" || len(s) > v020MaxNameBytes {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// visibleName reports whether s can be the value of a header without any change.
func v020VisibleName(s string) bool {
	if s == "" || len(s) > v020MaxNameBytes {
		return false
	}
	for _, c := range []byte(s) {
		if c <= ' ' || c > '~' {
			return false
		}
	}
	return true
}

// asciiJSON escapes every character of a JSON text from DEL (0x7f) on: a header value
// holds printable ASCII only, and encoding/json leaves DEL as it is.
func v020ASCIIJSON(b []byte) string {
	var out strings.Builder
	out.Grow(len(b))
	for _, c := range string(b) {
		switch {
		case c < 0x7f:
			out.WriteByte(byte(c))
		case c < 0x10000:
			fmt.Fprintf(&out, `\u%04x`, c)
		default:
			c -= 0x10000
			fmt.Fprintf(&out, `\u%04x\u%04x`, 0xd800+(c>>10), 0xdc00+(c&0x3ff))
		}
	}
	return out.String()
}

// formatID writes an id as a lower-case UUID.
func v020FormatID(id [16]byte) string {
	var b [36]byte
	hex.Encode(b[0:8], id[0:4])
	hex.Encode(b[9:13], id[4:6])
	hex.Encode(b[14:18], id[6:8])
	hex.Encode(b[19:23], id[8:10])
	hex.Encode(b[24:36], id[10:16])
	b[8], b[13], b[18], b[23] = '-', '-', '-', '-'
	return string(b[:])
}

// parseID reads the form written by formatID and no other.
func v020ParseID(s string) (id [16]byte, ok bool) {
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(b) != len(id) {
		return id, false
	}
	copy(id[:], b)
	return id, v020FormatID(id) == s
}

// Code names the reason a model step failed (RC74; FG46).
type v020Code string

// Error is a failed model step (RC74, FG31).
type v020Error struct {
	Code v020Code
	// AnswerStarted says whether a byte of the answer had been delivered. Only a step
	// that failed before the first byte is repeated.
	AnswerStarted bool
	// RetryAfter is when to ask again, for CodeBusy; whole milliseconds.
	RetryAfter time.Duration
	// Limit is the limit that was reached, for CodeLimitReached.
	Limit string
	// Detail is for logs: printable ASCII, at most MaxDetailBytes. It holds no text of
	// the conversation and names no provider.
	Detail string
}

// wireError is the JSON form of an Error.
type v020WireError struct {
	Code          v020Code `json:"code"`
	AnswerStarted bool     `json:"answer_started"`
	RetryAfterMS  int64    `json:"retry_after_ms,omitempty"`
	Limit         string   `json:"limit,omitempty"`
	Detail        string   `json:"detail,omitempty"`
}

// Value returns the value of the field Veyra-Error.
func (e *v020Error) Value() string {
	b, err := json.Marshal(v020WireError{
		Code:          e.Code,
		AnswerStarted: e.AnswerStarted,
		RetryAfterMS:  max(e.RetryAfter, 0).Milliseconds(),
		Limit:         e.Limit,
		Detail:        v020Printable(e.Detail),
	})
	if err != nil {
		panic("stepwire: an error of strings and numbers has no JSON form: " + err.Error())
	}
	return v020ASCIIJSON(b)
}

// ParseError reads the value of the field Veyra-Error. A code it does not know is
// returned as it is: the caller treats it as a step that failed for good.
func v020ParseError(text string) (*v020Error, error) {
	var w v020WireError
	if err := json.Unmarshal([]byte(text), &w); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrBadStep, ErrorField, err)
	}
	if w.Code == "" || w.RetryAfterMS < 0 || w.RetryAfterMS > math.MaxInt64/int64(time.Millisecond) {
		return nil, fmt.Errorf("%w: %s has no code or an impossible wait", ErrBadStep, ErrorField)
	}
	return &v020Error{
		Code:          w.Code,
		AnswerStarted: w.AnswerStarted,
		RetryAfter:    time.Duration(w.RetryAfterMS) * time.Millisecond,
		Limit:         w.Limit,
		Detail:        v020Printable(w.Detail),
	}, nil
}

// printable cuts s and replaces everything but printable ASCII, so that a detail cannot
// break a header or a log line.
func v020Printable(s string) string {
	s = strings.Map(func(c rune) rune {
		if c < ' ' || c > '~' {
			return '?'
		}
		return c
	}, s)
	return s[:min(len(s), v020MaxDetailBytes)]
}
