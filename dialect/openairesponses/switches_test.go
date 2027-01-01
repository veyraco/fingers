package openairesponses_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
)

// hosted is the profile of a provider that takes no largest output, no temperature, no lifetime of its cache and no
// function outside a namespace.
var hosted = dialect.Switches{NoMaxOutput: true, NoCacheRetention: true, ToolsAsNamespaces: true, NoTemperature: true}

// TestAFieldThatAProfileLeavesOutIsAbsent: with the switches of a profile that refuses them, none of the fields is in
// the body, whatever the options of the step ask for. The rest of the request says what it always says.
func TestAFieldThatAProfileLeavesOutIsAbsent(t *testing.T) {
	sent := body(t, request{
		record: hosted, parts: []string{"Rules."}, tools: tools(), blocks: []dialect.Block{order("go")},
		options: dialect.StepOptions{Temperature: new(float32), LongCache: true, CacheKey: "run-1"},
	})
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(sent, &fields); err != nil {
		t.Fatalf("%v: %s", err, sent)
	}
	for _, name := range []string{
		"max_output_tokens", "temperature", "top_p", "top_logprobs", "truncation", "metadata", "user",
		"safety_identifier", "prompt_cache_retention", "previous_response_id", "conversation", "background", "prompt",
		"max_tool_calls", "moderation", "multi_agent",
	} {
		if value, ok := fields[name]; ok {
			t.Errorf("%q is in the request: %s", name, value)
		}
	}
	if string(fields["store"]) != "false" || string(fields["stream"]) != "true" {
		t.Errorf("store is %s and stream is %s", fields["store"], fields["stream"])
	}
	if !bytes.HasPrefix(fields["input"], []byte(`[{"type":"message","role":"developer","content":"Rules."}`)) {
		t.Errorf("the input is %s", fields["input"])
	}
}

// TestEachSwitchLeavesOutItsOwnField: a switch that is off leaves the field of another one where it was.
func TestEachSwitchLeavesOutItsOwnField(t *testing.T) {
	asked := request{blocks: []dialect.Block{order("go")}, options: dialect.StepOptions{LongCache: true}}
	for _, c := range []struct {
		switches    dialect.Switches
		max, keeper bool
	}{
		{dialect.Switches{}, true, true},
		{dialect.Switches{NoMaxOutput: true}, false, true},
		{dialect.Switches{NoCacheRetention: true}, true, false},
		{dialect.Switches{ToolsAsNamespaces: true}, true, true},
	} {
		asked.record = c.switches
		sent := body(t, asked)
		if got := bytes.Contains(sent, []byte(`"max_output_tokens":4096`)); got != c.max {
			t.Errorf("%+v: max_output_tokens %t", c.switches, got)
		}
		if got := bytes.Contains(sent, []byte(`"prompt_cache_retention":"24h"`)); got != c.keeper {
			t.Errorf("%+v: prompt_cache_retention %t", c.switches, got)
		}
	}
}

// TestFunctionsGoIntoOneNamespace: the functions are the same ones, under the names they had, inside one namespace. A
// request without tools has no namespace, and the forced choice names the function as before.
func TestFunctionsGoIntoOneNamespace(t *testing.T) {
	asked := request{
		tools: tools(), blocks: []dialect.Block{order("go")}, options: dialect.StepOptions{ForceTool: "read"},
	}
	plain := body(t, asked)
	asked.record = dialect.Switches{ToolsAsNamespaces: true}
	grouped := body(t, asked)

	_, rest, _ := bytes.Cut(plain, []byte(`,"tools":[`))
	list, _, _ := bytes.Cut(rest, []byte(`],"input":`))
	want := `,"tools":[{"type":"namespace","name":"fingers","description":"The tools of this conversation.","tools":[` +
		string(list) + `]}],"input":`
	if !strings.Contains(string(grouped), want) {
		t.Errorf("got %s, want it to hold %s", grouped, want)
	}
	if !bytes.Contains(grouped, []byte(`"tool_choice":{"type":"function","name":"read"}`)) {
		t.Errorf("the choice changed: %s", grouped)
	}
	asked.tools, asked.options = nil, dialect.StepOptions{}
	if sent := body(t, asked); bytes.Contains(sent, []byte("namespace")) {
		t.Errorf("a namespace without tools: %s", sent)
	}
}

const (
	created   = `data: {"type":"response.created","response":{"model":"m-1"}}` + "\n\n"
	completed = `data: {"type":"response.completed","response":{"model":"m-1","usage":{"input_tokens":3,"output_tokens":9}}}` + "\n\n"
)

func delta(text string) string {
	return `data: {"type":"response.output_text.delta","delta":"` + text + `"}` + "\n\n"
}

func callItem(event string, output int, id, arguments string) string {
	at := string(rune('0' + output))
	return `data: {"type":"response.output_item.` + event + `","output_index":` + at + `,"item":{"type":"function_call",` +
		`"call_id":"` + id + `","namespace":"fingers","name":"read","arguments":"` + arguments + `"}}` + "\n\n"
}

// read feeds a stream to a reader of a record and returns what came out.
func read(t *testing.T, s dialect.Switches, largest uint32, stream string) (events []dialect.Event, complete bool) {
	t.Helper()
	m := record(s)
	m.MaxOutput = largest
	r := openairesponses.Family{}.NewReader(m)
	if err := r.Feed([]byte(stream), func(e dialect.Event) {
		e.Text, e.Tool, e.CallID, e.Namespace = bytes.Clone(e.Text), bytes.Clone(e.Tool), bytes.Clone(e.CallID),
			bytes.Clone(e.Namespace)
		events = append(events, e)
	}); err != nil {
		t.Fatal(err)
	}
	return events, r.Complete()
}

// outcome returns the text of an answer and the reason it stopped for; ended holds the indexes of the calls that ended.
func outcome(events []dialect.Event) (text string, stop dialect.StopReason, ended []int, usage dialect.Usage) {
	for _, e := range events {
		switch e.Kind {
		case dialect.EventTextDelta:
			text += string(e.Text)
		case dialect.EventStop:
			stop = e.Stop
		case dialect.EventToolCallEnd:
			ended = append(ended, e.Index)
		case dialect.EventUsage:
			usage = e.Usage
		}
	}
	return text, stop, ended, usage
}

// TestAnAnswerWithoutItsCompletionIsNotComplete: only "response.completed" makes an answer whole. A stream that ends
// before it, also behind "[DONE]" or past the largest output of the record, is an answer that broke.
func TestAnAnswerWithoutItsCompletionIsNotComplete(t *testing.T) {
	for _, s := range []dialect.Switches{{}, hosted} {
		for _, stream := range []string{
			created, created + delta("hello"), created + delta("hello") + "data: [DONE]\n\n",
			created + delta("a long answer that is past any limit of two tokens"),
			created + callItem("added", 0, "c1", "") + callItem("done", 0, "c1", "{}"),
		} {
			events, complete := read(t, s, 2, stream)
			if _, stop, ended, _ := outcome(events); complete || stop != 0 || len(ended) != 0 {
				t.Errorf("%+v %q: complete=%t stop=%d ended=%v", s, stream, complete, stop, ended)
			}
		}
	}
}

// TestTheReaderCutsAtTheLargestOutput: where the request cannot say the largest output, the reader drops what is past
// it and tells the answer as cut. Four bytes count as one token. The count of the provider is kept.
func TestTheReaderCutsAtTheLargestOutput(t *testing.T) {
	cut := dialect.Switches{NoMaxOutput: true}
	stream := created + delta("12345") + delta("67890") + delta("more") + completed

	events, complete := read(t, cut, 2, stream)
	text, stop, _, usage := outcome(events)
	if !complete || text != "12345678" || stop != dialect.StopMaxOutput || usage.Output != 9 {
		t.Errorf("complete=%t text=%q stop=%d out=%d", complete, text, stop, usage.Output)
	}
	// Exactly at the limit nothing is cut.
	events, _ = read(t, cut, 2, created+delta("12345678")+completed)
	if text, stop, _, _ := outcome(events); text != "12345678" || stop != dialect.StopEnd {
		t.Errorf("at the limit: text=%q stop=%d", text, stop)
	}
	// A letter of two bytes is never cut in two.
	events, _ = read(t, cut, 1, created+delta("abcé")+completed)
	if text, stop, _, _ := outcome(events); text != "abc" || stop != dialect.StopMaxOutput {
		t.Errorf("inside a letter: text=%q stop=%d", text, stop)
	}
	// Without the switch, and without a largest output, the answer is whole.
	for name, c := range map[string]struct {
		s       dialect.Switches
		largest uint32
	}{"switch off": {dialect.Switches{}, 2}, "no limit": {cut, 0}} {
		events, _ = read(t, c.s, c.largest, stream)
		if text, stop, _, _ := outcome(events); text != "1234567890more" || stop != dialect.StopEnd {
			t.Errorf("%s: text=%q stop=%d", name, text, stop)
		}
	}
}

// TestACallPastTheCutNeverEnds: a call that was finished before the cut ends, and one that the cut reached, in its
// arguments or behind the text that filled the answer, does not: it never runs.
func TestACallPastTheCutNeverEnds(t *testing.T) {
	cut := dialect.Switches{NoMaxOutput: true}
	first := callItem("added", 0, "c1", "") + callItem("done", 0, "c1", "{}")
	second := callItem("added", 1, "c2", "") + callItem("done", 1, "c2", `{\"path\":\"a long name of a file\"}`)
	third := callItem("added", 2, "c3", "") + callItem("done", 2, "c3", "{}")

	events, complete := read(t, cut, 3, created+first+second+third+completed)
	_, stop, ended, _ := outcome(events)
	if !complete || stop != dialect.StopMaxOutput || len(ended) != 1 || ended[0] != 0 {
		t.Errorf("complete=%t stop=%d ended=%v", complete, stop, ended)
	}
	starts := 0
	for _, e := range events {
		if e.Kind == dialect.EventToolCallStart {
			starts++
		}
	}
	if starts != 2 {
		t.Errorf("%d calls started, want the two that came before the cut", starts)
	}
}

// TestACallKeepsItsNamespace: the reader hands on the namespace of a call, and the history sends it back with the call.
// A call without one, as every call of an older journal, and a namespace that this family did not write, are sent as
// before.
func TestACallKeepsItsNamespace(t *testing.T) {
	stream := created + callItem("added", 0, "c1", "") + callItem("done", 0, "c1", "{}") + completed
	for _, on := range []bool{true, false} {
		events, _ := read(t, dialect.Switches{ToolsAsNamespaces: on}, 0, stream)
		want := ""
		if on {
			want = "fingers"
		}
		for _, e := range events {
			if e.Kind == dialect.EventToolCallStart && (string(e.Namespace) != want || string(e.Tool) != "read") {
				t.Errorf("switch %t: namespace %q of the tool %q", on, e.Namespace, e.Tool)
			}
		}
	}

	for namespace, want := range map[string]string{
		"": `"call_id":"c1","name":"read"`, "other": `"call_id":"c1","name":"read"`,
		"fingers": `"call_id":"c1","name":"read","namespace":"fingers"`,
	} {
		call := called("c1", "read", "{}")
		call.Namespace = namespace
		sent := body(t, request{blocks: []dialect.Block{answer(call)}})
		if !strings.Contains(string(sent), want) || strings.Contains(string(sent), "other") {
			t.Errorf("namespace %q: %s", namespace, sent)
		}
	}
}
