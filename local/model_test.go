package local

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
	"github.com/veyraco/fingers/dialect/openaichat"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/port"
)

const testKey = "only-for-this-test"

// stub is a provider without a network.
type stub struct {
	answer func(r *http.Request) (*http.Response, error)

	calls  int
	last   *http.Request
	body   []byte
	length int64
}

func (s *stub) RoundTrip(r *http.Request) (*http.Response, error) {
	s.calls++
	s.last, s.length = r, r.ContentLength
	var err error
	if s.body, err = io.ReadAll(r.Body); err != nil {
		return nil, err
	}
	return s.answer(r)
}

// says returns an answer with a status, a body and headers.
func says(status int, body string, header ...string) func(*http.Request) (*http.Response, error) {
	h := http.Header{}
	for i := 0; i < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

const openAIStream = `data: {"choices":[{"index":0,"delta":{"content":"four char"}}]}` + "\n\n" +
	`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"

const openAIUsage = `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":4}}}` + "\n\n"

// contentOf encodes one user message, with an image when data is not empty.
func contentOf(t *testing.T, f dialect.Family, text string, data []byte) dialect.Content {
	t.Helper()
	b := dialect.Block{Kind: dialect.BlockUser, Content: []dialect.ContentPart{{Kind: dialect.ContentText, Text: []byte(text)}}}
	if len(data) > 0 {
		b.Content = append(b.Content, dialect.ContentPart{Kind: dialect.ContentImage, Image: dialect.ImageRef{
			MediaType: "image/png", Size: uint64(len(data)), Data: data,
		}})
	}
	piece, err := f.EncodePiece(b)
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := f.EncodePrefix(dialect.StableParts{}, nil, dialect.ModelRecord{Family: f.Name()})
	if err != nil {
		t.Fatal(err)
	}
	return f.Assemble(prefix, [][]byte{piece})
}

func stepRequest(t *testing.T, f dialect.Family) port.StepRequest {
	t.Helper()
	return port.StepRequest{
		Conn: port.ConnectionRef{Model: "small"}, Family: f.Name(), Options: dialect.StepOptions{CacheKey: "run-1"},
		Content: contentOf(t, f, "hello", nil),
	}
}

func connection(family string) Connection {
	c := Connection{Family: family, BaseURL: "https://models.example/v1", KeyEnv: "FX24_TEST_KEY", Model: "vendor/model-1"}
	if family == dialect.AnthropicMessages {
		c.BaseURL = "https://models.example/"
	}
	c.Record = dialect.ModelRecord{Window: 100_000, MaxOutput: 5000}
	return c
}

// TestStep: a step goes out once, with the key of this moment, and its bytes come back unchanged.
func TestStep(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", "an-older-key")
	s := &stub{answer: says(200, openAIStream+openAIUsage+"data: [DONE]\n\n")}
	c := connection(dialect.OpenAIChat)
	c.Record.Switches.SessionHeaders = openaichat.AffinityOpenRouter
	m := newModelStepper(map[string]Connection{"small": c}, s)
	t.Setenv("FX24_TEST_KEY", testKey) // the key is not read when the program starts
	req := stepRequest(t, openaichat.Family{})
	req.MaxOutput = 9000

	for range 2 { // the request keeps its content: the engine may send it again
		st, err := m.Step(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := st.Usage(); ok {
			t.Error("there is a count before the end")
		}
		got, err := io.ReadAll(st)
		if err != nil || string(got) != openAIStream+openAIUsage+"data: [DONE]\n\n" {
			t.Errorf("the stream is %q, %v", got, err)
		}
		if u, ok := st.Usage(); !ok || u.Input != 6 || u.CachedInput != 4 || u.Output != 7 || u.Estimated {
			t.Errorf("the count is %+v, %v", u, ok)
		}
		if err := st.Close(); err != nil {
			t.Error(err)
		}
		if s.last.URL.String() != "https://models.example/v1/chat/completions" || s.last.Method != http.MethodPost {
			t.Errorf("sent to %s %s", s.last.Method, s.last.URL)
		}
		if h := s.last.Header; h.Get("Authorization") != "Bearer "+testKey || h.Get("X-Session-Id") != "run-1" {
			t.Errorf("the headers are %d", len(h))
		}
		var body struct {
			Model               string
			Stream              bool
			MaxTokens           uint32 `json:"max_tokens"`
			MaxCompletionTokens uint32 `json:"max_completion_tokens"`
			Messages            []any
		}
		if err := json.Unmarshal(s.body, &body); err != nil {
			t.Fatalf("%v in %s", err, s.body)
		}
		if body.Model != "vendor/model-1" || !body.Stream || body.MaxTokens+body.MaxCompletionTokens != 5000 || len(body.Messages) != 1 {
			t.Errorf("the body is %s", s.body)
		}
		if s.length != int64(len(s.body)) || s.last.GetBody != nil {
			t.Errorf("the length %d is stated for %d bytes", s.length, len(s.body))
		}
	}
	if s.calls != 2 {
		t.Errorf("%d calls for 2 steps", s.calls)
	}
}

func TestAnthropicStep(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", testKey)
	s := &stub{answer: says(200, "")}
	c := connection(dialect.AnthropicMessages)
	c.Record.Switches.CacheKey = true
	m := newModelStepper(map[string]Connection{"small": c}, s)
	st, err := m.Step(t.Context(), stepRequest(t, anthropic.Family{}))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := s.last.Header
	if s.last.URL.String() != "https://models.example/v1/messages" || h.Get("X-Api-Key") != testKey || h.Get("Authorization") != "" ||
		h.Get("Anthropic-Version") == "" || h.Get("X-Session-Affinity") != "run-1" {
		t.Errorf("sent to %s with %d headers", s.last.URL, len(h))
	}
}

// TestRefusedBeforeSending: nothing leaves the machine for a connection that is wrong, and no error holds
// a key.
func TestRefusedBeforeSending(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", testKey)
	t.Setenv("FX24_BROKEN_KEY", testKey+"\n")
	for name, change := range map[string]func(c *Connection, r *port.StepRequest){
		"plain http":           func(c *Connection, _ *port.StepRequest) { c.BaseURL = "http://models.example/v1" },
		"a name like loopback": func(c *Connection, _ *port.StepRequest) { c.BaseURL = "http://localhost.example/v1" },
		"no address":           func(c *Connection, _ *port.StepRequest) { c.BaseURL = "" },
		"a user in it":         func(c *Connection, _ *port.StepRequest) { c.BaseURL = "https://a:b@models.example/v1" },
		"a query in it":        func(c *Connection, _ *port.StepRequest) { c.BaseURL = "https://models.example/v1?key=x" },
		"no key":               func(c *Connection, _ *port.StepRequest) { c.KeyEnv = "FX24_NO_SUCH_KEY" },
		"a broken key":         func(c *Connection, _ *port.StepRequest) { c.KeyEnv = "FX24_BROKEN_KEY" },
		"another family":       func(_ *Connection, r *port.StepRequest) { r.Family = dialect.AnthropicMessages },
		"an unknown family":    func(c *Connection, r *port.StepRequest) { c.Family, r.Family = "x", "x" },
		"no output schemas": func(_ *Connection, r *port.StepRequest) {
			r.Options.OutputSchema = &dialect.OutputSchema{Schema: []byte(`{"type":"object"}`)}
		},
		"no stop sequences": func(c *Connection, r *port.StepRequest) {
			c.Record.Switches.NoStop, r.Options.Stop = true, &dialect.StopSequences{"END"}
		},
		"unknown headers": func(c *Connection, _ *port.StepRequest) { c.Record.Switches.SessionHeaders = "x" },
	} {
		s := &stub{answer: says(200, "")}
		c, req := connection(dialect.OpenAIChat), stepRequest(t, openaichat.Family{})
		change(&c, &req)
		_, err := newModelStepper(map[string]Connection{"small": c}, s).Step(t.Context(), req)
		var bad port.ErrBadRequest
		if !errors.As(err, &bad) || s.calls != 0 || strings.Contains(err.Error(), testKey) {
			t.Errorf("%s: %d calls, %v", name, s.calls, err)
		}
	}

	s := &stub{answer: says(200, "")}
	req := stepRequest(t, openaichat.Family{})
	req.Conn.Model = "large"
	var removed port.ErrConnectionRemoved
	if _, err := newModelStepper(map[string]Connection{"small": connection(dialect.OpenAIChat)}, s).Step(t.Context(), req); !errors.As(err, &removed) || s.calls != 0 {
		t.Errorf("an alias without a connection: %v", err)
	}
	for _, base := range []string{"http://localhost:8000/v1", "http://127.0.0.1:8000/v1", "http://[::1]:8000/v1"} {
		c := connection(dialect.OpenAIChat)
		c.BaseURL, c.KeyEnv = base, ""
		st, err := newModelStepper(map[string]Connection{"small": c}, s).Step(t.Context(), stepRequest(t, openaichat.Family{}))
		if err != nil || s.last.Header.Get("Authorization") != "" {
			t.Errorf("%s: %v", base, err)
			continue
		}
		_ = st.Close()
	}
}

// TestFailures: every failure is a typed error after one attempt, and it says nothing of the
// conversation or the key.
func TestFailures(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", testKey)
	quote := `{"error":{"message":"you said hello, key ` + testKey + `","type":"invalid_request_error","code":"you said"}}`
	for name, c := range map[string]struct {
		answer func(*http.Request) (*http.Response, error)
		want   error
		text   string
	}{
		"busy with a wait":                      {says(429, "{}", "Retry-After", "7"), port.ErrBusy{RetryAfter: 7 * time.Second}, ""},
		"busy in ms":                            {says(429, "{}", "Retry-After-Ms", "1500", "Retry-After", "7"), port.ErrBusy{RetryAfter: 1500 * time.Millisecond}, ""},
		"busy without a wait":                   {says(429, "{}"), port.ErrBusy{}, ""},
		"busy for ages":                         {says(429, "{}", "Retry-After", "1e300"), port.ErrBusy{RetryAfter: maxRetryAfter}, ""},
		"down":                                  {says(503, "{}"), port.ErrProviderDown{}, "503"},
		"down with a wait":                      {says(503, "{}", "Retry-After", "2"), port.ErrBusy{RetryAfter: 2 * time.Second}, ""},
		"refused":                               {says(400, quote), port.ErrBadRequest{Detail: "status 400, invalid_request_error"}, ""},
		"a wrong key":                           {says(401, quote), port.ErrAuthFailed{}, "status 401 for the key in FX24_TEST_KEY, invalid_request_error"},
		"a key without the right":               {says(403, quote), port.ErrAuthFailed{}, "status 403 for the key in FX24_TEST_KEY"},
		"a wrong key, said as if it would pass": {says(401, `{"error":{"message":"overloaded"}}`, "Retry-After", "2"), port.ErrAuthFailed{}, "401"},
		"a redirect":                            {says(307, "", "Location", "https://elsewhere.example/"), port.ErrBadRequest{Detail: "status 307"}, ""},
		"too long":                              {says(400, `{"error":{"message":"prompt is too long: 9 tokens > 5 maximum"}}`), port.ErrTooLong{}, ""},
		"no connection": {
			func(*http.Request) (*http.Response, error) { return nil, errors.New("dial failed") }, port.ErrProviderDown{}, "dial failed",
		},
	} {
		s := &stub{answer: c.answer}
		_, err := newModelStepper(map[string]Connection{"small": connection(dialect.OpenAIChat)}, s).Step(t.Context(), stepRequest(t, openaichat.Family{}))
		if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
		if s.calls != 1 {
			t.Errorf("%s: %d attempts", name, s.calls)
		}
		if err != nil && (strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "you said")) {
			t.Errorf("%s: the error quotes the answer", name)
		}
	}
}

// breaks is a stream that ends with an error after some text.
type breaks struct {
	io.Reader
	err error
}

func (b breaks) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		err = b.err
	}
	return n, err
}

func (breaks) Close() error { return nil }

// TestBrokenStream: an answer that breaks off says so, and has no count of record.
func TestBrokenStream(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", testKey)
	for _, text := range []string{openAIStream, ""} {
		s := &stub{answer: func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: breaks{strings.NewReader(text), errors.New("reset")}}, nil
		}}
		st, err := newModelStepper(map[string]Connection{"small": connection(dialect.OpenAIChat)}, s).Step(t.Context(), stepRequest(t, openaichat.Family{}))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(st)
		if string(got) != text || !errors.Is(err, port.ErrProviderDown{Started: text != ""}) {
			t.Errorf("after %d bytes: %v", len(got), err)
		}
		if _, ok := st.Usage(); ok {
			t.Error("a broken answer has a count")
		}
		_ = st.Close()
	}
}

// TestEndOfAStep: the deadline is the provider's fault, the end of the caller's context is not.
func TestEndOfAStep(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", testKey)
	content := stepRequest(t, openaichat.Family{})
	synctest.Test(t, func(t *testing.T) {
		s := &stub{answer: func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}}
		m := newModelStepper(map[string]Connection{"small": connection(dialect.OpenAIChat)}, s)
		req := content
		req.Deadline = time.Now().Add(time.Minute)
		start := time.Now()
		if _, err := m.Step(t.Context(), req); !errors.Is(err, port.ErrProviderDown{}) || time.Since(start) != time.Minute {
			t.Errorf("after %v: %v", time.Since(start), err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		req.Deadline = time.Now().Add(time.Minute)
		if _, err := m.Step(ctx, req); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the end of the caller: %v", err)
		}
	})
}

// TestEstimate: images count by their number and never by their bytes, and a provider that counts nothing
// gives an estimate.
func TestEstimate(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", testKey)
	picture := bytes.Repeat([]byte{0xfb, 0xff}, 300_000)
	for _, f := range []dialect.Family{openaichat.Family{}, anthropic.Family{}} {
		s := &stub{answer: says(200, openAIStream)}
		m := newModelStepper(map[string]Connection{"small": connection(f.Name())}, s)
		req := stepRequest(t, f)
		// The text looks like an image and is none.
		tricky := `"image_url":{"url":"data:x;base64,` + `"source":{"type":"base64","data":"` + strings.Repeat("a", 4000)
		req.Content = contentOf(t, f, tricky, picture)
		st, err := m.Step(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, st); err != nil {
			t.Fatal(err)
		}
		u, ok := st.Usage()
		if !ok || !u.Estimated || u.Input < imageTokens+1000 || u.Input > imageTokens+1100 {
			t.Errorf("%s: the count is %+v, %v", f.Name(), u, ok)
		}
		if f.Name() == dialect.OpenAIChat && u.Output != 3 { // nine bytes
			t.Errorf("the output counts %d", u.Output)
		}
		if !bytes.Contains(s.body, []byte(base64.StdEncoding.EncodeToString(picture))) {
			t.Errorf("%s: the picture did not go out", f.Name())
		}
		_ = st.Close()
	}
}

// TestOutputFitsTheWindow: the last hop lowers the largest output to what the input leaves (GR623).
func TestOutputFitsTheWindow(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", testKey)
	s := &stub{answer: says(200, "")}
	c := connection(dialect.OpenAIChat)
	c.Record.Window, c.Record.MaxOutput = 20_000, 15_000
	req := stepRequest(t, openaichat.Family{})
	req.Content = contentOf(t, openaichat.Family{}, strings.Repeat("a", 40_000), nil)
	st, err := newModelStepper(map[string]Connection{"small": c}, s).Step(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var body map[string]any
	if err := json.Unmarshal(s.body, &body); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(body["max_tokens"], body["max_completion_tokens"])
	if strings.Contains(got, "15000") {
		t.Errorf("the largest output is still %s", got)
	}
}

// TestAuthorize: Authorize takes the place of the key of the environment, for every request anew, and a refusal sends nothing.
func TestAuthorize(t *testing.T) {
	t.Setenv("FX24_TEST_KEY", "from-the-environment")
	calls, sent := 0, []string{}
	conn := connection(dialect.OpenAIChat)
	conn.Authorize = func(h http.Header) error {
		if calls++; calls == 3 {
			return errors.New("no credentials")
		}
		h.Set("Authorization", fmt.Sprint("Bearer number-", calls))
		return nil
	}
	road := roundTrip(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.Header.Get("Authorization"))
		return says(http.StatusBadRequest, "{}")(r)
	})
	m := NewModelStepperOver(map[string]Connection{"small": conn}, road)
	for range 3 {
		if _, err := m.Step(t.Context(), stepRequest(t, openaichat.Family{})); err == nil {
			t.Fatal("a refused request gave no error")
		}
	}
	if want := []string{"Bearer number-1", "Bearer number-2"}; !slices.Equal(sent, want) {
		t.Errorf("sent %q, want %q", sent, want)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestStepOfTheResponsesFamily: a connection of openai_responses posts to "/responses" with its key, its image is
// counted as an image and not as text, and the count of the provider is the count of the step.
func TestStepOfTheResponsesFamily(t *testing.T) {
	const answer = `data: {"type":"response.output_text.delta","delta":"hi"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":10,"output_tokens":7,` +
		`"input_tokens_details":{"cached_tokens":4}}}}` + "\n\n"
	t.Setenv("FX24_TEST_KEY", testKey)
	s := &stub{answer: says(200, answer)}
	c := connection(openairesponses.Name)
	c.Record.Switches = dialect.Switches{CacheKey: true}
	m := newModelStepper(map[string]Connection{"small": c}, s)
	f := openairesponses.Family{}
	req := stepRequest(t, f)
	req.Content = contentOf(t, f, "hello", bytes.Repeat([]byte{7}, 30_000))

	st, err := m.Step(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(st)
	if err != nil || string(got) != answer {
		t.Errorf("the stream is %q, %v", got, err)
	}
	if u, ok := st.Usage(); !ok || u.Input != 6 || u.CachedInput != 4 || u.Output != 7 || u.Estimated {
		t.Errorf("the count is %+v, %v", u, ok)
	}
	if s.last.URL.String() != "https://models.example/v1/responses" {
		t.Errorf("sent to %s", s.last.URL)
	}
	if got := s.last.Header.Get("Authorization"); got != "Bearer "+testKey {
		t.Errorf("the key went out as %d bytes", len(got))
	}
	if !bytes.Contains(s.body, []byte(`"prompt_cache_key":"run-1"`)) {
		t.Error("the switches of the record did not reach the request")
	}
	p, known := providerOf(openairesponses.Name)
	if !known {
		t.Fatal("the family is not known")
	}
	if size := m.measure("small", p.image, req.Content); size.images != 1 || size.text > 1000 {
		t.Errorf("measured %d images and %d bytes of text", size.images, size.text)
	}
}
