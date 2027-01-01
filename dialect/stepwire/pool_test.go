package stepwire

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// poolRecord has every field set.
func poolRecord() *PoolRecord {
	return &PoolRecord{
		Pool: "pool-b", Family: dialect.AnthropicMessages,
		Switches: dialect.Switches{ModelInPath: true, VersionInBody: "host-2023-10-16", AdaptiveThinking: true},
		Window:   200_000, MaxOutput: 32_000, ImagesIn: true,
	}
}

const poolRecordValue = `{"code":"route_moved","answer_started":false,"pool":{"pool":"pool-b",` +
	`"family":"anthropic_messages","switches":{"adaptive_thinking":true,"model_in_path":true,` +
	`"version_in_body":"host-2023-10-16"},"window":200000,"max_output":32000,"images_in":true}}`

// TestTheWireOfThePool pins the form of Veyra-Pool and of the pool record against testdata/v0.5.0.json.
func TestTheWireOfThePool(t *testing.T) {
	v := readVectors(t, "v0.5.0", 1, 0, 2)
	r := sampleRequest()
	r.Pool = "pool-a"
	kept := v.Requests[0]
	writes(t, kept.Name, r, kept.Headers)
	if got, err := ParseRequest(headerOf(kept.Headers)); err != nil || !reflect.DeepEqual(got, r) {
		t.Errorf("%s reads %+v, %v, want %+v", kept.Name, got, err, r)
	}
	for i, e := range []*Error{
		{Code: CodeRouteMoved, Pool: poolRecord()},
		{Code: CodeRouteMoved},
	} {
		kept := v.Errors[i]
		if got := e.Value(); got != kept.Value {
			t.Errorf("%s: written\n%s\nwant\n%s", kept.Name, got, kept.Value)
		}
		if got, err := ParseError(kept.Value); err != nil || !reflect.DeepEqual(got, e) {
			t.Errorf("%s: read %+v, %v, want %+v", kept.Name, got, err, e)
		}
	}
	if v.Errors[0].Value != poolRecordValue {
		t.Errorf("the vector is not the value of this file")
	}
}

// TestTheHeaderOfThePool holds Veyra-Pool to one visible name, there once or not at all.
func TestTheHeaderOfThePool(t *testing.T) {
	h, err := sampleRequest().Header()
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Values(HeaderPool); len(got) != 0 {
		t.Errorf("a step without a pool has the header %q", got)
	}
	r := sampleRequest()
	for _, bad := range []string{"a b", "é", "a\n", strings.Repeat("p", 257)} {
		r.Pool = bad
		if _, err := r.Header(); err == nil {
			t.Errorf("the pool %q is written", bad)
		}
	}
	for _, bad := range [][]string{{""}, {"a b"}, {"a", "a"}, {strings.Repeat("p", 257)}} {
		h.Del(HeaderPool)
		for _, value := range bad {
			h.Add(HeaderPool, value)
		}
		if got, err := ParseRequest(h); err == nil {
			t.Errorf("the headers %q are read as the pool %q", bad, got.Pool)
		}
	}
}

// TestEverySwitchTravels holds the record to every switch of dialect: a switch that is added and not carried would make
// the engine build for another provider than the one that was chosen.
func TestEverySwitchTravels(t *testing.T) {
	record := poolRecord()
	fields := reflect.ValueOf(&record.Switches).Elem()
	for i := range fields.NumField() {
		switch f := fields.Field(i); f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		case reflect.String:
			f.SetString("x")
		default:
			t.Fatalf("a switch of kind %s: teach this test and the wire", f.Kind())
		}
	}
	e := &Error{Code: CodeRouteMoved, Pool: record}
	got, err := ParseError(e.Value())
	if err != nil || !reflect.DeepEqual(got, e) {
		t.Fatalf("read %+v, %v, want %+v", got.Pool, err, record)
	}
	var wire struct {
		Pool struct{ Switches map[string]any }
	}
	if err := json.Unmarshal([]byte(e.Value()), &wire); err != nil || len(wire.Pool.Switches) != fields.NumField() {
		t.Errorf("%d names on the wire, want %d (%v)", len(wire.Pool.Switches), fields.NumField(), err)
	}
}

// TestThePoolRecordKeepsItsBounds: the record travels only with route_moved, whole and within 2 KiB, and names nothing
// but what the engine builds with (NR40). What cannot travel is left out and the code stays, which means "the next model".
func TestThePoolRecordKeepsItsBounds(t *testing.T) {
	var names []string
	typ := reflect.TypeFor[PoolRecord]()
	for i := range typ.NumField() {
		names = append(names, typ.Field(i).Name)
	}
	if want := []string{"Pool", "Family", "Switches", "Window", "MaxOutput", "ImagesIn"}; !slices.Equal(names, want) {
		t.Errorf("the record holds %q, want %q: no provider, address, model name or price", names, want)
	}

	read := func(e *Error) *Error {
		t.Helper()
		value := e.Value()
		if len(value) > MaxPoolErrorBytes {
			t.Errorf("%d bytes, more than %d", len(value), MaxPoolErrorBytes)
		}
		got, err := ParseError(value)
		if err != nil || got.Code != e.Code {
			t.Fatalf("%s: %+v, %v", value, got, err)
		}
		return got
	}

	// A long detail gives way to the record, not the other way round.
	long := poolRecord()
	long.Switches.VersionInBody = strings.Repeat("v", 1400)
	if got := read(&Error{Code: CodeRouteMoved, Detail: strings.Repeat(`"`, MaxDetailBytes), Pool: long}); got.Pool == nil {
		t.Error("the record gave way to the detail")
	}
	long.Switches.VersionInBody = strings.Repeat("v", MaxPoolErrorBytes)
	if got := read(&Error{Code: CodeRouteMoved, Detail: "d", Pool: long}); got.Pool != nil || got.Detail != "d" {
		t.Errorf("a record that is too long: %+v", got)
	}

	for name, change := range map[string]func(*PoolRecord){
		"no pool":                  func(p *PoolRecord) { p.Pool = "" },
		"a pool that is no name":   func(p *PoolRecord) { p.Pool = "a b" },
		"no family":                func(p *PoolRecord) { p.Family = "" },
		"no window":                func(p *PoolRecord) { p.Window = 0 },
		"no largest answer":        func(p *PoolRecord) { p.MaxOutput = 0 },
		"a switch that is no text": func(p *PoolRecord) { p.Switches.ReasoningField = "\xff" },
	} {
		p := poolRecord()
		change(p)
		if got := read(&Error{Code: CodeRouteMoved, Pool: p}); got.Pool != nil {
			t.Errorf("%s: the record travels", name)
		}
	}
	if got := read(&Error{Code: CodeBusy, Pool: poolRecord()}); got.Pool != nil {
		t.Error("a record travels with another code")
	}

	// What another program writes: the code counts, a record that does not hold up is none.
	for _, value := range []string{
		`{"code":"busy","pool":` + `{"pool":"p","family":"f","window":1,"max_output":1}}`,
		`{"code":"route_moved","pool":5}`,
		`{"code":"route_moved","pool":null}`,
		`{"code":"route_moved","pool":{"family":"f","window":1,"max_output":1}}`,
		`{"code":"route_moved","pool":{"pool":"p","family":"f","window":-1,"max_output":1}}`,
		`{"code":"route_moved","answer_started":false,"pool":{"pool":"p","family":"f"}}`,
		`{"code":"route_moved","pool":{"pool":"p","family":"f","window":1,"max_output":1},"x":"` + strings.Repeat("x", MaxPoolErrorBytes) + `"}`,
	} {
		if got, err := ParseError(value); err != nil || got.Pool != nil {
			t.Errorf("%.80s: %+v, %v", value, got, err)
		}
	}
}

// TestTheNamesOfTheSwitchesOfOpenAIResponses: a hop of another release finds these switches under these names only.
func TestTheNamesOfTheSwitchesOfOpenAIResponses(t *testing.T) {
	record := poolRecord()
	record.Switches = dialect.Switches{NoMaxOutput: true, NoCacheRetention: true, ToolsAsNamespaces: true}
	value := (&Error{Code: CodeRouteMoved, Pool: record}).Value()
	want := `"switches":{"no_max_output":true,"no_cache_retention":true,"tools_as_namespaces":true}`
	if !strings.Contains(value, want) {
		t.Errorf("the value is %s, want it to hold %s", value, want)
	}
}

// TestTheNameOfTheSwitchForNoEffort: the same for the switch of a route without effort, which port stores under this
// name as well.
func TestTheNameOfTheSwitchForNoEffort(t *testing.T) {
	record := poolRecord()
	record.Switches = dialect.Switches{NoEffort: true}
	value := (&Error{Code: CodeRouteMoved, Pool: record}).Value()
	if want := `"switches":{"no_effort":true}`; !strings.Contains(value, want) {
		t.Errorf("the value is %s, want it to hold %s", value, want)
	}
}
