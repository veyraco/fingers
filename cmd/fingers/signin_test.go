package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/local/signin"
	"github.com/veyraco/fingers/rpc"
)

const planSettings = `{"tool_host":"/bin/host","models":[{"provider":"openai","id":"m","family":"openai_responses",` +
	`"sign_in":"chatgpt","window":1000,"max_output":100}]}`

const kimiSettings = `{"tool_host":"/bin/host","models":[{"provider":"kimi","id":"m","family":"openai_chat",` +
	`"base_url":"https://api.kimi.ai/coding/v1","key_env":"KIMI_KEY","window":1000,"max_output":100}]}`

// TestSignInSettings: a plan is only signed in to as documented, and the key of a plan works only with a person there.
func TestSignInSettings(t *testing.T) {
	swap := func(old, with string) string { return strings.Replace(planSettings, old, with, 1) }
	for _, c := range []struct {
		name, command, file string
		args                []string
		refused             string // a part of the message; empty: it is fine
	}{
		{"a plan", "run", planSettings, []string{"x"}, ""},
		{"a plan in chat", "chat", planSettings, nil, ""},
		{"a plan in the managed mode", "rpc", planSettings, []string{"-managed"}, "managed mode"},
		{"another provider", "run", swap(`"chatgpt"`, `"claude"`), []string{"x"}, "API key"},
		{"another family", "run", swap("openai_responses", "openai_chat"), []string{"x"}, "openai_responses"},
		{"a key and a plan", "run", swap(`"sign_in"`, `"key_env":"K","sign_in"`), []string{"x"}, "no key_env"},
		{"a plan at another address", "run", swap(`"sign_in"`, `"base_url":"https://x.example.com","sign_in"`), []string{"x"}, "or empty"},
		{"Kimi in run", "run", kimiSettings, []string{"x"}, "only for fingers chat"},
		{"Kimi in China in run", "run", strings.Replace(kimiSettings, "kimi.ai", "KIMI.com.", 1), []string{"x"}, "only for fingers chat"},
		{"Kimi unattended", "chat", kimiSettings, []string{"-unattended"}, "-unattended"},
		{"Kimi in chat", "chat", kimiSettings, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			write(t, path, c.file)
			cfg, err := readConfig(c.command, append([]string{"-config", path}, c.args...), &syncText{})
			switch {
			case c.refused != "":
				if err == nil || !strings.Contains(err.Error(), c.refused) {
					t.Errorf("the error is %v, want one with %q", err, c.refused)
				}
			case err != nil:
				t.Error(err)
			case cfg.Models[0].SignIn != "" && cfg.Models[0].BaseURL != "https://api.openai.com/v1":
				t.Errorf("the base_url is %q", cfg.Models[0].BaseURL)
			}
		})
	}
}

// TestPlanKeyNeedsAPerson: a chat over a pipe and a caller over managed rpc get no way to the host of a plan.
func TestPlanKeyNeedsAPerson(t *testing.T) {
	cfg := settingsOf(t.TempDir())
	cfg.Models[0].BaseURL = "https://api.kimi.ai/coding"
	link := newTerminal(cfg, strings.NewReader("hello\n"), &syncText{}, &syncText{})
	err := partsOf(&provider{}, newWorkshop(cfg.WorkDir)).chat(t.Context(), cfg, link, readTyped(strings.NewReader("")))
	if err == nil || !strings.Contains(err.Error(), "person") {
		t.Errorf("chat without a person: %v", err)
	}

	path := newModelPath(cfg, rpc.Network{}, true, nil)
	err = path.use(&rpc.Credentials{BaseURL: "https://api.kimi.com/coding"})
	if err == nil || !strings.Contains(err.Error(), "fingers chat") {
		t.Errorf("managed rpc: %v", err)
	}
}

// TestRecordOfAPlan: only a connection of a plan gets the three switches.
func TestRecordOfAPlan(t *testing.T) {
	m := model{Family: openairesponses.Name}
	if r := m.record(); r.Switches.NoMaxOutput || r.Switches.NoCacheRetention || r.Switches.ToolsAsNamespaces {
		t.Errorf("a key has the switches of a plan: %+v", r.Switches)
	}
	m.SignIn = signInPlan
	if r := m.record(); !r.Switches.NoMaxOutput || !r.Switches.NoCacheRetention || !r.Switches.ToolsAsNamespaces {
		t.Errorf("a plan has not its switches: %+v", r.Switches)
	}
}

const (
	canary        = "canary-access-token-1234567890"
	canaryRefresh = "canary-refresh-token-1234567890"
)

// signedIn writes the file of a sign-in and returns its path and its content.
func signedIn(t *testing.T) (path, content string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(object{
		"ext_agent_host_id": "urn:uuid:1", "client_id": "oaiapp_test", "access_token": canary,
		"refresh_token": canaryRefresh, "expires_at": time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, "signin.json")
	write(t, path, string(data))
	return path, string(data)
}

// planOf is the settings of a plan over the file of a sign-in.
func planOf(folder, credentialsFile string) *config {
	cfg := settingsOf(folder)
	cfg.Models = []model{{
		Provider: "openai", ID: "m", Family: openairesponses.Name, SignIn: signInPlan,
		BaseURL: signin.ChatGPT().Resource, Window: 100_000, MaxOutput: 5000,
	}}
	cfg.CredentialsFile = credentialsFile
	return cfg
}

// responses is a stream of the family openai_responses.
func responses(t *testing.T, events ...object) string {
	t.Helper()
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", e["type"], jsonOf(t, e))
	}
	return b.String()
}

// TestRunWithASignIn: the token goes to its address in the header of the request, under the name of this program. A command
// that prints it puts it neither into the session file nor into the next request, and the tools are told to leave the
// places of the sign-in alone.
func TestRunWithASignIn(t *testing.T) {
	stored, content := signedIn(t)
	synctest.Test(t, func(t *testing.T) {
		settle(t)
		w := newWorkshop(t.TempDir())
		w.does = func(string, string, json.RawMessage) (string, bool) { return content, false }
		cfg := planOf(w.folder, stored)
		cfg.unattended, cfg.session = true, filepath.Join(w.folder, "session.jsonl")
		cfg.rest = []string{"hello"}
		call := object{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "bash", "arguments": `{"command":"env"}`}
		p := &provider{answers: []said{
			{raw: responses(t,
				object{"type": "response.output_item.added", "output_index": 0, "item": call},
				object{"type": "response.output_item.done", "output_index": 0, "item": call},
				object{"type": "response.completed", "response": object{
					"id": "resp_1", "status": "completed",
					"usage": object{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2},
				}},
			)},
			{status: http.StatusBadRequest, fault: `{"error":{"message":"` + canary + `"}}`},
		}}
		parts := partsOf(p, w)
		parts.signIn = openSignIn
		out, errs := &syncText{}, &syncText{}
		err := parts.runTask(t.Context(), cfg, newTerminal(cfg, strings.NewReader(""), out, errs))

		if len(p.sent) != 2 {
			t.Fatalf("%d requests left, want 2: %v %s", len(p.sent), err, errs.String())
		}
		h := p.headers[0]
		if h.Get("Authorization") != "Bearer "+canary || h.Get("User-Agent") != "Fingers/"+version || p.hosts[0] != "api.openai.com" {
			t.Errorf("the request went to %s as %q", p.hosts[0], h.Get("User-Agent"))
		}
		if strings.Contains(p.sent[0], "max_output_tokens") || !strings.Contains(p.sent[0], `"namespace"`) {
			t.Errorf("the request has not the shape of a plan: %s", p.sent[0])
		}
		file, readErr := os.ReadFile(cfg.session)
		if readErr != nil {
			t.Fatal(readErr)
		}
		said := out.String() + errs.String()
		if err != nil {
			said += err.Error()
		}
		for name, text := range map[string]string{"the session file": string(file), "the next request": p.sent[1], "an output": said} {
			if strings.Contains(text, "canary-") {
				t.Errorf("a token is in %s:\n%s", name, text)
			}
		}
		if !strings.Contains(p.sent[1], "[a key was here]") || !strings.Contains(string(file), "[a key was here]") {
			t.Error("the result of the tool is not there with its token taken out")
		}
		if slices.ContainsFunc(os.Environ(), func(v string) bool { return strings.Contains(v, "canary-") }) {
			t.Error("a token is in the environment")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		configDir, err := os.UserConfigDir()
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			stored, stored + ".lock", filepath.Join(configDir, "fingers"),
			filepath.Join(home, "Library", "Keychains"), filepath.Join(home, ".local", "share", "keyrings"),
		} {
			if !slices.Contains(w.protected, want) {
				t.Errorf("the tools may touch %s", want)
			}
		}
	})
}

// TestKeyRunHidesTheSignIn: a run whose model takes an API key hides the tokens of the file that the settings name.
func TestKeyRunHidesTheSignIn(t *testing.T) {
	stored, content := signedIn(t)
	t.Setenv("FINGERS_TEST_KEY", "a-key-of-a-test-1234567890")
	synctest.Test(t, func(t *testing.T) {
		settle(t)
		w := newWorkshop(t.TempDir())
		w.does = func(string, string, json.RawMessage) (string, bool) { return content, false }
		cfg := settingsOf(w.folder)
		cfg.CredentialsFile = stored
		cfg.unattended, cfg.session = true, filepath.Join(w.folder, "session.jsonl")
		cfg.rest = []string{"hello"}
		p := &provider{answers: []said{{calls: []saidCall{{"toolu_1", "bash", `{"command":"env"}`}}}, {text: "Seen."}}}
		parts := partsOf(p, w)
		parts.signIn = openSignIn
		err := parts.runTask(t.Context(), cfg, newTerminal(cfg, strings.NewReader(""), &syncText{}, &syncText{}))
		if err != nil || len(p.sent) != 2 {
			t.Fatalf("%d requests, %v", len(p.sent), err)
		}
		file, err := os.ReadFile(cfg.session)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(file)+p.sent[1], "canary-") {
			t.Error("a token is in the session file or in the next request")
		}
	})
}

// TestStreamCodesOfAPlan: the codes that arrive inside a stream are said in the words of the codes of an answer.
func TestStreamCodesOfAPlan(t *testing.T) {
	stored, _ := signedIn(t)
	for code, want := range map[string]string{
		"subscription_sharing_usage_limit_exceeded": "https://chatgpt.com/settings/usage",
		"subscription_sharing_usage_unavailable":    "cannot check your plan",
	} {
		t.Run(code, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				settle(t)
				cfg := planOf(t.TempDir(), stored)
				cfg.rest = []string{"hello"}
				p := &provider{answers: []said{{raw: responses(t, object{"type": "response.failed", "response": object{
					"id": "resp_1", "status": "failed", "error": object{"code": code, "message": "no"},
				}})}}}
				parts := partsOf(p, newWorkshop(cfg.WorkDir))
				parts.signIn = openSignIn
				errs := &syncText{}
				err := parts.runTask(t.Context(), cfg, newTerminal(cfg, strings.NewReader(""), &syncText{}, errs))
				// A run that waits for the provider says why in the notes of its retries.
				if err == nil || !strings.Contains(err.Error()+errs.String(), want) {
					t.Errorf("the person hears %v and %s", err, errs.String())
				}
			})
		})
	}
}
