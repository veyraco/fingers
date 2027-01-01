// Package conformance_test checks that the recorded files follow the formats this folder describes: the scenarios of
// loop/ (FORMAT.md) and the transcripts of rpc/ (rpc/README.md), and that no recorded file was lost (counts.json). It
// runs no engine. It uses the standard library only, so that it also runs without a module.
package conformance_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// The files of the old code that the scenarios of the loop come from, as the source of a scenario names them: the files of
// the upstream version PI v1.6.0 with these names (FORMAT.md).
var legacySources = []string{
	"packages/agent/src/agent-loop.ts",
	"packages/agent/src/agent.ts",
	"packages/agent/test/agent-loop.test.ts",
	"packages/agent/test/agent.test.ts",
	"packages/agent/test/e2e.test.ts",
}

// The number of legacy test cases of the loop. Each has a scenario of its own.
const legacyLoopCases = 91

// The number of scenarios for the faults of the old code. Their source is the code itself, not a test case.
const legacyFaultScenarios = 6

type object = map[string]any

type scenario struct {
	Format string `json:"format"`
	ID     string `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
	Note   string `json:"note"`
	Entry  string `json:"entry"`
	Start  struct {
		System     string    `json:"system"`
		Tools      *[]string `json:"tools"`
		Transcript []message `json:"transcript"`
		Thinking   string    `json:"thinking"`
		Session    string    `json:"session"`
	} `json:"start"`
	Settings struct {
		ToolExecution  string            `json:"toolExecution"`
		Steering       string            `json:"steering"`
		FollowUp       string            `json:"followUp"`
		KeepLast       int               `json:"keepLast"`
		Roles          map[string]string `json:"roles"`
		RecordIdentity bool              `json:"recordIdentity"`
	} `json:"settings"`
	Tools []struct {
		Name    string `json:"name"`
		Effect  string `json:"effect"`
		Schema  object `json:"schema"`
		Collect *struct {
			Fields []string `json:"fields"`
			Into   string   `json:"into"`
		} `json:"collect"`
	} `json:"tools"`
	Model []struct {
		Turn   int          `json:"turn"`
		Events []modelEvent `json:"events"`
		Throw  string       `json:"throw"`
	} `json:"model"`
	ToolResults map[string]struct {
		Text       *string `json:"text"`
		IsError    bool    `json:"isError"`
		AfterMs    int     `json:"afterMs"`
		Details    object  `json:"details"`
		Structured object  `json:"structured"`
		Usage      object  `json:"usage"`
		Terminate  bool    `json:"terminate"`
		Updates    []struct {
			Text    string `json:"text"`
			AfterMs int    `json:"afterMs"`
		} `json:"updates"`
		Throw string `json:"throw"`
		Never bool   `json:"never"`
	} `json:"toolResults"`
	Hooks []struct {
		At       string    `json:"at"`
		DelayMs  int       `json:"delayMs"`
		Throw    string    `json:"throw"`
		Never    bool      `json:"never"`
		Messages []message `json:"messages"`
		Context  []message `json:"context"`
		Model    string    `json:"model"`
		Thinking string    `json:"thinking"`
		Decision string    `json:"decision"`
		Args     object    `json:"args"`
		Block    *struct {
			Reason    string `json:"reason"`
			Terminate bool   `json:"terminate"`
		} `json:"block"`
		Patch *struct {
			Text       string `json:"text"`
			Structured object `json:"structured"`
			Details    object `json:"details"`
			Usage      object `json:"usage"`
			IsError    *bool  `json:"isError"`
			Terminate  *bool  `json:"terminate"`
		} `json:"patch"`
	} `json:"hooks"`
	Listeners []struct {
		On      string `json:"on"`
		Message string `json:"message"`
		Call    string `json:"call"`
		DelayMs int    `json:"delayMs"`
		Fail    string `json:"fail"`
	} `json:"listeners"`
	Inputs    []object `json:"inputs"`
	Deviation *string  `json:"deviation"`
	Expect    *result  `json:"expect"`
	Legacy    *result  `json:"legacy"`
}

type modelEvent struct {
	T      string `json:"t"`
	V      any    `json:"v"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Args   object `json:"args"`
	Reason string `json:"reason"`
	Error  string `json:"error"`
}

type message struct {
	ID           string            `json:"id"`
	Role         string            `json:"role"`
	Text         string            `json:"text"`
	Sections     map[string]string `json:"sections"`
	ToolsAdded   []string          `json:"toolsAdded"`
	ToolsRemoved []string          `json:"toolsRemoved"`
	Blocks       []modelEvent      `json:"blocks"`
	Stop         string            `json:"stop"`
	Error        string            `json:"error"`
	Call         string            `json:"call"`
	Tool         string            `json:"tool"`
	IsError      bool              `json:"isError"`
	Details      object            `json:"details"`
	Usage        object            `json:"usage"`
	Ms           *int              `json:"ms"`
}

type result struct {
	Events       []object  `json:"events"`
	Transcript   []message `json:"transcript"`
	RequestCount *int      `json:"requestCount"`
	Requests     []struct {
		Turn     int      `json:"turn"`
		Messages []string `json:"messages"`
		Tools    []string `json:"tools"`
		Model    string   `json:"model"`
		Thinking string   `json:"thinking"`
		Session  string   `json:"session"`
		Identity object   `json:"identity"`
	} `json:"requests"`
	Executions []struct {
		Call string `json:"call"`
		Args object `json:"args"`
	} `json:"executions"`
	Queued *struct {
		Steer    []string `json:"steer"`
		FollowUp []string `json:"followUp"`
		Next     []string `json:"next"`
	} `json:"queued"`
	Errors []struct {
		Input int    `json:"input"`
		Code  string `json:"code"`
	} `json:"errors"`
	Stalled   bool     `json:"stalled"`
	Unhandled []string `json:"unhandled"`
}

// The fields of each event: those that are always there, then those that may be.
var eventFields = map[string][2][]string{
	"agent_start":           {},
	"turn_start":            {{"turn"}},
	"message_start":         {{"message"}},
	"message_end":           {{"message"}},
	"message_update":        {{"message", "block", "kind"}, {"text", "call"}},
	"tool_execution_start":  {{"call", "tool", "args"}},
	"tool_execution_update": {{"call", "text"}},
	"tool_execution_end":    {{"call", "isError"}, {"structured", "terminate"}},
	"turn_end":              {{"turn", "message", "toolResults"}},
	"agent_end":             {{"messages"}},
	"provider_event":        {{"data"}},
	"step":                  {{"at"}},
	"listener_settled":      {{"on"}},
	"run_idle":              {{"run"}},
}

var (
	positionPattern = regexp.MustCompile(`^(?:start|run:(\d+):idle|turn:(\d+):(?:prepare|request|event:[1-9]\d*|after_answer|tools|finish)|call:([^:]+):(?:before|running|after|end))$`)
	hookPattern     = regexp.MustCompile(`^(?:turn:\d+:(?:prepare|request|finish)|call:[^:]+:(?:before|after))$`)
	sourcePattern   = regexp.MustCompile(`^(?:PI v1\.6\.0: (packages/\S+)|scenario (\S+)) :: \S.*$`)
	idPattern       = regexp.MustCompile(`^loop/[a-z0-9-]+-(\d{3})$`)
	actions         = []string{"prompt", "continue", "steer", "followUp", "cancel", "reset", "set"}
)

func decode(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("text after the end of the value")
	}
	return nil
}

func readScenarios(t *testing.T) map[string]scenario {
	t.Helper()
	paths, err := filepath.Glob("loop/*.json")
	if err != nil {
		t.Fatal(err)
	}
	all := make(map[string]scenario, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var s scenario
		if err := decode(data, &s); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		all[path] = s
	}
	return all
}

func TestScenariosFollowTheFormat(t *testing.T) {
	numbers := map[string]string{}
	for path, s := range readScenarios(t) {
		t.Run(s.ID, func(t *testing.T) {
			if s.Format != "fingers.scenario.v1" {
				t.Errorf("format is %q", s.Format)
			}
			if filepath.ToSlash(path) != s.ID+".json" {
				t.Errorf("the id does not match the path %s", path)
			}
			if match := idPattern.FindStringSubmatch(s.ID); match == nil {
				t.Error("the id is not loop/<name>-<number>")
			} else if other, taken := numbers[match[1]]; taken {
				t.Errorf("the number is also used by %s", other)
			} else {
				numbers[match[1]] = s.ID
			}
			if s.Title == "" {
				t.Error("there is no title")
			}
			if match := sourcePattern.FindStringSubmatch(s.Source); match == nil {
				t.Errorf("the source %q is not PI v1.6.0: <file> :: <name> or scenario <id> :: <name>", s.Source)
			} else if match[1] != "" && !slices.Contains(legacySources, match[1]) {
				t.Errorf("no scenario comes from the file %s", match[1])
			} else if match[1] == "" && match[2] != s.ID {
				t.Errorf("the source names the scenario %s: a case that PI does not have is its own source", match[2])
			}
			checkScript(t, s)
			if s.Expect == nil {
				t.Fatal("there is no expect")
			}
			if s.Expect.Stalled || s.Expect.Unhandled != nil {
				t.Error("stalled and unhandled belong to legacy only")
			}
			checkResult(t, "expect", s, *s.Expect)
			if s.Deviation == nil {
				if s.Legacy != nil {
					t.Error("legacy without a deviation")
				}
				return
			}
			if s.Legacy == nil {
				t.Fatal("a deviation without the legacy result")
			}
			if reflect.DeepEqual(s.Expect, s.Legacy) {
				t.Errorf("the legacy result already is what %s asks for", *s.Deviation)
			}
			checkResult(t, "legacy", s, *s.Legacy)
		})
	}
}

// checkScript checks the parts of a scenario that a person writes.
func checkScript(t *testing.T, s scenario) {
	t.Helper()
	if s.Entry != "" && s.Entry != "loop" {
		t.Errorf("entry is %q", s.Entry)
	}
	oneOf(t, "toolExecution", s.Settings.ToolExecution, "", "parallel", "sequential")
	oneOf(t, "steering", s.Settings.Steering, "", "one-at-a-time", "all")
	oneOf(t, "followUp", s.Settings.FollowUp, "", "one-at-a-time", "all")
	for role, use := range s.Settings.Roles {
		oneOf(t, "the use of role "+role, use, "omit", "user")
	}
	var tools []string
	for _, tool := range s.Tools {
		if tool.Name == "" || slices.Contains(tools, tool.Name) {
			t.Errorf("tool %q has no name or is there twice", tool.Name)
		}
		tools = append(tools, tool.Name)
		oneOf(t, "the effect of "+tool.Name, tool.Effect, "reads", "repeatable", "repeatable_with_key", "not_repeatable")
		if tool.Schema["type"] != "object" {
			t.Errorf("the schema of %s does not describe an object", tool.Name)
		}
	}
	if s.Start.Tools != nil {
		for _, name := range *s.Start.Tools {
			if !slices.Contains(tools, name) {
				t.Errorf("start names the unknown tool %s", name)
			}
		}
	}

	var calls []string
	for i, turn := range s.Model {
		if turn.Turn != i+1 {
			t.Errorf("answer %d is for turn %d", i+1, turn.Turn)
		}
		if (turn.Throw == "") == (len(turn.Events) == 0) {
			t.Errorf("turn %d needs either events or throw", turn.Turn)
		}
		for j, event := range turn.Events {
			if (event.T == "stop") != (j == len(turn.Events)-1) {
				t.Errorf("turn %d: stop is not the last event, or there are two", turn.Turn)
			}
			switch event.T {
			case "stop":
				checkStop(t, event.Reason, event.Error)
			case "tool_call":
				if event.ID == "" || slices.Contains(calls, event.ID) {
					t.Errorf("call %q has no id or is there twice", event.ID)
				}
				calls = append(calls, event.ID)
				checkBlock(t, event)
			case "provider":
			default:
				checkBlock(t, event)
			}
		}
	}
	for id, toolResult := range s.ToolResults {
		if !slices.Contains(calls, id) {
			t.Errorf("there is a result for the unknown call %s", id)
		}
		ways := 0
		for _, set := range []bool{toolResult.Text != nil, toolResult.Throw != "", toolResult.Never} {
			if set {
				ways++
			}
		}
		if ways != 1 {
			t.Errorf("the result of %s needs one of text, throw and never", id)
		}
	}

	position := func(at string) {
		match := positionPattern.FindStringSubmatch(at)
		if match == nil {
			t.Errorf("%q is no position", at)
			return
		}
		if match[3] != "" && !slices.Contains(calls, match[3]) {
			t.Errorf("%s names an unknown call", at)
		}
	}
	for _, hook := range s.Hooks {
		position(hook.At)
		if !hookPattern.MatchString(hook.At) {
			t.Errorf("no hook can sit at %s", hook.At)
		}
		oneOf(t, "a decision", hook.Decision, "", "end", "continue")
	}
	for i, input := range s.Inputs {
		at, _ := input["at"].(string)
		position(at)
		if len(input) != 2 || !slices.ContainsFunc(actions, func(action string) bool { return input[action] != nil }) {
			t.Errorf("input %d needs a position and one action", i+1)
		}
	}
	for _, listener := range s.Listeners {
		if _, known := eventFields[listener.On]; !known {
			t.Errorf("a listener waits for the unknown event %s", listener.On)
		}
	}
	for _, written := range s.Start.Transcript {
		checkMessage(t, written)
	}
}

// checkResult checks a result by itself: every event is well formed, every message that an event names exists, and
// each call has one result, which is the rule the next request depends on.
func checkResult(t *testing.T, name string, s scenario, r result) {
	t.Helper()
	if r.Events == nil || r.Transcript == nil || r.RequestCount == nil {
		t.Errorf("%s needs events, transcript and requestCount", name)
		return
	}
	if *r.RequestCount != len(r.Requests) {
		t.Errorf("%s counts %d requests and lists %d", name, *r.RequestCount, len(r.Requests))
	}

	known := map[string]message{}
	for _, m := range r.Transcript {
		if _, twice := known[m.ID]; twice || m.ID == "" {
			t.Errorf("%s: message id %q is empty or there twice", name, m.ID)
		}
		known[m.ID] = m
		checkMessage(t, m)
	}
	// Everything the run says about its messages must be true of the transcript at the end.
	exists := func(where, id string) {
		if _, ok := known[id]; !ok {
			t.Errorf("%s: %s names the unknown message %q", name, where, id)
		}
	}

	open, started, ended := "", 0, 0
	for i, event := range r.Events {
		kind, _ := event["type"].(string)
		where := fmt.Sprintf("event %d (%s)", i+1, kind)
		if err := checkFields(event); err != nil {
			t.Errorf("%s: %s: %v", name, where, err)
			continue
		}
		switch kind {
		case "message_start":
			if open != "" {
				t.Errorf("%s: %s begins inside message %s", name, where, open)
			}
			open = event["message"].(string)
			exists(where, open)
		case "message_update", "message_end":
			if event["message"] != open {
				t.Errorf("%s: %s is outside its message", name, where)
			}
			if kind == "message_end" {
				open = ""
			}
		case "turn_end":
			exists(where, event["message"].(string))
			var want []any
			for _, call := range callsOf(known[event["message"].(string)]) {
				want = append(want, call)
			}
			if got := event["toolResults"].([]any); !slices.Equal(got, want) {
				t.Errorf("%s: %s lists the results %v, the answer has the calls %v", name, where, got, want)
			}
		case "agent_end":
			for _, id := range event["messages"].([]any) {
				exists(where, id.(string))
			}
			ended++
		case "agent_start":
			started++
		case "step":
			if !hookPattern.MatchString(event["at"].(string)) {
				t.Errorf("%s: %s has the position %v", name, where, event["at"])
			}
		}
	}
	if started != ended && !r.Stalled {
		t.Errorf("%s: %d runs began and %d ended", name, started, ended)
	}

	for _, request := range r.Requests {
		if len(request.Messages) == 0 {
			t.Errorf("%s: the request of turn %d is empty", name, request.Turn)
		}
	}
	var ran []string
	for _, execution := range r.Executions {
		if slices.Contains(ran, execution.Call) {
			t.Errorf("%s: call %s ran twice", name, execution.Call)
		}
		ran = append(ran, execution.Call)
		if _, ok := s.ToolResults[execution.Call]; !ok {
			t.Errorf("%s: call %s ran without a result in the scenario", name, execution.Call)
		}
	}
	for _, refused := range r.Errors {
		if refused.Input < 1 || refused.Input > len(s.Inputs) {
			t.Errorf("%s: there is no input %d", name, refused.Input)
		}
		oneOf(t, "a refusal", refused.Code, "busy", "nothing_to_continue", "answer_is_last")
	}
	if name == "expect" {
		checkCallsAnswered(t, r.Transcript)
	}
}

// checkCallsAnswered checks that the results of an answer follow it directly, one for each call, in call order.
func checkCallsAnswered(t *testing.T, transcript []message) {
	t.Helper()
	var waiting []string
	for _, m := range transcript {
		if m.Role == "toolResult" {
			if len(waiting) == 0 || waiting[0] != m.Call {
				t.Errorf("result %s is not the next one, waiting: %v", m.ID, waiting)
				return
			}
			waiting = waiting[1:]
			continue
		}
		if len(waiting) > 0 {
			t.Errorf("message %s comes before the results of %v", m.ID, waiting)
			return
		}
		waiting = callsOf(m)
	}
	if len(waiting) > 0 {
		t.Errorf("the calls %v have no result", waiting)
	}
}

func callsOf(m message) []string {
	var calls []string
	for _, block := range m.Blocks {
		if block.T == "tool_call" {
			calls = append(calls, block.ID)
		}
	}
	return calls
}

func checkFields(event object) error {
	kind, _ := event["type"].(string)
	fields, known := eventFields[kind]
	if !known {
		return errors.New("unknown type")
	}
	for _, field := range fields[0] {
		if event[field] == nil {
			return fmt.Errorf("%s is missing", field)
		}
	}
	for field, value := range event {
		if field != "type" && !slices.Contains(fields[0], field) && !slices.Contains(fields[1], field) {
			return fmt.Errorf("%s is unknown", field)
		}
		// The types that the checks after this one rely on.
		var ok bool
		switch field {
		case "type", "message", "call", "tool", "text", "kind", "at", "on":
			_, ok = value.(string)
		case "turn", "block", "run":
			_, ok = value.(float64)
		case "isError", "terminate":
			_, ok = value.(bool)
		case "messages", "toolResults":
			var list []any
			list, ok = value.([]any)
			ok = ok && !slices.ContainsFunc(list, func(item any) bool { _, text := item.(string); return !text })
		default:
			ok = true
		}
		if !ok {
			return fmt.Errorf("%s has the wrong type", field)
		}
	}
	return nil
}

func checkMessage(t *testing.T, m message) {
	t.Helper()
	switch m.Role {
	case "":
		t.Errorf("message %s has no role", m.ID)
	case "assistant":
		checkStop(t, m.Stop, m.Error)
		for _, block := range m.Blocks {
			checkBlock(t, block)
		}
	case "toolResult":
		if m.ID != "r:"+m.Call || m.Tool == "" {
			t.Errorf("result %s does not name its call and its tool", m.ID)
		}
	default:
		if m.Blocks != nil || m.Stop != "" || m.Call != "" {
			t.Errorf("message %s has fields of another role", m.ID)
		}
	}
}

func checkBlock(t *testing.T, block modelEvent) {
	t.Helper()
	switch block.T {
	case "text", "thinking":
		if _, ok := block.V.(string); !ok {
			t.Errorf("a %s block has no text", block.T)
		}
	case "tool_call":
		if block.ID == "" || block.Name == "" || block.Args == nil {
			t.Errorf("call %q needs id, name and args", block.ID)
		}
	default:
		t.Errorf("unknown block %q", block.T)
	}
}

func checkStop(t *testing.T, reason, text string) {
	t.Helper()
	oneOf(t, "a stop reason", reason, "end", "tool_use", "length", "error", "aborted")
	if failed := reason == "error" || reason == "aborted"; failed != (text != "") {
		t.Errorf("stop %s with the error text %q", reason, text)
	}
}

func oneOf(t *testing.T, what, value string, allowed ...string) {
	t.Helper()
	if !slices.Contains(allowed, value) {
		t.Errorf("%s is %q, not one of %q", what, value, allowed)
	}
}

// TestEveryLegacyLoopCaseHasAScenario counts the sources, because two scenarios of one case would hide a missing one.
func TestEveryLegacyLoopCaseHasAScenario(t *testing.T) {
	cases := map[string]string{}
	for _, s := range readScenarios(t) {
		// A case that PI does not have names its own scenario; a fault names a file under src/.
		if !strings.Contains(s.Source, "/test/") && !strings.HasPrefix(s.Source, "scenario ") {
			continue
		}
		if other, taken := cases[s.Source]; taken {
			t.Errorf("%s and %s have the same source", other, s.ID)
		}
		cases[s.Source] = s.ID
	}
	if len(cases) != legacyLoopCases {
		t.Errorf("%d legacy cases have a scenario, want %d", len(cases), legacyLoopCases)
	}
}

func TestEveryLegacyFaultHasAScenario(t *testing.T) {
	var faults []string
	for _, s := range readScenarios(t) {
		if strings.HasPrefix(s.Source, "PI v1.6.0: packages/agent/src/") {
			faults = append(faults, s.ID)
		}
	}
	if len(faults) < legacyFaultScenarios {
		slices.Sort(faults)
		t.Errorf("%d scenarios are for a fault of the old code, want at least %d: %q", len(faults), legacyFaultScenarios, faults)
	}
}

func TestDeviationsAreListed(t *testing.T) {
	list, err := os.ReadFile("DEVIATIONS.md")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("conformance/DEVIATIONS.md does not exist yet")
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range readScenarios(t) {
		if s.Deviation != nil && !regexp.MustCompile(`(?m)^## `+regexp.QuoteMeta(*s.Deviation)+`$`).Match(list) {
			t.Errorf("%s names %s, which conformance/DEVIATIONS.md does not have", s.ID, *s.Deviation)
		}
	}
}

// The names that the copies in rpc/ do not hold, because they do not belong in this folder (rpc/README.md). The right side is
// written in pieces, so that this file does not hold those names either. No original holds a name of the left side, so
// turning the replacement round gives the original.
var originalHosts = strings.NewReplacer(
	"model-proxy.example.com", "hands-proxy.hands.svc."+"cluster.local",
	"mcp.example.com", "mcp."+"veyra.so",
)

// The SHA-256 of each transcript as it was in the old code. The originals themselves left with the old tree.
var legacyTranscripts = map[string]string{
	"approval-rules.jsonl":         "5f659ffa6d5461802564decacd07842a3d356dcd76d837c0e866404cd2175bbd",
	"approval.jsonl":               "47a0d906fc51acc036cb7ca54a842f08e39c281e88ddfd0216c171582ea4eef2",
	"checkpoint-fork.jsonl":        "9f5c4bcce4079e198d9ce6a0b61a99aff1b1486048efee53fdc994d1f78bb1cf",
	"limit-max-cost.jsonl":         "1be7174dd18168575a01ce925afc159a870ad3469ab4ff9fb86e3c2255d5afd1",
	"managed-run.jsonl":            "943375ead41ae2628b04a95e9e2a2819829c42102d57a80f83ad38f9b9c142c8",
	"memory-telemetry-relay.jsonl": "287646f45d0fe43c36960e841a346ac6be8609c425b5d4d517e3253085e82d1b",
	"model-error.jsonl":            "c58cd993e69ba365300f55aff2937acc24f869c9b02bfc92860e760d3c00fcd1",
	"subagents.jsonl":              "e6fe278d3244f8c365515483c98f34268479f4b0ab57cc989a98a1040e30fb9a",
}

func TestTranscriptsFollowTheFormat(t *testing.T) {
	paths, err := filepath.Glob("rpc/*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("there are no transcripts")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var asked, answered []string
			seq := 0.0
			for i, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
				var entry struct {
					Dir    string `json:"dir"`
					Record object `json:"record"`
				}
				if err := decode([]byte(line), &entry); err != nil {
					t.Fatalf("line %d: %v", i+1, err)
				}
				oneOf(t, "dir of line "+strconv.Itoa(i+1), entry.Dir, "in", "out")
				kind, _ := entry.Record["type"].(string)
				id, _ := entry.Record["id"].(string)
				switch {
				case kind == "":
					t.Errorf("line %d has no type", i+1)
				case entry.Dir == "in":
					// These two are answers of the host and get no response.
					if kind != "approval_response" && kind != "memory_response" {
						asked = append(asked, id)
					}
				case kind == "response":
					answered = append(answered, id)
				default:
					seq++
					if entry.Record["seq"] != seq {
						t.Errorf("line %d has seq %v, want %v", i+1, entry.Record["seq"], seq)
					}
				}
			}
			slices.Sort(asked)
			slices.Sort(answered)
			if !slices.Equal(asked, answered) {
				t.Errorf("commands %v, responses %v", asked, answered)
			}
		})
	}
}

// ownTranscripts were written for this program and have no original.
var ownTranscripts = map[string]bool{"compaction.jsonl": true, "limit-picture.jsonl": true}

// TestTranscriptsAreTheLegacyOnes proves that the copies differ from the originals only where rpc/README.md says so.
func TestTranscriptsAreTheLegacyOnes(t *testing.T) {
	copies, err := filepath.Glob("rpc/*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	own := 0
	for _, path := range copies {
		if ownTranscripts[filepath.Base(path)] {
			own++
		}
	}
	if len(copies)-own != len(legacyTranscripts) || own != len(ownTranscripts) {
		t.Errorf("%d originals and %d copies, %d of %d own transcripts", len(legacyTranscripts), len(copies)-own, own, len(ownTranscripts))
	}
	for name, want := range legacyTranscripts {
		got, err := os.ReadFile(filepath.Join("rpc", name))
		if err != nil {
			t.Error(err)
			continue
		}
		if sum := sha256.Sum256([]byte(originalHosts.Replace(string(got)))); hex.EncodeToString(sum[:]) != want {
			t.Errorf("%s differs from the original", name)
		}
	}
}

// TestNoCorpusFileIsLost holds every folder of the corpus to its number in counts.json. A vector that disappears makes
// no other test fail, because the tests walk the files they find. More files than the number are fine: the number is
// raised after the jobs that add files are merged (GR630).
func TestNoCorpusFileIsLost(t *testing.T) {
	data, err := os.ReadFile("counts.json")
	if err != nil {
		t.Fatal(err)
	}
	var counts map[string]int
	if err := decode(data, &counts); err != nil {
		t.Fatal(err)
	}
	if len(counts) == 0 {
		t.Fatal("counts.json holds no folder")
	}
	// One folder per line, sorted, so that two changes of different folders do not touch the same line.
	form, err := json.MarshalIndent(counts, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(form)+"\n" {
		t.Errorf("counts.json is not in its form, one folder per line and sorted:\n%s", form)
	}
	problems, err := lostFiles(os.DirFS("."), counts)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func TestLostFilesAreNoticed(t *testing.T) {
	corpus := fstest.MapFS{"loop/a.json": {}, "loop/deep/b.json": {}, "loop/.hidden": {}, "json/a.json": {}}
	cases := []struct {
		folder   string
		count    int
		problems int
	}{
		{"loop", 1, 0},
		{"loop", 2, 0},
		{"loop", 3, 1},
		{"json", 1, 0},
		{"gone", 1, 1},
		{"json", 0, 1}, // a number that guards nothing
	}
	for _, c := range cases {
		problems, err := lostFiles(corpus, map[string]int{c.folder: c.count})
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) != c.problems {
			t.Errorf("%s with %d files: got %q, want %d problems", c.folder, c.count, problems, c.problems)
		}
	}
}

// lostFiles names every folder that holds fewer files, at any depth, than its count. Hidden files are not counted.
func lostFiles(corpus fs.FS, counts map[string]int) ([]string, error) {
	var problems []string
	for folder, count := range counts {
		if count < 1 {
			problems = append(problems, fmt.Sprintf("%s: the count %d guards nothing", folder, count))
			continue
		}
		files := 0
		err := fs.WalkDir(corpus, folder, func(_ string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
				files++
			}
			return err
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if files < count {
			problems = append(problems, fmt.Sprintf("%s holds %d files, counts.json says %d: a recorded file is gone", folder, files, count))
		}
	}
	return problems, nil
}
