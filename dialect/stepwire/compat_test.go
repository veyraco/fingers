package stepwire

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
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

const answerSchema = `{"type":"object","properties":{"name":{"type":"string","description":"a \u003c b, \u00e9"}},` +
	`"required":["name"],"additionalProperties":false}`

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

func TestMayRepeat(t *testing.T) {
	for _, e := range []Error{
		{Code: CodeBusy, AnswerStarted: true}, {Code: CodeProviderDown, AnswerStarted: true}, {Code: "a_code_of_tomorrow"}, {},
	} {
		if e.MayRepeat() {
			t.Errorf("%+v may be repeated", e)
		}
	}
}

// TestTheLargestOptionsFitTheHeader: the older release refuses a longer header, so the limits of the new options leave
// room for the others.
func TestTheLargestOptionsFitTheHeader(t *testing.T) {
	temperature := float32(0.123456789)
	stop := strings.Repeat("s", dialect.MaxStopBytes)
	const frame = `{"title":""}`
	o := dialect.StepOptions{
		Reasoning: "minimal", Temperature: &temperature, ForceTool: strings.Repeat("t", 128), NoTools: true,
		CacheKey: strings.Repeat("k", 64), LongCache: true,
		Stop: stops(slices.Repeat([]string{stop}, dialect.MaxStopSequences)...),
		OutputSchema: &dialect.OutputSchema{
			Schema: json.RawMessage(`{"title":"` + strings.Repeat("d", dialect.MaxOutputSchemaBytes-len(frame)) + `"}`),
		},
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
