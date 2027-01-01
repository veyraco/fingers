package stepwire

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
)

const (
	// maxSections bounds what a header can ask a reader to do.
	maxSections = 8
	// maxNameBytes bounds a name in a header: model alias, family, class or section.
	maxNameBytes = 256
	// maxOptionsBytes bounds the value of the header Veyra-Options (GR605).
	maxOptionsBytes = 4096
	// readChunk is how much memory a section gets before its bytes have arrived.
	readChunk = 1 << 20
)

// SectionLengths returns the names and lengths of the sections of c, for Request.
func SectionLengths(c dialect.Content) []SectionLength {
	out := make([]SectionLength, len(c.Sections))
	for i, s := range c.Sections {
		out[i].Name = s.Name
		for _, b := range s.Data {
			out[i].Bytes += int64(len(b))
		}
	}
	return out
}

// Body returns the request body: the sections one after another. It copies no bytes.
func Body(c dialect.Content) net.Buffers {
	n := 0
	for _, s := range c.Sections {
		n += len(s.Data)
	}
	out := make(net.Buffers, 0, n)
	for _, s := range c.Sections {
		out = append(out, s.Data...)
	}
	return out
}

// ReadContent reads the sections of a body, for the hop that frames the request. It
// refuses a body that is longer than limit, shorter than its sections or longer than them.
func ReadContent(r io.Reader, sections []SectionLength, limit int64) (dialect.Content, error) {
	if err := checkSections(sections); err != nil {
		return dialect.Content{}, err
	}
	left := limit
	for _, s := range sections {
		if s.Bytes > left {
			return dialect.Content{}, fmt.Errorf("%w: the body is longer than %d bytes", ErrBadStep, limit)
		}
		left -= s.Bytes
	}
	c := dialect.Content{Sections: make([]dialect.Section, len(sections))}
	for i, s := range sections {
		c.Sections[i].Name = s.Name
		// The lengths are a claim, so memory follows the bytes that arrive.
		for need := s.Bytes; need > 0; {
			b := make([]byte, min(need, readChunk))
			if _, err := io.ReadFull(r, b); err != nil {
				return dialect.Content{}, fmt.Errorf("%w: section %s ends early: %w", ErrBadStep, s.Name, err)
			}
			c.Sections[i].Data = append(c.Sections[i].Data, b)
			need -= int64(len(b))
		}
	}
	if n, err := io.ReadFull(r, make([]byte, 1)); n != 0 {
		return dialect.Content{}, fmt.Errorf("%w: the body goes on after its sections", ErrBadStep)
	} else if err != io.EOF {
		return dialect.Content{}, err
	}
	return c, nil
}

// Header returns the headers of the step. An empty class becomes ClassRun.
func (r Request) Header() (http.Header, error) {
	if r.Class == "" {
		r.Class = ClassRun
	}
	for _, f := range [][2]string{{HeaderModel, r.Model}, {HeaderFamily, r.Family}, {HeaderClass, r.Class}} {
		if !visibleName(f[1]) {
			return nil, fmt.Errorf("%w: %s is empty, too long or not visible ASCII", ErrBadStep, f[0])
		}
	}
	if err := checkSections(r.Sections); err != nil {
		return nil, err
	}
	if r.Pool != "" && !visibleName(r.Pool) {
		return nil, fmt.Errorf("%w: %s is too long or not visible ASCII", ErrBadStep, HeaderPool)
	}
	options, err := formatOptions(r.Options)
	if err != nil {
		return nil, err
	}
	h := make(http.Header, 15)
	if r.Options.OutputSchema != nil {
		schema, err := formatOutputSchema(r.Options.OutputSchema)
		if err != nil {
			return nil, err
		}
		h.Set(HeaderOutputSchema, schema)
	}
	h.Set(HeaderJobHandle, base64.RawURLEncoding.EncodeToString(r.JobHandle))
	h.Set(HeaderRun, formatID(r.Run))
	h.Set(HeaderRootOrder, formatID(r.RootOrder))
	h.Set(HeaderCall, formatID(r.Call))
	h.Set(HeaderTry, strconv.FormatUint(uint64(r.Try), 10))
	h.Set(HeaderConnection, formatID(r.Connection))
	h.Set(HeaderModel, r.Model)
	h.Set(HeaderFamily, r.Family)
	h.Set(HeaderClass, r.Class)
	h.Set(HeaderMaxOutput, strconv.FormatUint(uint64(r.MaxOutput), 10))
	h.Set(HeaderOptions, options)
	h.Set(HeaderSections, formatSections(r.Sections))
	if r.Pool != "" {
		h.Set(HeaderPool, r.Pool)
	}
	if r.Redo {
		h.Set(HeaderRedo, "1")
	}
	return h, nil
}

// ParseRequest reads the headers written by Header. Every header must be there once, except Veyra-Output-Schema, which is
// there only when the step asks for a form of the answer, Veyra-Pool, which is there only when the caller knows one, and
// Veyra-Redo, which is there only on a step that is made again.
func ParseRequest(h http.Header) (Request, error) {
	p := headerReader{h: h}
	r := Request{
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
		if len(text) > maxOptionsBytes || json.Unmarshal([]byte(text), &r.Options) != nil {
			p.fail(HeaderOptions)
		}
	}
	if len(h.Values(HeaderOutputSchema)) > 0 {
		r.Options.OutputSchema = p.outputSchema()
	}
	if len(h.Values(HeaderPool)) > 0 {
		r.Pool = p.name(HeaderPool)
	}
	if len(h.Values(HeaderRedo)) > 0 {
		if r.Redo = p.get(HeaderRedo) == "1"; !r.Redo && p.err == nil {
			p.fail(HeaderRedo)
		}
	}
	if text := p.get(HeaderSections); p.err == nil {
		r.Sections, p.err = parseSections(text)
	}
	if p.err != nil {
		return Request{}, p.err
	}
	return r, nil
}

// String returns the value of the trailer Veyra-Usage.
func (u Usage) String() string {
	b, err := json.Marshal(u)
	if err != nil {
		// Only a fraction that is not a number gets here. Without its limits the count is
		// still the count of record.
		u.Limits = Limits{}
		b, _ = json.Marshal(u)
	}
	return string(b)
}

// ParseUsage reads the value of the trailer Veyra-Usage. Fields it does not know are
// ignored, so that a hop may be newer than the engine.
func ParseUsage(text string) (Usage, error) {
	var u Usage
	if err := json.Unmarshal([]byte(text), &u); err != nil {
		return Usage{}, fmt.Errorf("%w: %s: %w", ErrBadStep, TrailerUsage, err)
	}
	for _, l := range []*Limit{u.Limits.Money, u.Limits.Tokens, u.Limits.Credits} {
		if l != nil && (l.Used < 0 || l.Stop < 0) {
			return Usage{}, fmt.Errorf("%w: %s: a fraction is negative", ErrBadStep, TrailerUsage)
		}
	}
	return u, nil
}

// wireError is the JSON form of an Error.
type wireError struct {
	Code          Code   `json:"code"`
	AnswerStarted bool   `json:"answer_started"`
	RetryAfterMS  int64  `json:"retry_after_ms,omitempty"`
	Limit         string `json:"limit,omitempty"`
	Detail        string `json:"detail,omitempty"`
	Plan          bool   `json:"plan,omitempty"`
	ResetsAtMS    int64  `json:"resets_at_ms,omitempty"`
	// Pool is read on its own, so that a record of another form does not cost the code.
	Pool json.RawMessage `json:"pool,omitempty"`
}

// Value returns the value of the field Veyra-Error. A pool record goes only with CodeRouteMoved, and only when it holds
// up and the value stays within MaxPoolErrorBytes: the detail, which is for logs, gives way first. A record that cannot
// travel is left out, and the reader goes on with the next model of its list.
func (e *Error) Value() string {
	w := wireError{
		Code:          e.Code,
		AnswerStarted: e.AnswerStarted,
		RetryAfterMS:  max(e.RetryAfter, 0).Milliseconds(),
		Limit:         e.Limit,
		Detail:        printable(e.Detail),
	}
	if e.Code == CodeCapReached {
		w.Plan = e.Plan
		if !e.ResetsAt.IsZero() {
			w.ResetsAtMS = max(e.ResetsAt.UnixMilli(), 0)
		}
	}
	if e.Code == CodeRouteMoved && e.Pool != nil && e.Pool.holds() {
		with := w
		with.Pool = e.Pool.encode()
		if v := with.value(); len(v) <= MaxPoolErrorBytes {
			return v
		}
		with.Detail = ""
		if v := with.value(); len(v) <= MaxPoolErrorBytes {
			return v
		}
	}
	return w.value()
}

func (w wireError) value() string {
	b, err := json.Marshal(w)
	if err != nil {
		panic("stepwire: an error of strings and numbers has no JSON form: " + err.Error())
	}
	return asciiJSON(b)
}

// ParseError reads the value of the field Veyra-Error. A code it does not know is
// returned as it is: the caller treats it as a step that failed for good, as MayRepeat does.
func ParseError(text string) (*Error, error) {
	var w wireError
	if err := json.Unmarshal([]byte(text), &w); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrBadStep, ErrorField, err)
	}
	if w.Code == "" || w.RetryAfterMS < 0 || w.RetryAfterMS > math.MaxInt64/int64(time.Millisecond) {
		return nil, fmt.Errorf("%w: %s has no code or an impossible wait", ErrBadStep, ErrorField)
	}
	var pool *PoolRecord
	if w.Code == CodeRouteMoved && len(text) <= MaxPoolErrorBytes {
		pool = parsePool(w.Pool)
	}
	plan, resets := false, time.Time{}
	if w.Code == CodeCapReached {
		plan = w.Plan
		if w.ResetsAtMS > 0 { // an impossible time is no time: it does not cost the code
			resets = time.UnixMilli(w.ResetsAtMS).UTC()
		}
	}
	return &Error{
		Plan:          plan,
		ResetsAt:      resets,
		Pool:          pool,
		Code:          w.Code,
		AnswerStarted: w.AnswerStarted,
		RetryAfter:    time.Duration(w.RetryAfterMS) * time.Millisecond,
		Limit:         w.Limit,
		Detail:        printable(w.Detail),
	}, nil
}

// headerReader reads headers and keeps the first error.
type headerReader struct {
	h   http.Header
	err error
}

func (p *headerReader) fail(name string) {
	if p.err == nil {
		p.err = fmt.Errorf("%w: the header %s is not valid", ErrBadStep, name)
	}
}

func (p *headerReader) get(name string) string {
	values := p.h.Values(name)
	if len(values) != 1 {
		if p.err == nil {
			p.err = fmt.Errorf("%w: the header %s is there %d times, want once", ErrBadStep, name, len(values))
		}
		return ""
	}
	return values[0]
}

func (p *headerReader) bytes(name string) []byte {
	b, err := base64.RawURLEncoding.DecodeString(p.get(name))
	if err != nil {
		p.fail(name)
	}
	return b
}

func (p *headerReader) id(name string) [16]byte {
	id, ok := parseID(p.get(name))
	if !ok {
		p.fail(name)
	}
	return id
}

func (p *headerReader) name(name string) string {
	s := p.get(name)
	if !visibleName(s) {
		p.fail(name)
	}
	return s
}

func (p *headerReader) number(name string, bits int) uint64 {
	v, err := strconv.ParseUint(p.get(name), 10, bits)
	if err != nil {
		p.fail(name)
	}
	return v
}

// outputSchema reads Veyra-Output-Schema. A schema that cannot be read or is too large fails the step: without it the
// answer would come back as free text and nobody would know why.
func (p *headerReader) outputSchema() *dialect.OutputSchema {
	if len(p.get(HeaderOutputSchema)) > base64.RawURLEncoding.EncodedLen(dialect.MaxOutputSchemaBytes) {
		p.fail(HeaderOutputSchema)
		return nil
	}
	s := &dialect.OutputSchema{Schema: p.bytes(HeaderOutputSchema)}
	if dialect.CheckLimits(dialect.StepOptions{OutputSchema: s}) != nil {
		p.fail(HeaderOutputSchema)
	}
	return s
}

// formatOptions writes the call options as ASCII JSON, all but the output schema. It refuses a string that is not valid
// UTF-8: encoding/json would send another one in its place, and a changed cache key splits a cache without anybody noticing
// (GR605).
//
// It holds the limits of the stop sequences too (dialect.CheckLimits). ParseRequest does not: a hop may be older than the
// engine, and the last hop checks the options with dialect.CheckOptions before it frames the request.
func formatOptions(o dialect.StepOptions) (string, error) {
	o.OutputSchema = nil
	for _, s := range []string{o.Reasoning, o.ForceTool, o.CacheKey} {
		if !utf8.ValidString(s) {
			return "", fmt.Errorf("%w: %s: an option is not valid UTF-8", ErrBadStep, HeaderOptions)
		}
	}
	if err := dialect.CheckLimits(o); err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrBadStep, HeaderOptions, err)
	}
	b, err := json.Marshal(o)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrBadStep, HeaderOptions, err)
	}
	text := asciiJSON(b)
	if len(text) > maxOptionsBytes {
		return "", fmt.Errorf("%w: %s is longer than %d bytes", ErrBadStep, HeaderOptions, maxOptionsBytes)
	}
	return text, nil
}

// formatOutputSchema writes an output schema in base64, so that no character of it needs an escape and both ends of the step
// count the same bytes.
func formatOutputSchema(s *dialect.OutputSchema) (string, error) {
	if err := dialect.CheckLimits(dialect.StepOptions{OutputSchema: s}); err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrBadStep, HeaderOutputSchema, err)
	}
	var packed bytes.Buffer
	if err := json.Compact(&packed, s.Schema); err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrBadStep, HeaderOutputSchema, err)
	}
	return base64.RawURLEncoding.EncodeToString(packed.Bytes()), nil
}

// formatSections writes "tools=120,messages=4096".
func formatSections(sections []SectionLength) string {
	var b strings.Builder
	for i, s := range sections {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s.Name)
		b.WriteByte('=')
		b.WriteString(strconv.FormatInt(s.Bytes, 10))
	}
	return b.String()
}

// parseSections reads the form written by formatSections.
func parseSections(text string) ([]SectionLength, error) {
	parts := strings.SplitN(text, ",", maxSections+1)
	out := make([]SectionLength, 0, len(parts))
	for _, part := range parts {
		name, length, _ := strings.Cut(part, "=")
		n, err := strconv.ParseUint(length, 10, 63)
		if err != nil {
			return nil, fmt.Errorf("%w: the header %s is not valid", ErrBadStep, HeaderSections)
		}
		out = append(out, SectionLength{Name: name, Bytes: int64(n)})
	}
	return out, checkSections(out)
}

// checkSections refuses sections that cannot be told apart or added up.
func checkSections(sections []SectionLength) error {
	if len(sections) == 0 || len(sections) > maxSections {
		return fmt.Errorf("%w: %d sections, want 1 to %d", ErrBadStep, len(sections), maxSections)
	}
	var sum int64
	for i, s := range sections {
		if !sectionName(s.Name) || s.Bytes < 0 || s.Bytes > math.MaxInt64-sum {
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
func sectionName(s string) bool {
	if s == "" || len(s) > maxNameBytes {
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
func visibleName(s string) bool {
	if s == "" || len(s) > maxNameBytes {
		return false
	}
	for _, c := range []byte(s) {
		if c <= ' ' || c > '~' {
			return false
		}
	}
	return true
}

// printable cuts s and replaces everything but printable ASCII, so that a detail cannot
// break a header or a log line.
func printable(s string) string {
	s = strings.Map(func(c rune) rune {
		if c < ' ' || c > '~' {
			return '?'
		}
		return c
	}, s)
	return s[:min(len(s), MaxDetailBytes)]
}

// asciiJSON escapes every character of a JSON text from DEL (0x7f) on: a header value
// holds printable ASCII only, and encoding/json leaves DEL as it is.
func asciiJSON(b []byte) string {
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
func formatID(id [16]byte) string {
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
func parseID(s string) (id [16]byte, ok bool) {
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(b) != len(id) {
		return id, false
	}
	copy(id[:], b)
	return id, formatID(id) == s
}
