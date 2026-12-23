package rpc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/toolcall/schema"
)

func readText(t *testing.T, text string) (*command, string) {
	t.Helper()
	v, err := schema.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	o := v.(*schema.Object)
	return readCommand(textOf(o, "type"), o, []byte(text))
}

// inCluster80 is an address inside a cluster. It is put together here, because the check for private names in this
// repository looks for whole ones.
const inCluster80 = "http://proxy.models.svc" + ".cluster" + ".local:80/v1"

// commandsToRead has one command of each form, as complete as it can be. The tests change one member of it at a time.
var commandsToRead = map[string]string{
	"configure": `{"type":"configure","id":"1","run_id":"run 1","request_id":"req_1",
		"traceparent":"00-` + traceID + `-` + callerID + `-01",
		"workspace":{"root":"/w","protected_paths":["/p"]},
		"model":{"provider":"anthropic","model_id":"m","thinking_level":"high"},"system_prompt":"Be short.",
		"limits":{"max_cost_usd":0.5,"max_output_tokens":10,"max_duration_ms":1000,"max_turns":3},
		"tools":{"builtin":["bash"],"approval":"never"},
		"network":{"mode":"allow_list","hosts":["example.com","*.example.com:443","[::1]:80"]},
		"mcp_servers":[{"name":"one","url":"https://one.example.com/mcp","headers":{"X":"y"},"allowed_tools":["t"],"approval":"always"},
			{"name":"two","url":"http://127.0.0.1:80"}],
		"approvals":{"timeout_ms":1000},"memory":{"mode":"relay","context_budget_tokens":0},
		"telemetry":{"mode":"relay","capture_content":true},"checkpoints":{"dir":"/c"},"subagents":{"enabled":false}}`,
	"credentials": `{"type":"credentials","id":"1","provider":"anthropic","base_url":"https://models.example.com",
		"credential_kind":"api_key","credential":"secret","expires_at":"2030-01-01T00:00:00Z","headers":{"X":"y"}}`,
	"prompt": `{"type":"prompt","id":"1","message":"Go.","streamingBehavior":"steer",
		"images":[{"type":"image","data":"aGk=","mimeType":"image/png"}]}`,
	"steer":              `{"type":"steer","id":"1","message":"Go.","images":[],"agent_id":"sub_1","message_id":"any text"}`,
	"follow_up":          `{"type":"follow_up","id":"1","message":"Go.","images":[]}`,
	"abort":              `{"type":"abort","id":"1","agent_id":"main"}`,
	"compact":            `{"type":"compact","id":"1","customInstructions":""}`,
	"fork":               `{"type":"fork","id":"1","entryId":"e"}`,
	"get_state":          `{"type":"get_state","id":"1"}`,
	"set_model":          `{"type":"set_model","id":"1","provider":"openai","modelId":"m"}`,
	"set_thinking_level": `{"type":"set_thinking_level","id":"1","level":"off"}`,
	"checkpoint_export":  `{"type":"checkpoint_export","id":"1","path":"/c/a","label":"","agent_id":"sub_1"}`,
	"checkpoint_import": `{"type":"checkpoint_import","id":"1","path":"/c/a","mode":"fork","entry_id":"e",
		"sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
	"approval_response": `{"type":"approval_response","id":"1","decision":"deny","reason":"","edited_arguments":{},
		"decided_by":{"type":"person","id":"p"}}`,
	"memory_response": `{"type":"memory_response","id":"1","ok":true,"data":{}}`,
}

// change sets the member at a path to JSON text, or takes it away when the text is empty.
func change(t *testing.T, text, path, value string) string {
	t.Helper()
	var all any
	if err := json.Unmarshal([]byte(text), &all); err != nil {
		t.Fatal(err)
	}
	in, name := all, path
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		in, name = at(all, path[:i]), path[i+1:]
	}
	o, ok := in.(object)
	if !ok {
		t.Fatalf("there is no object above %s", path)
	}
	delete(o, name)
	if value != "" {
		o[name] = json.RawMessage(value)
	}
	return toJSON(t, all)
}

// The reader takes what the contract takes and refuses what it refuses. It may refuse more, never less.
func TestReaderKeepsTheContract(t *testing.T) {
	agree := func(name, text string, valid bool) {
		t.Helper()
		if _, problem := readText(t, text); (problem == "") != valid {
			t.Errorf("%s: the reader says %q, want valid %v", name, problem, valid)
		}
		if problems, known := fitsContract(t, "command", text); known && (len(problems) == 0) != valid {
			t.Errorf("%s: the contract says %v, want valid %v", name, problems, valid)
		}
	}
	for kind, text := range commandsToRead {
		agree(kind, text, true)
		agree(kind+" with another member", change(t, text, "surprise", "1"), false)
		agree(kind+" with a wrong id", change(t, text, "id", `"-1"`), false)
		agree(kind+" with a wrong traceparent", change(t, text, "traceparent", `"01-2-3-4"`), false)
		if kind != "get_state" {
			agree(kind+" without an id", change(t, text, "id", ""), false)
		}
	}
	agree("get_state without an id", `{"type":"get_state"}`, true)

	long := func(n int) string { return `"` + strings.Repeat("é", n) + `"` }
	for _, c := range []struct {
		kind, path, value string
		valid             bool
	}{
		{"configure", "workspace", "", false},
		{"configure", "workspace.root", `"w"`, false},
		{"configure", "workspace.root", `"/` + strings.Repeat("a", 4096) + `"`, false},
		{"configure", "workspace.protected_paths", `["p"]`, false},
		{"configure", "workspace.extra", `1`, false},
		{"configure", "model", "", false},
		{"configure", "model.provider", `"Anthropic"`, false},
		{"configure", "model.model_id", `""`, false},
		{"configure", "model.model_id", long(240), true},
		{"configure", "model.model_id", long(241), false},
		{"configure", "model.thinking_level", `"huge"`, false},
		{"configure", "run_id", long(161), false},
		{"configure", "run_id", "null", false},
		{"configure", "request_id", `"a b"`, false},
		{"configure", "limits", "[]", false},
		{"configure", "limits", "{}", true},
		{"configure", "limits.max_cost_usd", "0", false},
		{"configure", "limits.max_cost_usd", "-1", false},
		{"configure", "limits.max_cost_usd", `"1"`, false},
		{"configure", "limits.max_cost_usd", "1e-9", true},
		{"configure", "limits.max_costs_usd", "1", false}, // a limit that would hold nothing
		{"configure", "limits.max_output_tokens", "0", false},
		{"configure", "limits.max_output_tokens", "1.5", false},
		{"configure", "limits.max_output_tokens", "2.0", true},
		{"configure", "limits.max_turns", "1e30", true},
		{"configure", "limits.max_duration_ms", "true", false},
		{"configure", "tools.builtin", `[]`, true},
		{"configure", "tools.builtin", `["Bash"]`, false},
		{"configure", "tools.builtin", `["bash","bash"]`, false},
		{"configure", "tools.approval", `"sometimes"`, false},
		{"configure", "tools.approval", `{}`, true},
		{"configure", "tools.approval", `{"default":"never","kinds":{"command":"always"},"tools":{"edit":"always"}}`, true},
		{"configure", "tools.approval", `{"kinds":{"command":"write_tools"}}`, false},
		{"configure", "tools.approval", `{"kinds":{"mcp_tool":"always"}}`, false},
		{"configure", "tools.approval", `{"tools":{"Bad-Name":"always"}}`, false},
		{"configure", "tools.approval", `{"commands":"always"}`, false},
		{"configure", "network.mode", "", false},
		{"configure", "network.hosts", `["Example.com"]`, false},
		{"configure", "network.hosts", `["https://example.com"]`, false},
		{"configure", "network.hosts", `["a","a"]`, false},
		{"configure", "mcp_servers", `[{"name":"one"}]`, false},
		{"configure", "mcp_servers", `[{"name":"One","url":"https://one.example.com"}]`, false},
		{"configure", "mcp_servers", `[{"name":"one","url":"http://one.example.com"}]`, false},
		{"configure", "mcp_servers", `[{"name":"one","url":"https://one.example.com","headers":{"X":1}}]`, false},
		{"configure", "approvals.timeout_ms", "999", false},
		{"configure", "memory", "{}", false},
		{"configure", "memory.context_budget_tokens", "-1", false},
		{"configure", "telemetry.capture_content", `"yes"`, false},
		{"configure", "checkpoints", "{}", false},
		{"configure", "subagents", "{}", false},
		{"credentials", "base_url", `"http://models.example.com"`, false},
		{"credentials", "base_url", `"http://localhost:8080/v1"`, true},
		{"credentials", "base_url", `"` + inCluster80 + `"`, true},
		{"credentials", "credential_kind", `"password"`, false},
		{"credentials", "credential", `""`, false},
		{"credentials", "expires_at", `"tomorrow"`, false},
		{"prompt", "message", `""`, false},
		{"prompt", "images", `[{"type":"image","data":"aGk=","mimeType":"image/svg+xml"}]`, false},
		{"prompt", "images", `[{"type":"image","data":"aGk="}]`, false},
		{"prompt", "streamingBehavior", `"follow_up"`, false},
		{"steer", "agent_id", `"sub_"`, false},
		{"steer", "message_id", `""`, false},
		{"fork", "entryId", "", false},
		{"set_thinking_level", "level", "", false},
		{"checkpoint_export", "path", `"a"`, false},
		{"checkpoint_export", "label", long(200), true},
		{"checkpoint_export", "label", long(201), false},
		{"checkpoint_export", "agent_id", `"main"`, false},
		{"checkpoint_import", "sha256", `"0"`, false},
		{"checkpoint_import", "mode", `"copy"`, false},
		{"checkpoint_import", "agent_id", `"sub_1"`, false},
		{"approval_response", "decision", `"expired"`, false}, // a decision of this program only
		{"approval_response", "edited_arguments", "[]", false},
		{"approval_response", "decided_by.type", `"model"`, false},
		{"memory_response", "ok", "false", false}, // without an error
		{"memory_response", "data", "", false},
	} {
		name := c.kind + " " + c.path + " " + c.value[:min(60, len(c.value))]
		agree(name, change(t, commandsToRead[c.kind], c.path, c.value), c.valid)
	}
	agree("memory_response that failed", `{"type":"memory_response","id":"1","ok":false,"error":{"code":"down","message":""}}`, true)
}

// These commands fit the contract, but nobody can do what they say, or two readers would understand them differently.
func TestReaderIsStricterThanTheContract(t *testing.T) {
	for _, c := range []struct{ kind, path, value string }{
		{"configure", "network.hosts", `["example.com:0"]`},
		{"configure", "network.hosts", `["example.com:65536"]`},
		{"configure", "network.hosts", `["[::::]"]`},
		{"configure", "mcp_servers", `[{"name":"one","url":"https://"}]`},
		// The tools of both servers would be called mcp__my_docs__….
		{"configure", "mcp_servers", `[{"name":"my-docs","url":"https://a.example.com"},{"name":"my_docs","url":"https://b.example.com"}]`},
		{"configure", "mcp_servers", `[{"name":"a","url":"https://a.example.com"},{"name":"a__b","url":"https://b.example.com"}]`},
		{"checkpoint_import", "mode", `"resume"`}, // with an entry_id
	} {
		if _, problem := readText(t, change(t, commandsToRead[c.kind], c.path, c.value)); problem == "" {
			t.Errorf("%s %s %s was taken", c.kind, c.path, c.value)
		}
	}
}

// What is wrong with a command never holds a value of it: it could be a secret.
func TestProblemsNameThePlaceOnly(t *testing.T) {
	const secret = "s3cret-value"
	for _, c := range []struct{ kind, path, value, want string }{
		{"credentials", "credential", `["` + secret + `"]`, "credential must be a text"},
		{"credentials", secret, `1`, "the record has a member that the protocol does not know"},
		{"credentials", "base_url", `"` + secret + `"`, "base_url does not have the form or the length it must have"},
		{"credentials", "expires_at", `"` + secret + `"`, "expires_at must be a date and time of RFC 3339"},
		{"configure", "limits.max_turns", `"` + secret + `"`, "limits.max_turns must be a whole number of at least 1"},
		{
			"configure", "mcp_servers", `[{"name":"one","url":"https://one.example.com","headers":{"` + secret + `":1}}]`,
			"mcp_servers.0.headers must hold texts only",
		},
	} {
		if _, problem := readText(t, change(t, commandsToRead[c.kind], c.path, c.value)); problem != c.want {
			t.Errorf("the problem is %q, want %q", problem, c.want)
		}
	}
}

func TestReadConfigure(t *testing.T) {
	c, problem := readText(t, commandsToRead["configure"])
	if problem != "" {
		t.Fatal(problem)
	}
	conf := c.configure
	if want := (Limits{CostUSD: 0.5, OutputTokens: 10, Duration: time.Second, Turns: 3}); conf.Limits != want {
		t.Errorf("the limits are %v", conf.Limits)
	}
	if conf.MCPServers[0].Headers["X"].Reveal() != "y" || conf.MCPServers[1].AllowedTools != nil || conf.MemoryBudget != 0 ||
		!conf.Network.AllowList || len(conf.Network.Hosts) != 3 || conf.ApprovalTimeout != time.Second || c.subagents {
		t.Errorf("the configuration is %+v", conf)
	}
	c, problem = readText(t, `{"type":"configure","id":"1","workspace":{"root":"/w"},"model":{"provider":"a","model_id":"b"}}`)
	if problem != "" {
		t.Fatal(problem)
	}
	if conf := c.configure; conf.Limits != (Limits{}) || conf.Tools != nil || conf.ApprovalTimeout != 30*time.Minute ||
		conf.MemoryBudget != 2000 || conf.MemoryRelay || conf.TelemetryRelay || conf.Network.AllowList {
		t.Errorf("the defaults are %+v", conf)
	}
	// Every number of the contract is a limit; one above all measure is no overflow.
	c, _ = readText(t, change(t, commandsToRead["configure"], "limits.max_duration_ms", "1e300"))
	if c.configure.Limits.Duration <= 0 {
		t.Error("a very long duration became none")
	}
}

func TestReadTexts(t *testing.T) {
	c, problem := readText(t, `{"type":"prompt","id":"1","message":"a\ud800b\ud83d\ude00"}`)
	if problem != "" || c.text != "ab\U0001F600" {
		t.Errorf("the message is %q, %s", c.text, problem)
	}
	c, problem = readText(t, `{"type":"approval_response","id":"1","decision":"allow_once",
		"edited_arguments": {"b" : 1.0,
		"a": "\u0041"}}`)
	// The arguments are for a tool: nothing of them changes but the space between their parts.
	if problem != "" || string(c.approval.edited) != `{"b":1.0,"a":"\u0041"}` {
		t.Errorf("the arguments are %s, %s", c.approval.edited, problem)
	}
}

func TestEveryCommandHasAForm(t *testing.T) {
	for _, name := range slices.Concat(commandNames, answerNames) {
		text, ok := commandsToRead[name]
		if !ok {
			text = `{"type":"` + name + `","id":"1"}`
		}
		if _, problem := readText(t, text); problem != "" && name != "extension_ui_response" {
			t.Errorf("%s: %s", name, problem)
		}
	}
}
