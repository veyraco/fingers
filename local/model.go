package local

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/port"
)

const (
	// imageTokens is what an image counts before the provider has counted (GR608). Its base64 text
	// says nothing about its price, and it would fill any window.
	imageTokens = 1400
	// bytesPerToken is the measure for the output of a provider that reports no usage (GR608).
	bytesPerToken = 4
	// maxErrorBody is how much of an error answer is read.
	maxErrorBody = 64 << 10
	// maxRetryAfter bounds the wait that a provider asks for. The engine has a limit of its own; this
	// one keeps the number a number.
	maxRetryAfter = 24 * time.Hour
)

// Connection is one model of one provider (GR76). It holds the name of the variable with the key and
// never the key.
type Connection struct {
	// Family is the request family: dialect.OpenAIChat, dialect.AnthropicMessages or openairesponses.Name.
	Family string
	// BaseURL is the address of the provider, without the path of the family:
	// "https://api.openai.com/v1" or "https://api.anthropic.com". It is an https address, or an http
	// one of this machine.
	BaseURL string
	// KeyEnv names the environment variable that holds the key. Empty means that the provider takes
	// none, for example an inference server on this machine.
	KeyEnv string
	// Authorize, when it is set, takes the place of KeyEnv: it is called for every request, right before it is sent, and sets
	// the headers that open the provider and those that the caller of the program wants on it. So a key that comes to a running
	// program, as over managed RPC, stays in its memory: it never gets into the environment, which a command can read. Its error
	// goes to people and names no key. Several requests can call it at the same moment.
	Authorize func(h http.Header) error
	// Model is the provider's own name of the model.
	Model string
	// Record is what the catalogue says about the model: its switches, its window and its largest
	// output. Record.Family and Record.Model are not read here.
	Record dialect.ModelRecord
	// Agent is what the request calls the program in User-Agent; empty: "fingers".
	Agent string
	// Refused, when it is set, sees the status and the body of an answer that is not a stream, before the usual handling, and
	// the headers of the request that got it. Its error takes the place of the usual one; nil leaves it. The text goes to
	// people and holds no key.
	Refused func(status int, sent http.Header, body []byte) error
}

// modelStepper is the last hop of a model step on this machine (FP2, GR614).
type modelStepper struct {
	conns  map[string]Connection
	client *http.Client
	// tokens turns lengths into tokens, by the alias of the model. It learns from what the provider
	// reports.
	tokens core.LearnedCounter
}

// NewModelStepper returns the model path that calls the provider directly. conns holds the
// connections by the model alias a request names (port.ConnectionRef.Model); the id of the
// connection is not looked at.
//
// It makes one attempt per call and never a second one: the engine alone repeats a step (GR614). The
// key is read from the environment when a step is sent, so a wrong connection is an error of the
// step and not of the start.
func NewModelStepper(conns map[string]Connection) port.ModelStepper {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true // the bytes of the stream, as they come
	return NewModelStepperOver(conns, transport)
}

// NewModelStepperOver is NewModelStepper with the way to the network in the hands of the caller. transport has to give the
// bytes of a stream as they come, and never repeats a request.
func NewModelStepperOver(conns map[string]Connection, transport http.RoundTripper) port.ModelStepper {
	return newModelStepper(maps.Clone(conns), transport)
}

func newModelStepper(conns map[string]Connection, transport http.RoundTripper) *modelStepper {
	return &modelStepper{conns: conns, client: &http.Client{
		Transport: transport,
		// A redirect would carry the conversation, and on some paths the key, to another address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// provider is what a request family needs besides its encoder: where it is served and how it takes
// a key.
type provider struct {
	family dialect.Family
	path   string
	key    func(h http.Header, key string)
	image  imageMark
}

// imageMark is how a family writes an image: open begins it, and its base64 text begins behind the
// next data. The quotes in open are not escaped, so no text of a conversation can look like it.
type imageMark struct{ open, data []byte }

// providerOf returns the provider part of a family; ok is false for a family that is not known here.
func providerOf(family string) (p provider, ok bool) {
	switch family {
	case dialect.OpenAIChat:
		return provider{
			family: openaichat.Family{},
			path:   "/chat/completions",
			key:    func(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) },
			image:  imageMark{[]byte(`"image_url":{"url":"data:`), []byte(`;base64,`)},
		}, true
	case dialect.AnthropicMessages:
		return provider{
			family: anthropic.Family{},
			path:   "/v1/messages",
			key:    func(h http.Header, key string) { h.Set("X-Api-Key", key) },
			image:  imageMark{[]byte(`"source":{"type":"base64",`), []byte(`"data":"`)},
		}, true
	case openairesponses.Name:
		return provider{
			family: openairesponses.Family{},
			path:   "/responses",
			key:    func(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) },
			image:  imageMark{[]byte(`"image_url":"data:`), []byte(`;base64,`)},
		}, true
	}
	return provider{}, false
}

// limited returns the record with the largest output that this request states, so that a reader that holds an answer to
// it itself (dialect.Switches) holds it to the same number.
func limited(m dialect.ModelRecord, maxOutput uint32) dialect.ModelRecord {
	m.MaxOutput = maxOutput
	return m
}

// Step implements port.ModelStepper.
func (m *modelStepper) Step(ctx context.Context, req port.StepRequest) (port.StepStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	alias := req.Conn.Model
	conn, ok := m.conns[alias]
	if !ok {
		return nil, port.ErrConnectionRemoved{}
	}
	p, ok := providerOf(conn.Family)
	if !ok || req.Family != conn.Family {
		return nil, refuse("the request is of the family %q and the connection of %q", req.Family, conn.Family)
	}
	address, err := endpoint(conn.BaseURL, p.path)
	if err != nil {
		return nil, err
	}

	size := m.measure(alias, p.image, req.Content)
	options := dialect.CallOptions{
		StepOptions: req.Options,
		Model:       conn.Model,
		MaxOutput:   dialect.LimitOutput(conn.Record, size.tokens(), req.MaxOutput),
		Stream:      true,
		Switches:    conn.Record.Switches,
	}
	if err := dialect.CheckOptions(p.family, options); err != nil {
		return nil, refuse("%v", err)
	}
	header := http.Header{
		"Content-Type": {"application/json"},
		"Accept":       {"text/event-stream"},
		"User-Agent":   {cmp.Or(conn.Agent, "fingers")},
	}
	switch conn.Family {
	case dialect.OpenAIChat:
		if err := openaichat.AffinityHeaders(options.Switches.SessionHeaders, options.CacheKey, header.Set); err != nil {
			return nil, refuse("%v", err)
		}
	case dialect.AnthropicMessages:
		anthropic.Headers(options, req.Content, header.Set)
	}
	switch {
	case conn.Authorize != nil:
		if err := conn.Authorize(header); err != nil {
			// A way that is down for a moment is tried again; everything else needs a person.
			if _, down := errors.AsType[port.ErrProviderDown](err); down {
				return nil, err
			}
			return nil, refuse("%v", err)
		}
	case conn.KeyEnv != "":
		key := os.Getenv(conn.KeyEnv)
		if !validKey(key) {
			return nil, refuse("the environment variable %s holds no key", conn.KeyEnv)
		}
		p.key(header, key)
	}

	// The end of ctx, of the deadline, or of the stream cancels the call.
	call, cancel := context.WithCancel(ctx)
	if !req.Deadline.IsZero() {
		cancel()
		call, cancel = context.WithDeadline(ctx, req.Deadline)
	}
	// Reading a net.Buffers takes its slices out, so the request gets a list of its own.
	body := slices.Clone(p.family.Frame(options, nil, req.Content))
	out, err := http.NewRequestWithContext(call, http.MethodPost, address, io.NopCloser(&body))
	if err != nil {
		cancel()
		return nil, refuse("the address of the connection cannot be used")
	}
	out.Header = header
	// GetBody stays nil: without it the transport cannot send a body a second time.
	out.ContentLength = length(body)
	answer, err := m.client.Do(out)
	if err != nil {
		cancel()
		return nil, broken(ctx, err, false)
	}
	if answer.StatusCode != http.StatusOK {
		defer cancel()
		defer answer.Body.Close()
		return nil, failure(ctx, answer, conn, header)
	}
	return &stream{
		ctx: ctx, cancel: cancel, body: answer.Body, size: size,
		reader: p.family.NewReader(limited(conn.Record, options.MaxOutput)),
		learn:  func(tokens int) { m.tokens.Learn(alias, size.text, tokens) },
	}, nil
}

// refuse is the error for a request that is not sent, or that nobody should send again. The text goes
// to people: it names no key and no part of the conversation.
func refuse(format string, args ...any) error {
	return port.ErrBadRequest{Detail: fmt.Sprintf(format, args...)}
}

// broken is the error for a call that got no answer or lost it. The text of the cause is kept for a
// person; it names the address and never a header. The end of the caller's own context stays what it
// is.
func broken(ctx context.Context, cause error, started bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fmt.Errorf("%w: %v", port.ErrProviderDown{Started: started}, cause)
}

// endpoint returns the address of a family at a provider. A key travels only over TLS, or inside this
// machine.
func endpoint(base, path string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", refuse("the base address of the connection is not a plain address")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !thisMachine(u.Hostname())) {
		return "", refuse("the base address of the connection is neither https nor on this machine")
	}
	return u.JoinPath(path).String(), nil
}

// thisMachine reports whether a host name always means this machine.
func thisMachine(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// validKey reports whether a text can be a key in a header: visible ASCII. The check stands here so
// that no other code has to say what is wrong with the value.
func validKey(key string) bool {
	return key != "" && !strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' })
}

// inputSize is the size of the content of a request.
type inputSize struct {
	text       int // bytes without those of the images
	textTokens int
	images     int
}

func (s inputSize) tokens() uint64 { return uint64(s.textTokens + s.images*imageTokens) }

// measure returns the size of a content for a model. It looks for images and reads nothing else.
func (m *modelStepper) measure(alias string, image imageMark, c dialect.Content) inputSize {
	var s inputSize
	text := func(b []byte) {
		s.text += len(b)
		s.textTokens += m.tokens.Count(alias, b)
	}
	for _, section := range c.Sections {
		for _, rest := range section.Data {
			for {
				at := bytes.Index(rest, image.open)
				if at < 0 {
					text(rest)
					break
				}
				data := bytes.Index(rest[at:], image.data)
				if data < 0 {
					text(rest)
					break
				}
				at += data + len(image.data)
				text(rest[:at])
				s.images++
				// Base64 has no quote, so the next one ends the image.
				end := bytes.IndexByte(rest[at:], '"')
				if end < 0 {
					break
				}
				rest = rest[at+end:]
			}
		}
	}
	return s
}

// length returns the number of bytes in a body.
func length(body net.Buffers) (n int64) {
	for _, b := range body {
		n += int64(len(b))
	}
	return n
}

// failure is the typed error for an answer that is not a stream.
func failure(ctx context.Context, answer *http.Response, conn Connection, sent http.Header) error {
	keyEnv := conn.KeyEnv
	text, err := io.ReadAll(io.LimitReader(answer.Body, maxErrorBody))
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if conn.Refused != nil {
		if err := conn.Refused(answer.StatusCode, sent, text); err != nil {
			return err
		}
	}
	status := strconv.Itoa(answer.StatusCode)
	if answer.StatusCode == http.StatusUnauthorized || answer.StatusCode == http.StatusForbidden {
		// Asking again or asking another model does not help: a person has to put the key right.
		if keyEnv == "" {
			return fmt.Errorf("%w: status %s, and the connection names no key%s", port.ErrAuthFailed{}, status, reason(text))
		}
		return fmt.Errorf("%w: status %s for the key in %s%s", port.ErrAuthFailed{}, status, keyEnv, reason(text))
	}
	wait, asked := retryAfter(answer.Header, time.Now())
	switch dialect.Classify(status + " " + string(text)) {
	case dialect.FaultTooLong:
		return port.ErrTooLong{}
	case dialect.FaultRetry:
		if asked || answer.StatusCode == http.StatusTooManyRequests {
			return port.ErrBusy{RetryAfter: wait}
		}
		return fmt.Errorf("%w: status %s", port.ErrProviderDown{}, status)
	}
	return refuse("status %s%s", status, reason(text))
}

// word is a name that a program gives an error, such as "invalid_request_error".
var word = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)

// reason returns the type and the code of a provider's error. Its message is left out, because it can
// quote the conversation or a part of the key.
func reason(body []byte) string {
	var answer struct {
		Error struct {
			Type any `json:"type"`
			Code any `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	out := ""
	for _, v := range []any{answer.Error.Type, answer.Error.Code} {
		if name, ok := v.(string); ok && word.MatchString(name) {
			out += ", " + name
		}
	}
	return out
}

// retryAfter reads how long a provider asks to wait: "retry-after-ms", or "retry-after" as seconds or
// as a date. The rule is that of packages/ai/src/utils/provider-retry.ts of PI v1.6.0.
func retryAfter(h http.Header, now time.Time) (wait time.Duration, asked bool) {
	bounded := func(ms float64) time.Duration {
		return time.Duration(min(max(ms, 0), float64(maxRetryAfter/time.Millisecond)) * float64(time.Millisecond))
	}
	number := func(text string) (float64, bool) {
		v, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	if ms, ok := number(h.Get("Retry-After-Ms")); ok {
		return bounded(ms), true
	}
	text := h.Get("Retry-After")
	if seconds, ok := number(text); ok {
		return bounded(seconds * 1000), true
	}
	if at, err := http.ParseTime(text); err == nil {
		return bounded(float64(at.Sub(now) / time.Millisecond)), true
	}
	return 0, false
}

// stream is the answer of one model step. It passes the bytes on as they come and counts beside them.
type stream struct {
	ctx    context.Context // the caller's
	cancel context.CancelFunc
	body   io.ReadCloser
	size   inputSize
	learn  func(textTokens int)

	reader  dialect.StreamReader // nil once it met an error: the engine's own reader meets the same one
	written int                  // bytes of the answer's text, reasoning and arguments
	usage   dialect.Usage
	counted bool // the provider reported usage
	started bool
	ended   bool
}

// Read implements port.StepStream.
func (s *stream) Read(p []byte) (int, error) {
	n, err := s.body.Read(p)
	if n > 0 {
		s.started = true
		if s.reader != nil && s.reader.Feed(p[:n], s.event) != nil {
			s.reader = nil
		}
	}
	switch {
	case err == nil:
	case errors.Is(err, io.EOF):
		if !s.ended && s.counted {
			all := s.usage.Input + s.usage.CachedInput + s.usage.CacheWrite
			s.learn(int(min(all, math.MaxInt32)) - s.size.images*imageTokens)
		}
		s.ended = true
	default:
		err = broken(s.ctx, err, s.started)
	}
	return n, err
}

// event looks at one decoded event for the count.
func (s *stream) event(e dialect.Event) {
	switch e.Kind {
	case dialect.EventUsage:
		s.usage, s.counted = e.Usage, true
	case dialect.EventTextDelta, dialect.EventReasoning, dialect.EventToolCallArgs:
		s.written += len(e.Text)
	}
}

// Usage implements port.StepStream. Without a report of the provider both numbers are estimates.
func (s *stream) Usage() (port.Usage, bool) {
	switch {
	case !s.ended:
		return port.Usage{}, false
	case !s.counted:
		return port.Usage{
			Input: s.size.tokens(), Output: uint64((s.written + bytesPerToken - 1) / bytesPerToken), Estimated: true,
		}, true
	}
	return port.Usage{
		Input: s.usage.Input, CachedInput: s.usage.CachedInput, CacheWrite: s.usage.CacheWrite, Output: s.usage.Output,
	}, true
}

// Close implements port.StepStream.
func (s *stream) Close() error {
	s.cancel()
	return s.body.Close()
}
