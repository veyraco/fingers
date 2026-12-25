package main

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/session"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

const goodSettings = `{"tool_host":"/bin/host","saver":false,"models":[{"provider":"a","id":"m/1","family":"openai_chat",` +
	`"base_url":"https://a.example.com","key_env":"A_KEY","window":1000,"max_output":100}]}`

// TestSettings: what cannot work is refused before anything starts, a flag wins over the file, and no message shows a key.
func TestSettings(t *testing.T) {
	const slip = "Test-Key-In-The-Wrong-Place"
	for _, c := range []struct {
		name, command, file string
		args                []string
		refused             string // a part of the message; empty: it is fine
	}{
		{"fine", "run", goodSettings, []string{"do", "it"}, ""},
		{"a model of the settings", "chat", goodSettings, []string{"-model", "a/m/1"}, ""},
		{"another model", "chat", goodSettings, []string{"-model", "a/m"}, "no model"},
		{"a setting nobody knows", "run", strings.Replace(goodSettings, "saver", "save", 1), []string{"x"}, "unknown field"},
		{"a key in the place of its name", "run", strings.Replace(goodSettings, "A_KEY", slip, 1), []string{"x"}, "never the key itself"},
		{"no task", "run", goodSettings, nil, "needs a task"},
		{"rpc without its flag", "rpc", goodSettings, nil, "-managed"},
		{"rpc", "rpc", goodSettings, []string{"-managed"}, ""},
		{"rpc has the folder of the caller", "rpc", goodSettings, []string{"-managed", "-work-dir", "/"}, "work-dir"},
		{"no model", "run", `{"tool_host":"x"}`, []string{"x"}, "no model"},
		{"no tool host", "run", strings.Replace(goodSettings, "/bin/host", "", 1), []string{"x"}, "tool_host"},
		{"no window", "run", strings.Replace(goodSettings, "1000", "0", 1), []string{"x"}, "window"},
		{"-unattended is no setting", "run", strings.Replace(goodSettings, `"saver"`, `"unattended"`, 1), []string{"x"}, "unknown field"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			write(t, path, c.file)
			cfg, err := readConfig(c.command, append([]string{"-config", path}, c.args...), &syncText{})
			if c.refused == "" {
				if err != nil || !filepath.IsAbs(cfg.WorkDir) || cfg.Saver {
					t.Errorf("got %+v, %v", cfg, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.refused) || strings.Contains(err.Error(), slip) {
				t.Errorf("the error is %v, want one with %q", err, c.refused)
			}
		})
	}

	path := filepath.Join(t.TempDir(), "settings.json")
	write(t, path, goodSettings)
	cfg, err := readConfig("run", []string{"-config", path, "-tool-host", "other", "-saver", "x"}, &syncText{})
	if err != nil || cfg.ToolHost != "other" || !cfg.Saver {
		t.Errorf("a flag does not win over the file: %+v, %v", cfg, err)
	}
}

// TestExitCodes: a wrong command line is told apart from a run that failed.
func TestExitCodes(t *testing.T) {
	unknown := filepath.Join(t.TempDir(), "settings.json")
	write(t, unknown, strings.Replace(goodSettings, "saver", "save", 1))
	for _, c := range []struct {
		args []string
		want int
	}{
		{nil, exitUsage},
		{[]string{"fly"}, exitUsage},
		{[]string{"session"}, exitUsage},
		{[]string{"run", "-key", "x", "y"}, exitUsage},
		{[]string{"run", "-config", filepath.Join(t.TempDir(), "none.json"), "x"}, exitUsage},
		{[]string{"run", "-config", unknown, "x"}, exitUsage},
		{[]string{"help"}, exitOK},
		{[]string{"run", "-h"}, exitOK},
		{[]string{"version"}, exitOK},
		{[]string{"session", "show", filepath.Join(t.TempDir(), "none.jsonl")}, exitFailed},
	} {
		if got := run(t.Context(), c.args, strings.NewReader(""), &syncText{}, &syncText{}); got != c.want {
			t.Errorf("fingers %v ends with %d, want %d", c.args, got, c.want)
		}
	}
}

// TestErrorsAreClean: a name in the repository does not steer the terminal through the text of an error.
func TestErrorsAreClean(t *testing.T) {
	t.Setenv("A_KEY", testKey)
	folder := t.TempDir()
	settings := filepath.Join(folder, "settings.json")
	write(t, settings, goodSettings)
	write(t, filepath.Join(folder, ".agents", "skills", "a\x1b[2Jb", "SKILL.md"), strings.Repeat("x", maxInstructions+1))
	errs := &syncText{}
	got := run(t.Context(), []string{"run", "-config", settings, "-work-dir", folder, "x"}, strings.NewReader(""), &syncText{}, errs)
	if got != exitFailed || !strings.Contains(errs.String(), "a[2Jb") || strings.Contains(errs.String(), "\x1b") {
		t.Errorf("the program ends with %d and writes %q", got, errs)
	}
}

// TestSources: the process ends in main.go only, and nothing in this program starts another one by itself.
func TestSources(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("no files", err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"os.Exit(", "log.Fatal", `"os/exec"`, "os.Setenv(", `"plugin"`} {
			if strings.Contains(string(text), word) && (word != "os.Exit(" || name != "main.go") {
				t.Errorf("%s has %s", name, word)
			}
		}
	}
}

// TestRefusedConfigurations: the managed mode says no to what this program cannot do, and does not leave it out in silence.
func TestRefusedConfigurations(t *testing.T) {
	set := settingsOf(t.TempDir())
	for want, conf := range map[string]rpc.Configure{
		"mcp_servers": {Provider: set.Models[0].Provider, ModelID: set.Models[0].ID, MCPServers: []rpc.MCPServer{{Name: "github"}}},
		"no model":    {Provider: set.Models[0].Provider, ModelID: "another"},
	} {
		if _, err := (&host{set: set}).Open(t.Context(), &conf, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the error is %v, want one with %q", err, want)
		}
	}
}

func TestAllowed(t *testing.T) {
	rules := []string{"api.example.com", "*.models.example.com:8443", "[::1]:80"}
	for address, want := range map[string]bool{
		"https://api.example.com/v1":               true,
		"https://API.example.com:9/v1":             true,
		"https://evil-api.example.com":             false,
		"https://api.example.com.evil.com":         false,
		"https://a.models.example.com:8443":        true,
		"https://a.models.example.com":             false,
		"https://models.example.com:8443":          false,
		"https://evilmodels.example.com:8443":      false,
		"http://[::1]/v1":                          true,
		"https://[::1]/v1":                         false,
		"https://api.example.com" + "@evil.com/v1": false,
		"https://other.com/https://api.example":    false,
	} {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if got := allowed(rpc.Network{AllowList: true, Hosts: rules}, u); got != want {
			t.Errorf("%s: %v, want %v", address, got, want)
		}
		if !allowed(rpc.Network{Hosts: rules}, u) {
			t.Errorf("%s is refused without a list", address)
		}
	}
	if u, _ := url.Parse("https://api.example.com"); allowed(rpc.Network{AllowList: true}, u) {
		t.Error("an empty list lets a request go")
	}
}

func TestHider(t *testing.T) {
	keys := map[string]string{"LONG": testKey, "SHORT": "word"}
	hide := hiderOf([]model{{KeyEnv: "LONG"}, {KeyEnv: "SHORT"}, {KeyEnv: "NONE"}, {}}, func(name string) string { return keys[name] })
	in := "a word, " + testKey + ", " + jsonOf(t, testKey)
	if got, want := string(hide([]byte(in))), `a word, [redacted], "[redacted]"`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}

	keys = map[string]string{"SHORT": "test-key-1", "LONG": "test-key-1-and-more"} // one is a part of the other
	hide = hiderOf([]model{{KeyEnv: "SHORT"}, {KeyEnv: "LONG"}}, func(name string) string { return keys[name] })
	if got := string(hide([]byte("test-key-1-and-more test-key-1"))); got != "[redacted] [redacted]" {
		t.Errorf("a part of a key stays: %s", got)
	}
}

func TestProtocolVersion(t *testing.T) {
	for in, want := range map[string]string{"v1.2.3": "1.2.3", "1.2.3-rc.1": "1.2.3-rc.1", "31bc897": "0.0.0-31bc897", "v1.2": "0.0.0-1.2"} {
		if got := protocolVersion(in); got != want {
			t.Errorf("%s becomes %s, want %s", in, got, want)
		}
	}
}

const (
	fileHeader = `{"type":"session","version":3,"id":"s","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/"}` + "\n"
	fileEntry  = `{"type":"message","id":"u","parentId":null,"timestamp":"2026-01-01T00:00:00.000Z",` +
		`"message":{"role":"user","content":"Is it test-key-12345?","timestamp":1}}` + "\n"
)

// TestSessionFile: half a line of a crash does not swallow the next entry, a link stays a link, and no key gets in.
func TestSessionFile(t *testing.T) {
	folder := t.TempDir()
	real, link := filepath.Join(folder, "real.jsonl"), filepath.Join(folder, "link.jsonl")
	write(t, real, fileHeader+fileEntry+`{"type":"mess`)
	if err := os.Chmod(real, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	hide := func(b []byte) []byte { return []byte(strings.ReplaceAll(string(b), "test-key-12345", hiddenKey)) }
	f, h, es, err := openSessionFile(link, session.Header{}, hide)
	if err != nil {
		t.Fatal(err)
	}
	if h.ID != "s" || strings.Contains(string(es[0].Raw), "12345") {
		t.Errorf("the conversation is %+v with %s", h, es[0].Raw)
	}
	entry := session.Entry{Type: "custom", ID: "x", ParentID: "u", Raw: []byte(`{"type":"custom","id":"x","parentId":"u","data":"test-key-12345"}`)}
	if err := errors.Join(f.add(entry), f.close()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Error("the link was replaced by a file")
	}
	if info, err := os.Stat(real); err != nil || info.Mode().Perm() != 0o600 {
		t.Error("others can read the session file")
	}
	text, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(text), "12345") || !strings.HasSuffix(string(text), "\n"+`{"type":"custom","id":"x","parentId":"u","data":"[redacted]"}`+"\n") {
		t.Errorf("the file holds\n%s", text)
	}
	if left, _ := filepath.Glob(filepath.Join(folder, ".fingers-session-*")); len(left) > 0 {
		t.Errorf("these files are left: %v", left)
	}
}

// TestSessionCommands: show writes the conversation without a character that steers the terminal, and export never replaces a
// file and never hides that a line is damaged.
func TestSessionCommands(t *testing.T) {
	folder := t.TempDir()
	good, bad, target := filepath.Join(folder, "good.jsonl"), filepath.Join(folder, "bad.jsonl"), filepath.Join(folder, "new.jsonl")
	write(t, good, fileHeader+strings.Replace(fileEntry, "Is it", `Is\u001b[2J it`, 1))
	write(t, bad, fileHeader+fileEntry+"{half\n")
	out := &syncText{}
	if err := showSession(good, out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\nyou:\nIs[2J it test-key-12345?\n") {
		t.Errorf("show wrote %q", out)
	}
	if err := exportSession(good, target, nil); err != nil {
		t.Fatal(err)
	}
	if _, es, err := readSession(target); err != nil || len(es) != 1 {
		t.Errorf("the export has %d entries, %v", len(es), err)
	}
	if err := exportSession(good, target, nil); !errors.Is(err, fs.ErrExist) {
		t.Errorf("an export over a file gives %v", err)
	}
	if err := exportSession(bad, "", &syncText{}); !errors.Is(err, errDamaged) {
		t.Errorf("the export of a damaged file gives %v", err)
	}
}

// TestInstructions: only texts of the repository are read, and only their own files.
func TestInstructions(t *testing.T) {
	outside, top := t.TempDir(), t.TempDir()
	at := func(name string) string { return filepath.Join(top, filepath.FromSlash(name)) }
	write(t, at(".git/HEAD"), "")
	write(t, at("AGENTS.md"), "Outer.")
	write(t, at("a/b/AGENTS.md"), "Inner.")
	write(t, at("a/b/.agents/skills/README.md"), "A file beside the skills.")
	write(t, at("a/b/.agents/skills/one/SKILL.md"), "---\nname: first\ndescription: >\n  Does one\n  thing.\nother: x\n---\nDo it.")
	write(t, at("a/b/.agents/skills/two/SKILL.md"), "No description.")
	found, err := readInstructions(at("a/b"))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, f := range found.files {
		files = append(files, f.Text)
	}
	if !slices.Equal(files, []string{"Outer.", "Inner."}) {
		t.Errorf("the instructions are %q", files)
	}
	if len(found.skills) != 1 || found.skills[0].Name != "first" || found.skills[0].Description != "Does one thing." {
		t.Errorf("the skills are %+v", found.skills)
	}
	text, err := systemText([]string{"read"}, false, at("a/b"), found)
	if err != nil || !strings.Contains(text, "Inner.") || !strings.Contains(text, "Does one thing.") || strings.Contains(text, "Do it.") {
		t.Errorf("the system text is %s, %v", text, err)
	}

	write(t, filepath.Join(outside, "secret"), "Private.")
	if err := os.Symlink(filepath.Join(outside, "secret"), at("a/AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if found, err := readInstructions(at("a/b")); err == nil {
		t.Errorf("a link out of the repository was followed: %+v", found.files)
	}

	// Without a repository nothing above the folder counts.
	write(t, filepath.Join(outside, "AGENTS.md"), "Of somebody else.")
	write(t, filepath.Join(outside, "work", "AGENTS.md"), "Mine.")
	if found, err := readInstructions(filepath.Join(outside, "work")); err != nil || len(found.files) != 1 {
		t.Errorf("got %+v, %v", found.files, err)
	}
	write(t, filepath.Join(outside, "work", "AGENTS.md"), strings.Repeat("x", maxInstructions+1))
	if _, err := readInstructions(filepath.Join(outside, "work")); err == nil {
		t.Error("a file that is too long was read")
	}
}

func TestFrontMatter(t *testing.T) {
	for _, c := range []struct{ in, name, description string }{
		{"---\nname: 'a'\ndescription: \"b: c\"\n---\n", "a", "b: c"},
		{"---\r\nname: a\r\n---\r\n", "a", ""},
		{"---\nname: a\n", "", ""},
		{"name: a\n---\n", "", ""},
	} {
		if got := frontMatter(c.in); got["name"] != c.name || got["description"] != c.description {
			t.Errorf("%q gives %v", c.in, got)
		}
	}
}
