package main

import (
	"encoding/json"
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

// TestRunWithASignIn: the token goes to its address in the header of the request, under the name of this program, and is
// hidden from what the session keeps and in no output and no environment.
func TestRunWithASignIn(t *testing.T) {
	const canary = "canary-access-token-1234567890"
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(dir, "signin.json")
	data, err := json.Marshal(object{
		"ext_agent_host_id": "urn:uuid:1", "client_id": "oaiapp_test", "access_token": canary,
		"refresh_token": "canary-refresh-token-1234567890", "expires_at": time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	write(t, stored, string(data))

	synctest.Test(t, func(t *testing.T) {
		settle(t)
		cfg := settingsOf(t.TempDir())
		cfg.Models = []model{{
			Provider: "openai", ID: "m", Family: openairesponses.Name, SignIn: signInPlan,
			BaseURL: signin.ChatGPT().Resource, Window: 100_000, MaxOutput: 5000,
		}}
		cfg.CredentialsFile = stored
		cfg.rest = []string{"hello"}
		p := &provider{answers: []said{{status: http.StatusBadRequest, fault: `{"error":{"message":"` + canary + `"}}`}}}
		parts := partsOf(p, newWorkshop(cfg.WorkDir))
		var client *signin.Client
		parts.signIn = func(file, workDir string) (*signin.Client, error) {
			c, err := openSignIn(file, workDir)
			client = c
			return c, err
		}
		out, errs := &syncText{}, &syncText{}
		link := newTerminal(cfg, strings.NewReader(""), out, errs)
		err := parts.runTask(t.Context(), cfg, link)

		if len(p.headers) == 0 {
			t.Fatalf("no request left: %v", err)
		}
		h := p.headers[0]
		if h.Get("Authorization") != "Bearer "+canary || h.Get("User-Agent") != "Fingers/"+version || p.hosts[0] != "api.openai.com" {
			t.Errorf("the request went to %s as %q", p.hosts[0], h.Get("User-Agent"))
		}
		if strings.Contains(p.sent[0], "max_output_tokens") || !strings.Contains(p.sent[0], `"namespace"`) {
			t.Errorf("the request has not the shape of a plan: %s", p.sent[0])
		}
		if client == nil || strings.Contains(string(link.hide([]byte("a "+canary))), canary) {
			t.Error("the token is not hidden from what the session keeps")
		}
		said := out.String() + errs.String()
		if err != nil {
			said += err.Error()
		}
		if strings.Contains(said, "canary-") || slices.ContainsFunc(os.Environ(), func(v string) bool {
			return strings.Contains(v, "canary-")
		}) {
			t.Error("a token is in an output or in the environment")
		}
	})
}
