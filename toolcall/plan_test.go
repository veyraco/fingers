package toolcall

import (
	"fmt"
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall/schema"
)

const (
	echoSchema = `{"type":"object","properties":{"value":{"type":"string"},"n":{"type":"integer"}},"required":["value"]}`
	editSchema = `{"type":"object","properties":{"path":{"type":"string"},"edits":{"type":"array","items":{"type":"object",
		"properties":{"oldText":{"type":"string"},"newText":{"type":"string"}},"required":["oldText","newText"]}}},"required":["path","edits"]}`
)

func TestRepairOfTheEditArguments(t *testing.T) {
	const want = `{"path":"a","edits":[{"oldText":"x","newText":"y"}]}`
	for src, want := range map[string]string{
		want: want,
		`{"path":"a","edits":"[{\"oldText\":\"x\",\"newText\":\"y\"}]"}`:                   want,
		`{"path":"a","edits":"{\"oldText\":\"x\",\"newText\":\"y\"}"}`:                     want,
		`{"path":"a","edits":{"oldText":"x","newText":"y"}}`:                               want,
		`{"path":"a","oldText":"x","newText":"y"}`:                                         want,
		`{"path":"a","edits":[{"oldText":"1","newText":"2"}],"oldText":"x","newText":"y"}`: `{"path":"a","edits":[{"oldText":"1","newText":"2"},{"oldText":"x","newText":"y"}]}`,
		// What is none of the three forms stays for the validation.
		`{"path":"a","edits":"[{"}`:            `{"path":"a","edits":"[{"}`,
		`{"path":"a","edits":"7"}`:             `{"path":"a","edits":"7"}`,
		`{"path":"a","edits":{"oldText":"x"}}`: `{"path":"a","edits":{"oldText":"x"}}`,
		`{"path":"a","oldText":"x"}`:           `{"path":"a","oldText":"x"}`,
	} {
		args, err := schema.ParseArguments([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := schema.Append(nil, repair("edit", args), 1<<20)
		if err != nil || string(out) != want {
			t.Errorf("%s became %s (%v), want %s", src, out, err, want)
		}
		if other := repair("mcp__a__edit", args); other != args {
			t.Errorf("the arguments of another tool were repaired: %s", src)
		}
	}
}

// What was repaired and coerced is what is digested and sent; what cannot be used gets a result and is never started.
func TestPlanning(t *testing.T) {
	var sent []string
	record := func(args string) (port.ToolResult, error) {
		sent = append(sent, args)
		return ok("ok"), nil
	}
	b := newBench(t, map[string]stub{
		"echo": {schema: echoSchema, do: record}, "edit": {schema: editSchema, do: record}, "bare": {do: record},
		"broken": {schema: `[]`}, "box": {sandbox: true},
	})
	b.deps.Limits.ParallelReads = 1 // so that sent has the order of the calls
	out, err := b.run1(nil,
		call(1, "echo", `{"value":5,"n":"7"}`),
		call(2, "edit", `{"path":"a","oldText":"x","newText":"y"}`),
		call(3, "tools__run", `{"name":"echo","arguments":{"value":"in"}}`),
		call(4, "tools__run", `{"name":"echo","arguments":"{\"value\":\"text\"}"}`),
		call(5, "bare", " "),
		call(6, "echo", `{"value":"a`),
		call(7, "echo", `{"n":1}`),
		call(8, "nothing", `{}`),
		call(9, "tools__run", `{"name":"nothing"}`),
		call(10, "tools__run", `{"name":"tools__run"}`),
		call(11, "tools__run", `{}`),
		call(12, "bare", `{"n":1e999}`),
		call(13, "bare", `{"s":"\ud800"}`),
		call(14, "broken", `{}`),
		call(15, "box", `{"a":{"$serde_json::private::RawValue":"1"}}`),
		call(16, "echo", `[]`),
	)
	wantOutcome(t, out, err, Continue, 0, strings.Join([]string{
		"c1:ok", "c2:ok", "c3:ok", "c4:ok", "c5:ok",
		`c6:!Invalid arguments for tool "echo": not valid JSON: unexpected end in a string at byte 11`,
		"c7:!Validation failed for tool \"echo\":\n  - value: missing",
		"c8:!Tool nothing not found", "c9:!Tool nothing not found", "c10:!Tool tools__run not found",
		"c11:!Validation failed for tool \"tools__run\":\n  - name: missing",
		`c12:!Invalid arguments for tool "bare": a number is outside the range of a double`,
		string(out.Results[12].Call.ProviderID) + ":!" + string(out.Results[12].Result.Body),
		"c14:!Tool broken failed: internal error.",
		`c15:!Invalid arguments for tool "box": a member has a reserved name`,
		`c16:!Invalid arguments for tool "echo": Tool arguments must be a JSON object`,
	}, " | "))
	if body := string(out.Results[12].Result.Body); !strings.HasPrefix(body, `Invalid arguments for tool "bare": `) {
		t.Errorf("half of a character gave %q", body)
	}
	want := []string{
		`{"n":7,"value":"5"}`, `{"edits":[{"newText":"y","oldText":"x"}],"path":"a"}`, `{"value":"in"}`, `{"value":"text"}`, `{}`,
	}
	if fmt.Sprint(sent) != fmt.Sprint(want) {
		t.Errorf("sent %q, want %q", sent, want)
	}
	for i, r := range out.Results {
		if i >= 5 {
			if !r.Key.Run.IsZero() || b.count("start "+r.Call.ProviderID) > 0 || r.Result.Label != port.LabelInside {
				t.Errorf("%s failed in planning and has the key %s and the label %d", r.Call.ProviderID, r.Key, r.Result.Label)
			}
			continue
		}
		if r.Plan.Digest != core.DigestOf(r.Plan.Tool, []byte(want[i])) || r.Key.Epoch != 5 || r.Key.Turn != 1 || r.Key.Call != r.Call.Number {
			t.Errorf("%s has the plan %+v and the key %s", r.Call.ProviderID, r.Plan, r.Key)
		}
	}
	if d := string(out.Results[13].Result.Details); !strings.Contains(d, "error") {
		t.Errorf("the details of an internal error are %q", d)
	}
}

func TestArgumentCaps(t *testing.T) {
	b := newBench(t, map[string]stub{"echo": {schema: echoSchema}, "bare": {}})
	b.deps.Limits = Limits{ArgumentBytes: 40, ArgumentValues: 4}
	out, err := b.run1(nil,
		call(1, "bare", `{ "a" : "`+strings.Repeat("x", 32)+`" }`), // 40 bytes once the white space is gone
		call(2, "bare", `{"a":"`+strings.Repeat("x", 33)+`"}`),
		call(3, "bare", `{"a":[1,2]}`),
		call(4, "bare", `{"a":[1,2,3]}`),
	)
	wantOutcome(t, out, err, Continue, 0, "c1:ok | "+
		`c2:!Tool call "bare" was not executed: its arguments are too large (more than 40 bytes; the limit is 40 bytes). Send smaller arguments.`+
		` | c3:ok | `+
		`c4:!Tool call "bare" was not executed: its arguments are too large (13 bytes; the limit is 40 bytes). Send smaller arguments.`)
	if l := (Limits{}).withDefaults(); l != (Limits{10, 3, 5, 524288, 65536}) {
		t.Errorf("the defaults are %+v", l)
	}
}

// The text of thousands of errors stays within the limit of a result.
func TestLongValidationErrorsAreCut(t *testing.T) {
	b := newBench(t, map[string]stub{"list": {schema: `{"properties":{"l":{"items":{"type":"number"}}}}`}})
	out, err := b.run1(nil, call(1, "list", `{"l":["é"`+strings.Repeat(`,"é"`, 5000)+`]}`))
	if err != nil {
		t.Fatal(err)
	}
	if r := out.Results[0].Result; len(r.Body) > 1<<10 || !r.Truncated || r.Status != port.ToolError {
		t.Errorf("a result of %d bytes, truncated: %v", len(r.Body), r.Truncated)
	}
}

func TestCallNumbersAscend(t *testing.T) {
	for _, calls := range [][]port.ToolCall{
		{call(0, "bare", `{}`)}, {call(2, "bare", `{}`), call(1, "bare", `{}`)}, {call(1, "bare", `{}`), call(1, "bare", `{}`)},
	} {
		b := newBench(t, map[string]stub{"bare": {}})
		if out, err := b.run1(nil, calls...); err == nil || len(b.log) > 0 {
			t.Errorf("the numbers %d gave %+v", calls[0].Number, out)
		}
	}
}

// The plan of the owner is checked, because a wrong digest or effect would break the rules on changes.
func TestBadPlansAreRefused(t *testing.T) {
	canonical := []byte(`{}`)
	good := port.ToolPlan{
		Tool: "a", Effect: core.EffectRepeatable, Scope: core.ScopeInside, Canonical: canonical, Digest: core.DigestOf("a", canonical),
		Approval: port.ApprovalNone,
	}
	if err := checkPlan("a", good); err != nil {
		t.Error(err)
	}
	for name, spoil := range map[string]func(*port.ToolPlan){
		"tool":     func(p *port.ToolPlan) { p.Tool = "b" },
		"effect":   func(p *port.ToolPlan) { p.Effect = 0 },
		"scope":    func(p *port.ToolPlan) { p.Scope = 0 },
		"approval": func(p *port.ToolPlan) { p.Approval = 0 },
		"digest":   func(p *port.ToolPlan) { p.Canonical = []byte(`{"a":1}`) },
	} {
		p := good
		if spoil(&p); checkPlan("a", p) == nil {
			t.Errorf("a plan with a bad %s was accepted", name)
		}
	}
}
