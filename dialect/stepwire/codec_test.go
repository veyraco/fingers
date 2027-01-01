package stepwire

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
)

func sampleRequest() Request {
	temperature := float32(0.5)
	return Request{
		JobHandle:  []byte{0, 1, 2, 0xfb, 0xff},
		Run:        [16]byte{0x01, 0x93, 0x8f, 0x2a, 0x7b, 0x1c, 0x7d, 0x4e, 0x8a, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66},
		RootOrder:  [16]byte{15: 2},
		Call:       [16]byte{15: 3},
		Try:        4,
		Connection: [16]byte{15: 5},
		Model:      "primary",
		Family:     dialect.AnthropicMessages,
		Class:      ClassRun,
		MaxOutput:  32000,
		Options:    dialect.StepOptions{Reasoning: "high", Temperature: &temperature, ForceTool: "lés"},
		Sections:   []SectionLength{{"tools", 12}, {"system", 0}, {"messages", 34}},
	}
}

// The other side of the wire may be another program: this is the exact form.
func TestRequestHeaderForm(t *testing.T) {
	h, err := sampleRequest().Header()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"Veyra-Job-Handle": "AAEC-_8",
		"Veyra-Run":        "01938f2a-7b1c-7d4e-8a00-112233445566",
		"Veyra-Root-Order": "00000000-0000-0000-0000-000000000002",
		"Veyra-Call":       "00000000-0000-0000-0000-000000000003",
		"Veyra-Try":        "4",
		"Veyra-Connection": "00000000-0000-0000-0000-000000000005",
		"Veyra-Model":      "primary",
		"Veyra-Family":     "anthropic_messages",
		"Veyra-Class":      "run",
		"Veyra-Max-Output": "32000",
		"Veyra-Options":    `{"reasoning":"high","temperature":0.5,"force_tool":"l\u00e9s"}`,
		"Veyra-Sections":   "tools=12,system=0,messages=34",
	}
	if len(h) != len(want) {
		t.Errorf("%d headers, want %d", len(h), len(want))
	}
	for name, value := range want {
		if got := h.Get(name); got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}
}

func TestRequestRoundTrip(t *testing.T) {
	want := sampleRequest()
	h, err := want.Header()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseRequest(h)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// encoding/json does not escape DEL, and an HTTP client refuses a header that holds it.
func TestOptionsWithControlCharactersFitAHeader(t *testing.T) {
	want := sampleRequest()
	want.Options = dialect.StepOptions{Reasoning: "\x7f", ForceTool: "a\x00b\r\n", CacheKey: "a\x7fb"}
	h, err := want.Header()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []byte(h.Get(HeaderOptions)) {
		if c < ' ' || c > '~' {
			t.Errorf("the value holds the byte %#x", c)
		}
	}
	got, err := ParseRequest(h)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Options, want.Options) {
		t.Errorf("got %#v, want %#v", got.Options, want.Options)
	}
}

// The bound counts the bytes that travel, so a character that is escaped counts as its escape.
func TestOptionsAreBounded(t *testing.T) {
	const frame = len(`{"cache_key":""}`)
	for name, c := range map[string]struct {
		key  string
		fits bool
	}{
		"longest":           {strings.Repeat("k", maxOptionsBytes-frame), true},
		"one byte more":     {strings.Repeat("k", maxOptionsBytes-frame+1), false},
		"longest, escaped":  {strings.Repeat("é", (maxOptionsBytes-frame)/6), true},
		"too long, escaped": {strings.Repeat("é", (maxOptionsBytes-frame)/6+1), false},
	} {
		r := sampleRequest()
		r.Options = dialect.StepOptions{CacheKey: c.key}
		h, err := r.Header()
		if !c.fits {
			if !errors.Is(err, ErrBadStep) {
				t.Errorf("%s: error %v does not wrap ErrBadStep", name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, err := ParseRequest(h); err != nil || got.Options.CacheKey != c.key {
			t.Errorf("%s: the key does not survive the way: %v", name, err)
		}
	}
}

// A changed option is worse than an error: another cache key splits a cache, and nobody sees it.
func TestHeaderRefusesAnOptionThatIsNotUTF8(t *testing.T) {
	const bad = "a\xffb"
	for name, o := range map[string]dialect.StepOptions{
		"reasoning":                {Reasoning: bad},
		"force_tool":               {ForceTool: bad},
		"cache_key":                {CacheKey: bad},
		"half of a surrogate pair": {CacheKey: "\xed\xa0\x80"},
	} {
		r := sampleRequest()
		r.Options = o
		if _, err := r.Header(); !errors.Is(err, ErrBadStep) {
			t.Errorf("%s: error %v does not wrap ErrBadStep", name, err)
		}
	}
}

// A step that the last hop would refuse is not sent.
func TestHeaderHoldsTheLimitsOfTheOptions(t *testing.T) {
	for name, o := range map[string]dialect.StepOptions{
		"an empty stop sequence":     {Stop: stops("")},
		"too many stop sequences":    {Stop: stops("a", "b", "c", "d", "e")},
		"a schema that is no object": {OutputSchema: &dialect.OutputSchema{Schema: []byte("7")}},
		"no schema":                  {OutputSchema: &dialect.OutputSchema{}},
	} {
		if _, err := withOptions(o).Header(); !errors.Is(err, ErrBadStep) {
			t.Errorf("%s: error %v does not wrap ErrBadStep", name, err)
		}
	}
}

func TestRequestDefaultsToTheClassOfARun(t *testing.T) {
	r := sampleRequest()
	r.Class = ""
	h, err := r.Header()
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Get(HeaderClass); got != "run" {
		t.Errorf("class = %q, want run", got)
	}
}

func TestHeaderRefusesWhatAHeaderCannotCarry(t *testing.T) {
	for name, change := range map[string]func(*Request){
		"no model":              func(r *Request) { r.Model = "" },
		"line break in model":   func(r *Request) { r.Model = "a\r\nX: y" },
		"family above ASCII":    func(r *Request) { r.Family = "fämily" },
		"no sections":           func(r *Request) { r.Sections = nil },
		"section twice":         func(r *Request) { r.Sections = []SectionLength{{"tools", 1}, {"tools", 1}} },
		"section with a comma":  func(r *Request) { r.Sections = []SectionLength{{"a,b", 1}} },
		"negative length":       func(r *Request) { r.Sections = []SectionLength{{"tools", -1}} },
		"lengths that overflow": func(r *Request) { r.Sections = []SectionLength{{"tools", math.MaxInt64}, {"system", 1}} },
	} {
		r := sampleRequest()
		change(&r)
		if _, err := r.Header(); !errors.Is(err, ErrBadStep) {
			t.Errorf("%s: error %v does not wrap ErrBadStep", name, err)
		}
	}
}

func TestParseRequestRefusesABrokenHeader(t *testing.T) {
	good, err := sampleRequest().Header()
	if err != nil {
		t.Fatal(err)
	}
	for name := range good {
		missing := good.Clone()
		missing.Del(name)
		if _, err := ParseRequest(missing); !errors.Is(err, ErrBadStep) {
			t.Errorf("without %s: error %v does not wrap ErrBadStep", name, err)
		}
		twice := good.Clone()
		twice.Add(name, good.Get(name))
		if _, err := ParseRequest(twice); !errors.Is(err, ErrBadStep) {
			t.Errorf("with %s twice: error %v does not wrap ErrBadStep", name, err)
		}
	}
	long := good.Clone()
	long.Set(HeaderOptions, "{"+strings.Repeat(" ", maxOptionsBytes)+"}")
	if _, err := ParseRequest(long); !errors.Is(err, ErrBadStep) {
		t.Errorf("options above the bound: error %v does not wrap ErrBadStep", err)
	}
	for name, value := range map[string]string{
		HeaderJobHandle: "a+b=",
		HeaderRun:       "01938F2A-7B1C-7D4E-8A00-112233445566",
		HeaderCall:      "01938f2a7b1c7d4e8a00112233445566",
		HeaderTry:       "256",
		HeaderMaxOutput: "-1",
		HeaderModel:     "two words",
		HeaderOptions:   "{",
		HeaderSections:  "tools=1,messages",
	} {
		h := good.Clone()
		h.Set(name, value)
		if _, err := ParseRequest(h); !errors.Is(err, ErrBadStep) {
			t.Errorf("%s = %q: error %v does not wrap ErrBadStep", name, value, err)
		}
	}
}

// A form of the answer that is asked for and cannot be read is no free text: the step is refused.
func TestParseRequestRefusesABrokenOutputSchema(t *testing.T) {
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, values := range map[string][]string{
		"empty":                  {""},
		"twice":                  {encode(`{}`), encode(`{}`)},
		"with padding":           {base64.URLEncoding.EncodeToString([]byte(`{}`))},
		"in the other alphabet":  {base64.RawStdEncoding.EncodeToString([]byte(answerSchema))},
		"no base64":              {`{"type":"object"}`},
		"no JSON":                {encode(`{"type":`)},
		"no object":              {encode(`true`)},
		"not UTF-8":              {encode("{\"title\":\"\xff\"}")},
		"too long, all of space": {encode("{" + strings.Repeat(" ", 16384) + "}")},
	} {
		h, err := sampleRequest().Header()
		if err != nil {
			t.Fatal(err)
		}
		h[HeaderOutputSchema] = values
		if _, err := ParseRequest(h); !errors.Is(err, ErrBadStep) {
			t.Errorf("%s: error %v does not wrap ErrBadStep", name, err)
		}
	}
}

func TestBodyAndReadContentKeepEveryByte(t *testing.T) {
	c := dialect.Content{Sections: []dialect.Section{
		{Name: dialect.SectionTools, Data: net.Buffers{[]byte(`[{"name":`), []byte(`"read"}]`)}},
		{Name: dialect.SectionSystem},
		{Name: dialect.SectionMessages, Data: net.Buffers{bytes.Repeat([]byte("m"), readChunk+7)}},
	}}
	lengths := SectionLengths(c)
	body := Body(c)
	var wire bytes.Buffer
	if _, err := body.WriteTo(&wire); err != nil {
		t.Fatal(err)
	}
	// WriteTo empties the buffers it is called on; the sections must stay whole.
	if !reflect.DeepEqual(SectionLengths(c), lengths) {
		t.Fatal("sending the body changed the sections")
	}
	sent := wire.String()
	got, err := ReadContent(&wire, lengths, 1<<22)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range got.Sections {
		if s.Name != c.Sections[i].Name {
			t.Errorf("section %d is %q, want %q", i, s.Name, c.Sections[i].Name)
		}
	}
	if !reflect.DeepEqual(SectionLengths(got), lengths) {
		t.Errorf("lengths %v, want %v", SectionLengths(got), lengths)
	}
	if received := bytes.Join(Body(got), nil); string(received) != sent {
		t.Error("the received bytes differ from the sent ones")
	}
}

func TestReadContentRefusesABodyOfAnotherLength(t *testing.T) {
	sections := []SectionLength{{"tools", 2}, {"messages", 3}}
	for name, c := range map[string]struct {
		body  string
		limit int64
	}{
		"short":          {"abcd", 100},
		"empty":          {"", 100},
		"long":           {"abcdef", 100},
		"over the limit": {"abcde", 4},
	} {
		if _, err := ReadContent(strings.NewReader(c.body), sections, c.limit); !errors.Is(err, ErrBadStep) {
			t.Errorf("%s: error %v does not wrap ErrBadStep", name, err)
		}
	}
}

// A header may claim any length: memory must follow the bytes, not the claim.
func TestReadContentDoesNotTrustTheClaimedLength(t *testing.T) {
	_, err := ReadContent(strings.NewReader("x"), []SectionLength{{"messages", math.MaxInt64}}, math.MaxInt64)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("error %v, want an early end", err)
	}
}

func TestUsageForm(t *testing.T) {
	u := Usage{Input: 10, CachedInput: 900, CacheWrite: 30, Output: 5, Estimated: true, Limits: Limits{
		Money: &Limit{Used: 0.5, Stop: 1.2},
	}}
	const want = `{"input":10,"cached_input":900,"cache_write":30,"output":5,"estimated":true,"limits":{"money":{"used":0.5,"stop":1.2}}}`
	if got := u.String(); got != want {
		t.Errorf("String() = %s, want %s", got, want)
	}
	back, err := ParseUsage(want)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, u) {
		t.Errorf("ParseUsage gave %+v, want %+v", back, u)
	}
	if _, err := ParseUsage(`{"input":1,"new_field":2}`); err != nil {
		t.Errorf("a field of a newer hop is refused: %v", err)
	}
	for _, bad := range []string{"", "{", `{"input":-1}`, `{"limits":{"money":{"used":-1,"stop":1}}}`, `{"ai_credits_milli":-1}`} {
		if _, err := ParseUsage(bad); !errors.Is(err, ErrBadStep) {
			t.Errorf("ParseUsage(%q): error %v does not wrap ErrBadStep", bad, err)
		}
	}
}

func TestUsageKeepsItsCountsWhenAFractionIsNotANumber(t *testing.T) {
	u := Usage{Input: 7, Limits: Limits{Tokens: &Limit{Used: float32(math.NaN())}}}
	back, err := ParseUsage(u.String())
	if err != nil || back.Input != 7 {
		t.Errorf("got %+v, %v; want the count to survive", back, err)
	}
}

func TestErrorForm(t *testing.T) {
	const want = `{"code":"busy","answer_started":false,"retry_after_ms":1500,"detail":"queue is full"}`
	e := &Error{Code: CodeBusy, RetryAfter: 1500 * time.Millisecond, Detail: "queue is full"}
	if got := e.Value(); got != want {
		t.Errorf("Value() = %s, want %s", got, want)
	}
	for _, e := range []*Error{
		e,
		{Code: CodeLimitReached, Limit: LimitTokens, AnswerStarted: true},
		{Code: CodeRouteMoved},
		{Code: "a_code_of_tomorrow"},
	} {
		back, err := ParseError(e.Value())
		if err != nil {
			t.Fatal(err)
		}
		if *back != *e {
			t.Errorf("round trip gave %+v, want %+v", *back, *e)
		}
	}
	for _, bad := range []string{"", "busy", "{}", `{"code":"busy","retry_after_ms":-1}`} {
		if _, err := ParseError(bad); !errors.Is(err, ErrBadStep) {
			t.Errorf("ParseError(%q): error %v does not wrap ErrBadStep", bad, err)
		}
	}
}

func TestErrorDetailCannotBreakAHeader(t *testing.T) {
	e := &Error{Code: CodeBadRequest, Detail: "a\r\nb é " + strings.Repeat("x", 2*MaxDetailBytes)}
	value := e.Value()
	for _, c := range []byte(value) {
		if c < ' ' || c > '~' {
			t.Fatalf("the value holds the byte %#x", c)
		}
	}
	back, err := ParseError(value)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Detail) != MaxDetailBytes || !strings.HasPrefix(back.Detail, "a??b ? xx") {
		t.Errorf("Detail = %q", back.Detail)
	}
}

func TestEveryCodeHasAStatusOfItsOwnKind(t *testing.T) {
	for _, code := range []Code{
		CodeBusy, CodeProviderDown, CodeLimitReached, CodeLeaseUnavailable, CodeConnectionRemoved,
		CodeProviderOff, CodeHandleRejected, CodeBadRequest, CodeTooLong, CodeRouteMoved,
		CodeCut, CodeCapReached, CodeAuthFailed, CodeUnknownModel, CodeRenewed,
	} {
		if s := (&Error{Code: code}).Status(); s < 400 || s == http.StatusInternalServerError {
			t.Errorf("code %s has the status %d", code, s)
		}
	}
	if s := (&Error{Code: "a_code_of_tomorrow"}).Status(); s != http.StatusInternalServerError {
		t.Errorf("an unknown code has the status %d, want 500", s)
	}
}
