package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/port"
)

// levelled writes the settings of one model. more is what the model has beside its name and its address.
func levelled(t *testing.T, family, id, more string) (path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "settings.json")
	write(t, path, `{"tool_host":"unused","env":"test","models":[{"provider":"p","id":"`+id+`","family":"`+family+
		`","base_url":"https://models.example.com","key_env":"FINGERS_TEST_KEY","window":200000,"max_output":32000`+
		more+`}]}`)
	return path
}

// levelRun runs one task with these flags and returns what the provider was sent.
func levelRun(t *testing.T, settings, folder string, answers []said, flags ...string) ([]string, told) {
	t.Helper()
	args := append([]string{"-config", settings, "-work-dir", folder}, flags...)
	cfg, err := readConfig("run", append(args, "do it"), &syncText{})
	if err != nil {
		t.Fatal(err)
	}
	p := &provider{answers: answers}
	got := task(t, &cfg, p, newWorkshop(folder), "do it")
	return p.requests(), got
}

// refusal is an answer that ends a run after its first request.
var refusal = []said{{status: 400, fault: `{"error":{"type":"invalid_request_error","message":"no"}}`}}

// effortMembers are the members of a request that a level of effort can bring into it.
var effortMembers = []string{`"reasoning_effort"`, `"reasoning":`, `"output_config"`, `"thinking":`}

// TestEffortFlag: the level of -effort reaches the request of every family that the command line speaks, in the form of
// the family, and without the flag the request says nothing about it.
func TestEffortFlag(t *testing.T) {
	adaptive := func(level string) string {
		switch level {
		case "none":
			return `"thinking":{"type":"disabled"}`
		case "minimal":
			return `"output_config":{"effort":"low"}`
		}
		return `"output_config":{"effort":"` + level + `"}`
	}
	for _, c := range []struct {
		family, more string
		want         func(level string) string
	}{
		{dialect.OpenAIChat, "", func(l string) string { return `"reasoning_effort":"` + l + `"` }},
		{openairesponses.Name, "", func(l string) string { return `"reasoning":{"effort":"` + l + `"}` }},
		{dialect.AnthropicMessages, `,"adaptive_thinking":true`, adaptive},
	} {
		for _, level := range append([]string{""}, port.Efforts...) {
			bubble(t, c.family+" "+level, func(t *testing.T) {
				var flags []string
				if level != "" {
					flags = []string{"--effort", level}
				}
				sent, got := levelRun(t, levelled(t, c.family, "m", c.more), t.TempDir(), refusal, flags...)
				if len(sent) == 0 {
					t.Fatalf("no request: %v", got.err)
				}
				if level == "" {
					for _, member := range effortMembers {
						if strings.Contains(sent[0], member) {
							t.Errorf("without a level the request holds %s", member)
						}
					}
				} else if want := c.want(level); !strings.Contains(sent[0], want) {
					t.Errorf("the request lacks %s: %s", want, sent[0])
				}
			})
		}
	}
}

// TestEffortFlagWins: the flag takes the place of the level of the settings, which knows the same levels.
func TestEffortFlagWins(t *testing.T) {
	bubble(t, "a run", func(t *testing.T) {
		settings, folder := levelled(t, dialect.OpenAIChat, "m", `,"effort":"minimal"`), t.TempDir()
		sent, _ := levelRun(t, settings, folder, refusal)
		if len(sent) == 0 || !strings.Contains(sent[0], `"reasoning_effort":"minimal"`) {
			t.Errorf("the level of the settings: %s", sent)
		}
		sent, _ = levelRun(t, settings, folder, refusal, "-effort", "none")
		if len(sent) == 0 || !strings.Contains(sent[0], `"reasoning_effort":"none"`) {
			t.Errorf("the level of the flag: %s", sent)
		}
	})
}

// TestWrongEffort: a level that is none of the engine's is refused before anything starts, with the levels that are.
func TestWrongEffort(t *testing.T) {
	settings := levelled(t, dialect.OpenAIChat, "m", "")
	for _, command := range []string{"run", "chat"} {
		for _, level := range []string{"hihg", "off", "High"} {
			args := []string{command, "-config", settings, "--effort", level}
			if command == "run" {
				args = append(args, "do it")
			}
			out, errs := &syncText{}, &syncText{}
			code := run(t.Context(), args, strings.NewReader(""), out, errs)
			if code != exitUsage || !strings.Contains(errs.String(), "none, minimal, low, medium, high, xhigh or max") {
				t.Errorf("%s -effort %s: %d, %q", command, level, code, errs.String())
			}
		}
	}
}

// TestModelWithoutEffort: a model that takes no effort runs without it, with the request of a run that names none. The
// person reads one line about it, also for a run of several steps, and the JSON output holds a record of it.
func TestModelWithoutEffort(t *testing.T) {
	answer := []said{{raw: "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"," +
		"\"content\":\"done\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{}," +
		"\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"}}
	const line = "takes no effort: the level high was left out"
	bubble(t, "a run", func(t *testing.T) {
		settings, folder := levelled(t, dialect.OpenAIChat, "gpt-4o", ""), t.TempDir()
		plain, got := levelRun(t, settings, folder, answer, "-check")
		if got.err != nil || len(plain) != 2 || strings.Contains(got.errs, "effort") {
			t.Fatalf("without the flag: %v, %d requests, %q", got.err, len(plain), got.errs)
		}
		sent, got := levelRun(t, settings, folder, answer, "-check", "-effort", "high")
		if got.err != nil || len(sent) != 2 {
			t.Fatalf("with the flag: %v, %d requests", got.err, len(sent))
		}
		for i := range sent {
			if sent[i] != plain[i] {
				t.Errorf("request %d is not that of a run without a level:\n%s\n%s", i, sent[i], plain[i])
			}
		}
		if n := strings.Count(got.errs, line); n != 1 {
			t.Errorf("%d lines say that the level was left out: %q", n, got.errs)
		}

		_, got = levelRun(t, settings, folder, answer, "-json", "-effort", "high")
		var records int
		for _, r := range linesOf(t, got.out) {
			if r["type"] == "notice" && r["code"] == "effort_left_out" && strings.Contains(r["message"].(string), line) {
				records++
			}
			if message, ok := r["message"].(map[string]any); ok && message["thinkingLevel"] != nil {
				t.Errorf("an answer names a level that was not sent: %v", message)
			}
		}
		if records != 1 {
			t.Errorf("%d records say that the level was left out: %s", records, got.out)
		}
	})
}

// TestManagedModelWithoutEffort: in the managed mode too a model that takes no effort runs without the level that
// configure names: the request has no member about it and no answer records it. The caller reads one record about that,
// also for a second message, and none when the level is "off".
func TestManagedModelWithoutEffort(t *testing.T) {
	answer := said{raw: "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"," +
		"\"content\":\"done\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{}," +
		"\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"}
	for level, want := range map[string]int{"high": 1, "off": 0} {
		bubble(t, level, func(t *testing.T) {
			p := &provider{answers: []said{answer}}
			led := lead(t, func(led *caller) *host {
				set := settingsOf(led.workspace())
				set.Models[0] = model{
					Provider: "p", ID: "gpt-4o", Family: dialect.OpenAIChat, BaseURL: "https://models.example.com",
					KeyEnv: "FINGERS_TEST_KEY", Window: 200_000, MaxOutput: 8192,
				}
				return &host{set: set, parts: partsOf(p, newWorkshop(led.workspace()))}
			})
			led.until("hello", 1)
			ask := func(record object) {
				t.Helper()
				led.send(record)
				if r := led.until("response "+record["id"].(string), 1); r["success"] != true {
					t.Fatalf("%v was refused: %v", record["id"], r)
				}
			}
			ask(object{
				"id": "conf", "type": "configure", "run_id": "run_1", "workspace": object{"root": led.workspace()},
				"model": object{"provider": "p", "model_id": "gpt-4o", "thinking_level": level},
				"tools": object{"approval": "never"}, "memory": object{"mode": "off"}, "telemetry": object{"mode": "off"},
				"checkpoints": object{"dir": led.checkpoints()},
			})
			ask(object{
				"id": "key", "type": "credentials", "provider": "p", "base_url": "https://models.example.com",
				"credential_kind": "api_key", "credential": "test-credential-1",
			})
			ask(object{"id": "one", "type": "prompt", "message": "do it"})
			led.until("result", 1)
			ask(object{"id": "two", "type": "prompt", "message": "do it again"})
			led.until("result", 2)

			sent := p.requests()
			if len(sent) != 2 {
				t.Fatalf("%d requests", len(sent))
			}
			for _, request := range sent {
				for _, member := range effortMembers {
					if strings.Contains(request, member) {
						t.Errorf("the request holds %s: %s", member, request)
					}
				}
			}
			answers := 0
			for _, r := range led.records("message_end") {
				message, ok := r["message"].(map[string]any)
				if !ok || message["role"] != "assistant" {
					continue
				}
				answers++
				if message["thinkingLevel"] != nil {
					t.Errorf("an answer names a level that was not sent: %v", message)
				}
			}
			if answers != 2 {
				t.Errorf("%d answers", answers)
			}
			told := 0
			for _, r := range led.records("notice") {
				if r["code"] == "effort_left_out" && r["level"] == "warn" &&
					strings.Contains(r["message"].(string), "p/gpt-4o takes no effort: the level high was left out") {
					told++
				}
			}
			if told != want {
				t.Errorf("%d notices effort_left_out, want %d: %s", told, want, jsonOf(t, led.records("notice")))
			}
			led.end()
		})
	}
}

// TestModelsWithoutEffort: the switch is on for the models of which the provider says that they do not reason, and for no
// other one.
func TestModelsWithoutEffort(t *testing.T) {
	for id, off := range map[string]bool{
		"gpt-4o": true, "gpt-4o-mini": true, "gpt-4o-2024-08-06": true, "gpt-4.1": true, "gpt-4.1-mini": true,
		"gpt-4.1-nano": true, "gpt-4.1-2025-04-14": true,
		"gpt-5": false, "o3-mini": false, "gpt-4o-audio-preview": false, "gpt-4.10": false, "openai/gpt-4o": false,
		"claude-haiku-4-5": false,
	} {
		for _, family := range []string{dialect.OpenAIChat, openairesponses.Name, dialect.AnthropicMessages} {
			want := off && family != dialect.AnthropicMessages
			if got := (model{ID: id, Family: family}).record().Switches.NoEffort; got != want {
				t.Errorf("%s of %s: %v, want %v", id, family, got, want)
			}
		}
	}
}

// TestResumedSessionKeepsEffort: a session is carried on with the level that it was started with, whatever the settings say
// by then, until the flag is given again.
func TestResumedSessionKeepsEffort(t *testing.T) {
	bubble(t, "a session", func(t *testing.T) {
		folder := t.TempDir()
		file := filepath.Join(folder, "session.jsonl")
		plain := levelled(t, dialect.AnthropicMessages, "m", `,"adaptive_thinking":true`)
		medium := levelled(t, dialect.AnthropicMessages, "m", `,"adaptive_thinking":true,"effort":"medium"`)
		answer := []said{{text: "done"}}
		for i, step := range []struct {
			settings, flag, want string
		}{
			{plain, "high", "high"},
			{medium, "", "high"},
			{medium, "low", "low"},
			{plain, "", "low"},
		} {
			flags := []string{"-session", file}
			if step.flag != "" {
				flags = append(flags, "-effort", step.flag)
			}
			sent, got := levelRun(t, step.settings, folder, answer, flags...)
			want := `"output_config":{"effort":"` + step.want + `"}`
			if got.err != nil || len(sent) == 0 || !strings.Contains(sent[0], want) {
				t.Fatalf("run %d: %v, want %s in %s", i+1, got.err, want, sent)
			}
		}
		written, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var levels []string
		for line := range bytes.Lines(written) {
			var e struct{ Type, ThinkingLevel string }
			if json.Unmarshal(line, &e) == nil && e.Type == "thinking_level_change" {
				levels = append(levels, e.ThinkingLevel)
			}
		}
		if strings.Join(levels, " ") != "high low" {
			t.Errorf("the session records the levels %q", levels)
		}
	})
}
