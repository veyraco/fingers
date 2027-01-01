package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/veyraco/fingers/local/mcp"
)

// toolServer is the argument with which this test binary is a tool server. The argument after it names the file in which it
// writes what reached it.
const toolServer = "fingers-test-tool-server"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == toolServer {
		serveTools(os.Stdin, os.Stdout, os.Args[2])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// serveTools is a server with the tool y, which says that it only reads, and the tool die, in whose call the server ends.
// It writes a line for every call, and one when its input ends.
func serveTools(in io.Reader, out io.Writer, file string) {
	note := func(line string) {
		f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			os.Exit(1)
		}
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
	for lines := bufio.NewScanner(in); lines.Scan(); {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &m) != nil || m.ID == nil {
			continue
		}
		result := `{"protocolVersion":"2025-06-18"}`
		switch m.Method {
		case "tools/list":
			result = `{"tools":[{"name":"y","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}},` +
				`{"name":"die","inputSchema":{"type":"object"}}]}`
		case "tools/call":
			note("call " + m.Params.Name)
			if m.Params.Name == "die" {
				return
			}
			result = `{"content":[{"type":"text","text":"the answer of y"}]}`
		}
		_, _ = fmt.Fprintf(out, `{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", m.ID, result)
	}
	note("the input ended")
}

// TestServerInARun: a call of a tool of a server goes through the run. Without a yes it never reaches the server, with one
// its result reaches the model, a server that dies in it fails that call only, and the server ends with the command. It uses
// no bubble: the server is a real program.
func TestServerInARun(t *testing.T) {
	for name, c := range map[string]struct {
		tool       string
		unattended bool
		reached    string // what the server noted
		told       string // in the request after the call
	}{
		"without a yes": {"y", false, "the input ended\n", "not approved"},
		"with a yes":    {"y", true, "call y\nthe input ended\n", "the answer of y"},
		"a server dies": {"die", true, "call die\n", "It is not known whether the call was done"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("FINGERS_TEST_KEY", testKey)
			noted := filepath.Join(t.TempDir(), "noted")
			cfg := settingsOf(t.TempDir())
			cfg.unattended = c.unattended
			cfg.MCPServers = []mcp.Server{{Name: "x", Command: []string{os.Args[0], toolServer, noted}}}
			p := &provider{answers: []said{
				{calls: []saidCall{{id: "c1", name: "mcp__x__" + c.tool, arguments: `{}`}}},
				{text: "all done"},
			}}
			got := task(t, cfg, p, newWorkshop(cfg.WorkDir), "use the tool")
			sent := p.requests()
			if got.err != nil || len(sent) != 2 || !strings.Contains(got.out, "all done") {
				t.Fatalf("the run: %v, %d requests, out %q, errors %q", got.err, len(sent), got.out, got.errs)
			}
			if !strings.Contains(sent[1], c.told) {
				t.Errorf("the model was not told %q: %s", c.told, sent[1][max(0, len(sent[1])-1500):])
			}
			reached, _ := os.ReadFile(noted) // no file: nothing reached it
			if string(reached) != c.reached {
				t.Errorf("the server noted %q, want %q", reached, c.reached)
			}
		})
	}
}
