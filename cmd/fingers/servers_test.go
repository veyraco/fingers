package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/veyraco/fingers/rpc"
)

const withServers = `{"tool_host":"/bin/host","models":[{"provider":"a","id":"m","family":"openai_chat",` +
	`"base_url":"https://a.example.com","key_env":"A_KEY","window":1000,"max_output":100}],` +
	`"mcp_servers":[{"name":"docs","command":["docs-server"]}]}`

// TestServersSettings: the managed mode refuses a settings file with tool servers, and run and chat refuse one that lies
// in the folder of the work.
func TestServersSettings(t *testing.T) {
	folder, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(folder, "settings.json"), withServers)
	write(t, filepath.Join(outside, "settings.json"), withServers)
	for name, c := range map[string]struct {
		command string
		args    []string
		want    string
	}{
		"run":                   {"run", []string{"-config", filepath.Join(outside, "settings.json"), "-work-dir", folder, "task"}, ""},
		"managed":               {"rpc", []string{"-config", filepath.Join(outside, "settings.json"), "-managed"}, "managed mode starts none"},
		"in the working folder": {"run", []string{"-config", filepath.Join(folder, "settings.json"), "-work-dir", folder, "task"}, "outside of it"},
		"chat, in the folder":   {"chat", []string{"-config", filepath.Join(folder, "settings.json"), "-work-dir", folder}, "outside of it"},
	} {
		var errs syncText
		_, err := readConfig(c.command, c.args, &errs)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// TestServerToolIsAsked: a call of a tool server needs a yes, whatever the tool is called.
func TestServerToolIsAsked(t *testing.T) {
	var errs syncText
	link := newTerminal(&config{}, strings.NewReader(""), &errs, &errs)
	for _, name := range []string{"mcp__docs__read", "mcp__docs__ls"} {
		if d := link.Check(t.Context(), rpc.ToolCall{ID: "1", Name: name, Args: []byte(`{}`)}); d.Refused == "" {
			t.Errorf("%s ran without a yes", name)
		}
	}
}
