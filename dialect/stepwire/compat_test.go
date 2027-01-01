package stepwire

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/anthropic"
)

// The files under testdata/ are the wire as one release writes it. They are never changed: a release that reads or
// writes them in another way cannot stand beside the older one in a chain of hops.
type vectors struct {
	Requests []struct {
		Name    string
		Headers map[string]string
	}
	Trailers []struct{ Name, Value string }
	Errors   []struct{ Name, Value string }
}

func readVectors(t *testing.T, release string, requests, trailers, failures int) vectors {
	t.Helper()
	b, err := os.ReadFile("testdata/" + release + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Requests) != requests || len(v.Trailers) != trailers || len(v.Errors) != failures {
		t.Fatalf("%d requests, %d trailers and %d errors, want %d, %d and %d",
			len(v.Requests), len(v.Trailers), len(v.Errors), requests, trailers, failures)
	}
	return v
}

func headerOf(fields map[string]string) http.Header {
	h := http.Header{}
	for name, value := range fields {
		h.Set(name, value)
	}
	return h
}

// writes fails when the header of r is not exactly want.
func writes(t *testing.T, name string, r Request, want map[string]string) {
	t.Helper()
	h, err := r.Header()
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	got := map[string]string{}
	for key := range h {
		got[key] = h.Get(key)
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s: the headers are\n%q\nwant\n%q", name, got, want)
	}
}

// answerSchema holds a character that encoding/json escapes, one above ASCII and one above U+FFFF. In base64 it has a
// character that only the alphabet for URLs has.
const answerSchema = `{"type":"object","title":"a < b, é, 𝄞?"}`

func withOptions(o dialect.StepOptions) Request {
	r := sampleRequest()
	r.Options = o
	return r
}

func stops(s ...string) *dialect.StopSequences { return (*dialect.StopSequences)(&s) }

// TestTheWireOfV020 holds this release to the older one: it reads what that one writes, and it writes the same bytes as
// long as nobody sets a new option.
func TestTheWireOfV020(t *testing.T) {
	half := float32(0.5)
	v := readVectors(t, "v0.2.0", 3, 2, 10)
	for i, o := range []dialect.StepOptions{
		{Reasoning: "high", Temperature: &half, ForceTool: "lés"},
		{Reasoning: "high", Temperature: &half, ForceTool: "lés", NoTools: true, CacheKey: "run-1", LongCache: true},
		{},
	} {
		kept, want := v.Requests[i], withOptions(o)
		got, err := ParseRequest(headerOf(kept.Headers))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: read as %+v, %v, want %+v", kept.Name, got, err, want)
		}
		writes(t, kept.Name, want, kept.Headers)

		// The files are what the older release writes.
		text, err := v020FormatOptions(v020StepOptions{o.Reasoning, o.Temperature, o.ForceTool, o.NoTools, o.CacheKey, o.LongCache})
		if err != nil || text != kept.Headers[HeaderOptions] {
			t.Errorf("%s: v0.2.0 writes %s, %v", kept.Name, text, err)
		}
	}
	for i, want := range []Usage{
		{Input: 10, CachedInput: 900, CacheWrite: 30, Output: 5, Estimated: true, Limits: Limits{Money: &Limit{Used: 0.5, Stop: 1.2}}},
		{},
	} {
		kept := v.Trailers[i]
		got, err := ParseUsage(kept.Value)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: read as %+v, %v, want %+v", kept.Name, got, err, want)
		}
		if got.AICreditsMilli != nil {
			t.Errorf("%s: %d AI credits, want not known", kept.Name, *got.AICreditsMilli)
		}
		if text := want.String(); text != kept.Value {
			t.Errorf("%s: written as %s", kept.Name, text)
		}
		old, err := v020ParseUsage(kept.Value)
		if err != nil || old.String() != kept.Value {
			t.Errorf("%s: v0.2.0 writes %s, %v", kept.Name, old, err)
		}
	}
}

// TestTheWireOfV030 pins the form of the new options and of the AI credits, and that dialect/v0.2.0 reads all of it.
func TestTheWireOfV030(t *testing.T) {
	half := float32(0.5)
	schema := &dialect.OutputSchema{Schema: json.RawMessage(answerSchema)}
	v := readVectors(t, "v0.3.0", 3, 2, 4)
	for i, o := range []dialect.StepOptions{
		{CacheKey: "run-1", Stop: stops("\n\nUser:", "</answer>", "lés")},
		{CacheKey: "run-1", OutputSchema: schema},
		{
			Reasoning: "high", Temperature: &half, ForceTool: "lés", NoTools: true, CacheKey: "run-1", LongCache: true,
			Stop: stops("END"), OutputSchema: schema,
		},
	} {
		kept, want := v.Requests[i], withOptions(o)
		writes(t, kept.Name, want, kept.Headers)
		got, err := ParseRequest(headerOf(kept.Headers))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: read as %+v, %v, want %+v", kept.Name, got, err, want)
		}

		// The older release passes over the new header.
		old, err := v020ParseRequest(headerOf(kept.Headers))
		wantOld := v020Request{
			want.JobHandle, want.Run, want.RootOrder, want.Call, want.Try, want.Connection, want.Model, want.Family, want.Class,
			want.MaxOutput, v020StepOptions{o.Reasoning, o.Temperature, o.ForceTool, o.NoTools, o.CacheKey, o.LongCache},
			[]v020SectionLength{{"tools", 12}, {"system", 0}, {"messages", 34}},
		}
		if err != nil || !reflect.DeepEqual(old, wantOld) {
			t.Errorf("%s: v0.2.0 reads %+v, %v, want %+v", kept.Name, old, err, wantOld)
		}
	}
	spaced := &dialect.OutputSchema{Schema: json.RawMessage(" " + strings.ReplaceAll(answerSchema, ":", " : ") + "\n")}
	writes(t, "a schema with spaces", withOptions(dialect.StepOptions{CacheKey: "run-1", OutputSchema: spaced}), v.Requests[1].Headers)

	credits := func(n uint64) *uint64 { return &n }
	for i, want := range []Usage{
		{
			Input: 10, CachedInput: 900, CacheWrite: 30, Output: 5, Limits: Limits{Credits: &Limit{Used: 0.5, Stop: 1.2}},
			AICreditsMilli: credits(12345),
		},
		{AICreditsMilli: credits(0)},
	} {
		kept := v.Trailers[i]
		if text := want.String(); text != kept.Value {
			t.Errorf("%s: written as %s, want %s", kept.Name, text, kept.Value)
		}
		got, err := ParseUsage(kept.Value)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: read as %+v, %v, want %+v", kept.Name, got, err, want)
		}
		old, err := v020ParseUsage(kept.Value)
		if err != nil || old.Input != want.Input || old.CachedInput != want.CachedInput || old.CacheWrite != want.CacheWrite ||
			old.Output != want.Output || (old.Limits.Credits == nil) != (want.Limits.Credits == nil) {
			t.Errorf("%s: v0.2.0 reads %+v, %v", kept.Name, old, err)
		}
	}
}

// TestTheErrorsOfEachRelease: both releases read every error and write it again without a change, so a relay of the older
// one loses nothing. MayRepeat is the answer of this release to the question whether the caller may send the same again.
func TestTheErrorsOfEachRelease(t *testing.T) {
	older := readVectors(t, "v0.2.0", 3, 2, 10).Errors
	newer := readVectors(t, "v0.3.0", 3, 2, 4).Errors
	repeated := []Code{CodeBusy, CodeProviderDown, CodeLeaseUnavailable}
	for _, kept := range slices.Concat(older, newer) {
		got, err := ParseError(kept.Value)
		if err != nil || string(got.Code) != kept.Name || got.Value() != kept.Value {
			t.Errorf("%s: read as %+v, %v", kept.Name, got, err)
			continue
		}
		if want := slices.Contains(repeated, got.Code); got.MayRepeat() != want {
			t.Errorf("%s: MayRepeat is %t, want %t", kept.Name, !want, want)
		}
		old, err := v020ParseError(kept.Value)
		if err != nil || old.Value() != kept.Value {
			t.Errorf("%s: v0.2.0 reads %+v, %v", kept.Name, old, err)
		}
	}
	// For v0.2.0 the new codes are codes that it does not know. Its contract says that such a step failed for good, and
	// neither a wait nor a name of its own says anything else.
	for _, kept := range newer {
		old, err := v020ParseError(kept.Value)
		if err != nil || old.RetryAfter != 0 {
			t.Errorf("%s: v0.2.0 reads %+v, %v, want no wait", kept.Name, old, err)
		}
		for _, known := range older {
			if known.Name == kept.Name {
				t.Errorf("%s: v0.2.0 has this code already", kept.Name)
			}
		}
	}
}

// TestTheErrorsOfV0100: a renewed credential and a used up plan read and write as they were written, and neither is sent
// again just because it says so: a renewal is repeated once by the engine, which counts.
func TestTheErrorsOfV0100(t *testing.T) {
	want := []Error{
		{Code: CodeRenewed},
		{Code: CodeCapReached, Plan: true, ResetsAt: time.UnixMilli(1798812000000).UTC()},
		{Code: CodeCapReached, Plan: true},
	}
	for i, kept := range readVectors(t, "v0.10.0", 0, 0, len(want)).Errors {
		got, err := ParseError(kept.Value)
		if err != nil || *got != want[i] || got.Value() != kept.Value || got.MayRepeat() {
			t.Errorf("%s: read as %+v, %v", kept.Name, got, err)
		}
	}
}

// A time and a plan belong to a used up account alone, and an impossible time is none.
func TestTheResetTimeGoesWithTheCapOnly(t *testing.T) {
	at := time.UnixMilli(1798812000000)
	if v := (&Error{Code: CodeBusy, Plan: true, ResetsAt: at}).Value(); v != `{"code":"busy","answer_started":false}` {
		t.Errorf("a busy step writes %s", v)
	}
	for _, text := range []string{
		`{"code":"busy","plan":true,"resets_at_ms":1798812000000}`, `{"code":"cap_reached","resets_at_ms":-5}`,
	} {
		got, err := ParseError(text)
		if err != nil || got.Plan || !got.ResetsAt.IsZero() {
			t.Errorf("%s: read as %+v, %v", text, got, err)
		}
	}
}

func TestMayRepeat(t *testing.T) {
	for _, e := range []Error{
		{Code: CodeBusy, AnswerStarted: true}, {Code: CodeProviderDown, AnswerStarted: true}, {Code: "a_code_of_tomorrow"}, {},
	} {
		if e.MayRepeat() {
			t.Errorf("%+v may be repeated", e)
		}
	}
}

// schemaOf returns a schema of exactly size bytes that holds n times the text s.
func schemaOf(s string, n, size int) *dialect.OutputSchema {
	title := strings.Repeat(s, n)
	title += strings.Repeat("d", size-len(`{"title":""}`)-len(title))
	return &dialect.OutputSchema{Schema: json.RawMessage(`{"title":"` + title + `"}`)}
}

// TestBothEndsCountASchemaAlike: what the writer accepts, the last hop accepts, and the direct step too, whatever
// characters the schema holds. The limit is a part of the wire, so it stands here as a number.
func TestBothEndsCountASchemaAlike(t *testing.T) {
	const limit = 16384
	for _, s := range []string{"d", "é", "<", "𝄞", `\u00e9`} {
		most := (limit - len(`{"title":""}`)) / len(s)
		for name, c := range map[string]struct {
			schema *dialect.OutputSchema
			ok     bool
		}{
			"300 of them":              {schemaOf(s, 300, 2000), true},
			"at the limit":             {schemaOf(s, most, limit), true},
			"one byte above the limit": {schemaOf(s, most, limit+1), false},
		} {
			call := dialect.CallOptions{
				Switches: dialect.Switches{OutputSchema: true}, StepOptions: dialect.StepOptions{OutputSchema: c.schema},
			}
			if err := dialect.CheckOptions(anthropic.Family{}, call); (err == nil) != c.ok {
				t.Errorf("%q, %s: the direct step says %v, want accepted: %t", s, name, err, c.ok)
			}
			h, err := withOptions(call.StepOptions).Header()
			if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrBadStep) {
				t.Errorf("%q, %s: the writer says %v, want accepted: %t", s, name, err, c.ok)
			}
			if err != nil {
				// Another program may send what this writer refuses.
				if h, err = withOptions(dialect.StepOptions{}).Header(); err != nil {
					t.Fatal(err)
				}
				h.Set(HeaderOutputSchema, base64.RawURLEncoding.EncodeToString(c.schema.Schema))
			}
			got, err := ParseRequest(h)
			if err == nil {
				if !reflect.DeepEqual(got.Options, call.StepOptions) {
					t.Errorf("%q, %s: the schema does not arrive as it was sent", s, name)
				}
				call.StepOptions = got.Options
				err = dialect.CheckOptions(anthropic.Family{}, call)
			}
			if (err == nil) != c.ok {
				t.Errorf("%q, %s: the last hop says %v, want accepted: %t", s, name, err, c.ok)
			}
		}
	}
}

// TestTheLargestOptionsFitTheHeader: the older release refuses a longer Veyra-Options, so the limits of the stop sequences
// leave room for the other options. No character needs more room for a byte of UTF-8 than one that travels as \u003c. The
// schema is as large as it may be and takes none of that room.
func TestTheLargestOptionsFitTheHeader(t *testing.T) {
	temperature := float32(0.123456789)
	escaped := func(n int) string { return strings.Repeat("<", n) }
	o := dialect.StepOptions{
		Reasoning: "minimal", Temperature: &temperature, ForceTool: escaped(128), NoTools: true,
		CacheKey: escaped(64), LongCache: true,
		Stop:         stops(slices.Repeat([]string{escaped(dialect.MaxStopBytes)}, dialect.MaxStopSequences)...),
		OutputSchema: schemaOf("<", 1, dialect.MaxOutputSchemaBytes),
	}
	h, err := withOptions(o).Header()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseRequest(h); err != nil || !reflect.DeepEqual(got.Options, o) {
		t.Errorf("the options do not survive the way: %v", err)
	}
	if _, err := v020ParseRequest(h); err != nil {
		t.Errorf("v0.2.0 refuses them: %v", err)
	}
}
