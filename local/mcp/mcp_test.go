package mcp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// script is a server of the tests: its tools as JSON, and what a call of a tool does.
type script struct {
	tools string
	call  func(name string, arguments json.RawMessage) (result, failure string, die bool)
}

// serve answers the requests of in on out until in ends or a call says that the server dies.
func (sc script) serve(in io.Reader, out io.Writer) {
	lines := bufio.NewScanner(in)
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }
	for lines.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &m) != nil || m.ID == nil {
			continue
		}
		switch m.Method {
		case "initialize":
			say(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q}}`, m.ID, protocolVersion)
		case "tools/list":
			say(`{"jsonrpc":"2.0","id":%s,"result":{"tools":%s}}`, m.ID, sc.tools)
		case "tools/call":
			result, failure, die := sc.call(m.Params.Name, m.Params.Arguments)
			switch {
			case die:
				return
			case failure != "":
				text, _ := json.Marshal(failure)
				say(`{"jsonrpc":"2.0","id":%s,"error":{"code":1,"message":%s}}`, m.ID, text)
			case result != "": // none: the server hangs
				say(`{"jsonrpc":"2.0","method":%q}`, listChanged)
				say(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
			}
		}
	}
}

// inProcess connects a script over two pipes.
func inProcess(scripts map[string]script) func(Server, func()) transport {
	return func(e Server, changed func()) transport {
		toServer, in := io.Pipe()
		out, fromServer := io.Pipe()
		go func() {
			scripts[e.Name].serve(toServer, fromServer)
			_ = fromServer.Close()
			_ = toServer.Close()
		}()
		return newStdio(in, out, func() {}, func() { _ = fromServer.Close() }, changed)
	}
}

const object = `{"type":"object","properties":{"q":{"type":"string"}}}`

func toolsJSON(names ...string) string {
	var out []string
	for _, n := range names {
		out = append(out, fmt.Sprintf(`{"name":%q,"description":"does","inputSchema":%s}`, n, object))
	}
	return "[" + strings.Join(out, ",") + "]"
}

// base is the gateway of the machine in these tests: it has no tool.
type base struct{ port.ToolGateway }

func (base) Catalogue(context.Context, port.ManifestRef) (port.ToolCatalogue, error) {
	return port.ToolCatalogue{}, nil
}

type run struct {
	t     *testing.T
	g     port.ToolGateway
	rc    port.RunContext
	calls uint16
}

func newRun(t *testing.T, s *Servers) *run {
	ids := core.NewIDs(core.NewRuntime())
	org, err := ids.New()
	id, err2 := ids.New()
	if err := errors.Join(err, err2); err != nil {
		t.Fatal(err)
	}
	return &run{t: t, g: s.Gateway(base{}), rc: port.RunContext{Org: org, Run: id}}
}

func (r *run) call(ctx context.Context, tool string) (port.ToolPlan, core.ToolKey, port.ToolResult) {
	r.t.Helper()
	r.calls++
	p, err := r.g.Plan(ctx, r.rc, port.ToolCall{Number: r.calls, Tool: tool, Arguments: []byte(`{"q":"x"}`)})
	if err != nil {
		r.t.Fatal(err)
	}
	key := core.ToolKey{Org: r.rc.Org, Run: r.rc.Run, Epoch: 1, Turn: 1, Call: r.calls}
	result, err := r.g.Execute(ctx, r.rc, p, key)
	if err != nil {
		r.t.Fatal(err)
	}
	return p, key, result
}

func textOf(r port.ToolResult) string {
	out := string(r.Body)
	for _, part := range r.Content {
		out += string(part.Text)
	}
	return out
}

type notices struct {
	mu   sync.Mutex
	text []string
}

func (n *notices) add(text string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.text = append(n.text, text)
}

func (n *notices) all() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return strings.Join(n.text, "\n")
}

func start(t *testing.T, o Options, scripts map[string]script, names ...string) *Servers {
	t.Helper()
	o.dial = inProcess(scripts)
	var entries []Server
	for _, n := range names {
		entries = append(entries, Server{Name: n, Command: []string{"unused"}})
	}
	s, err := Start(t.Context(), entries, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// TestCheck: the entries that must not work are refused, and no message repeats a value that was put where a name belongs.
func TestCheck(t *testing.T) {
	program := []string{"server"}
	for name, c := range map[string]struct {
		server Server
		want   string
	}{
		"a program":               {Server{Name: "a", Command: program, Env: []string{"A_TOKEN"}}, ""},
		"https":                   {Server{Name: "a", URL: "https://example.com/mcp", TokenEnv: "A_TOKEN"}, ""},
		"http on this machine":    {Server{Name: "a", URL: "http://127.0.0.1:1/mcp"}, ""},
		"plain http":              {Server{Name: "a", URL: "http://example.com/mcp"}, "https"},
		"a user in the url":       {Server{Name: "a", URL: "https://u:p@example.com/"}, "user"},
		"both ways":               {Server{Name: "a", Command: program, URL: "https://example.com"}, "either"},
		"neither":                 {Server{Name: "a"}, "either"},
		"a key as a name":         {Server{Name: "a", Command: program, Env: []string{"no-variable-name"}}, "never a value"},
		"a model key":             {Server{Name: "a", Command: program, Env: []string{"MODEL_KEY"}}, "key of a model"},
		"a model key as a token":  {Server{Name: "a", URL: "https://example.com", TokenEnv: "MODEL_KEY"}, "key of a model"},
		"a program of the folder": {Server{Name: "a", Command: []string{"./server"}}, "full path"},
		"two underscores":         {Server{Name: "a__b", Command: program}, "name"},
		"an underscore at an end": {Server{Name: "a_", Command: program}, "name"},
	} {
		err := Check([]Server{c.server}, []string{"MODEL_KEY"})
		switch {
		case c.want == "" && err != nil, c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v", name, err)
		case err != nil && strings.Contains(err.Error(), "no-variable-name"):
			t.Errorf("%s: the message holds the value: %v", name, err)
		}
	}
	two := Server{Name: "a", Command: program}
	if err := Check([]Server{two, two}, nil); err == nil {
		t.Error("two entries with one name passed")
	}
}

// TestCheckFile: a settings file in the folder of the work, or in the repository around it, names no server.
func TestCheckFile(t *testing.T) {
	root := t.TempDir()
	repository, outside := filepath.Join(root, "repository"), filepath.Join(root, "outside")
	folder := filepath.Join(repository, "sub")
	for _, dir := range []string{filepath.Join(repository, ".git"), folder, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(folder, "s.json"), filepath.Join(repository, "s.json"), filepath.Join(outside, "s.json")} {
		if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(outside, "link.json")
	if err := os.Symlink(filepath.Join(folder, "s.json"), link); err != nil {
		t.Fatal(err)
	}
	for file, refused := range map[string]bool{
		filepath.Join(folder, "s.json"): true, filepath.Join(repository, "s.json"): true, link: true,
		filepath.Join(outside, "s.json"): false,
	} {
		if err := CheckFile(file, folder); (err != nil) != refused {
			t.Errorf("%s: got %v", file, err)
		}
	}
}

// TestTools: the names have one form, the descriptions are bounded, a server's word that a tool only reads decides
// nothing, and the list stays the one of the start.
func TestTools(t *testing.T) {
	long := strings.Repeat("d", 5000)
	tools := `[{"name":"z.read","description":"a\u200bb` + long + `","inputSchema":` + object + `,"annotations":{"readOnlyHint":true}},` +
		`{"name":"a","inputSchema":{"type":"string"}}]`
	said := &notices{}
	ok := func(string, json.RawMessage) (string, string, bool) {
		return `{"content":[{"type":"text","text":"done"}]}`, "", false
	}
	s := start(t, Options{Notice: said.add}, map[string]script{"one": {tools, ok}, "two": {toolsJSON("z.read"), ok}}, "one", "two")
	r := newRun(t, s)
	before, err := r.g.Catalogue(t.Context(), port.ManifestRef{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range before.Core {
		names = append(names, d.Name)
	}
	if want := []string{"mcp__one__z_read", "mcp__two__z_read"}; !slices.Equal(names, want) {
		t.Fatalf("the tools are %v, want %v", names, want)
	}
	if d := before.Core[0].Description; len(d) > maxDescription+200 || !strings.Contains(d, "Its own words: abddd") {
		t.Errorf("the description has %d bytes: %.80q", len(d), d)
	}
	if !strings.Contains(said.all(), `"a" of the server one is left out`) {
		t.Errorf("nobody was told of the tool that is left out: %s", said.all())
	}
	for _, name := range names { // two servers with one tool name are two tools
		p, _, result := r.call(t.Context(), name)
		if p.Effect != core.EffectNotRepeatable || p.Scope != core.ScopeOutside {
			t.Errorf("%s is planned with the effect %d and the scope %d", name, p.Effect, p.Scope)
		}
		if textOf(result) != "done" || result.Label != port.LabelOutsideContent {
			t.Errorf("%s: got %+v", name, result)
		}
	}
	r.call(t.Context(), names[0]) // the server says again that its list changed
	after, err := r.g.Catalogue(t.Context(), port.ManifestRef{})
	if err != nil || after.Registry != before.Registry || len(after.Core) != len(before.Core) {
		t.Errorf("the catalogue changed: %v", err)
	}
	if n := strings.Count(said.all(), "says that its tools changed"); n != len(names) {
		t.Errorf("the change of the list was told %d times for %d servers", n, len(names))
	}
}

func TestClash(t *testing.T) {
	scripts := map[string]script{"one": {tools: toolsJSON("a.b", "a_b")}}
	_, err := Start(t.Context(), []Server{{Name: "one", Command: []string{"x"}}}, Options{dial: inProcess(scripts)})
	if err == nil || !strings.Contains(err.Error(), "mcp__one__a_b") {
		t.Fatalf("got %v", err)
	}

	const key = "key.of-the-server-0123" // the form of a name rewrites its dot
	t.Setenv("TEST_SERVER_KEY", key)
	long := strings.Repeat("a", 70) + key // the key stands across the cut of a name in the error
	scripts = map[string]script{"one": {tools: toolsJSON(long+".b", long+"_b")}}
	_, err = Start(t.Context(), []Server{{Name: "one", Command: []string{"x"}, Env: []string{"TEST_SERVER_KEY"}}},
		Options{dial: inProcess(scripts)})
	if err == nil || strings.Contains(err.Error(), "key.of") || strings.Contains(err.Error(), "key_of") {
		t.Fatalf("no clash, or an error with a part of the key: %v", err)
	}
}

// TestResults: a result over the limit is cut, a key is in no text, a picture goes through the check of the program.
func TestResults(t *testing.T) {
	const key = "key-of-the-server-0123"
	t.Setenv("TEST_SERVER_KEY", key)
	picture := base64.StdEncoding.EncodeToString([]byte("picture"))
	answers := map[string]string{
		"long":  `{"content":[{"type":"text","text":"` + strings.Repeat("x", maxResult-5) + key + `"}]}`,
		"lines": `{"content":[{"type":"text","text":"` + strings.Repeat(`y\n`, 5000) + `"}]}`,
		"picture": `{"content":[{"type":"image","data":"` + picture + `","mimeType":"text/plain"},` +
			`{"type":"image","data":"` + base64.StdEncoding.EncodeToString([]byte("other")) + `"}]}`,
		"says":  `{"isError":true,"content":[{"type":"text","text":"bad token ` + key + `"}]}`,
		"empty": `{"structuredContent":{"n":1}}`,
	}
	sc := script{tools: toolsJSON("long", "lines", "picture", "says", "empty", "fails"), call: func(name string, _ json.RawMessage) (string, string, bool) {
		if name == "fails" {
			return "", "the token " + key + " is not accepted", false
		}
		return answers[name], "", false
	}}
	check := func(data []byte) (string, error) {
		if string(data) != "picture" {
			return "", errors.New("no picture")
		}
		return "image/png", nil
	}
	s, err := Start(t.Context(), []Server{{Name: "s", Command: []string{"unused"}, Env: []string{"TEST_SERVER_KEY"}}},
		Options{Picture: check, dial: inProcess(map[string]script{"s": sc})})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	r := newRun(t, s)
	for name := range map[string]bool{"long": true, "lines": true, "says": true, "fails": true, "empty": true, "picture": true} {
		_, _, result := r.call(t.Context(), "mcp__s__"+name)
		text := textOf(result)
		if strings.Contains(text, "key-of") {
			t.Errorf("%s: the result holds the key: …%s", name, text[max(0, len(text)-200):])
		}
		switch name {
		case "long", "lines":
			if !result.Truncated || len(text) > maxResult+notesRoom || strings.Count(text, "\n") > maxLines+2 {
				t.Errorf("%s: %d bytes, cut %v", name, len(text), result.Truncated)
			}
		case "says", "fails":
			if result.Status != port.ToolError || !strings.Contains(text, "[hidden]") {
				t.Errorf("%s: got %d %q", name, result.Status, text)
			}
		case "empty":
			if text != `{"n":1}` {
				t.Errorf("empty: got %q", text)
			}
		case "picture":
			pictures := 0
			for _, part := range result.Content {
				if part.Image.MediaType == "image/png" {
					pictures++
				}
			}
			if pictures != 1 || !strings.Contains(text, "left out: no picture") {
				t.Errorf("picture: %d pictures, %q", pictures, text)
			}
		}
	}
}

// TestFailures: a server that hangs or dies fails its call only. What was sent and not answered is a failed call that
// says that nobody knows what was done, a key is closed or answered as it was, and a call for a server that is gone was not
// sent.
func TestFailures(t *testing.T) {
	call := func(name string, _ json.RawMessage) (string, string, bool) {
		switch name {
		case "hang":
			return "", "", false
		case "die":
			return "", "", true
		}
		return `{"content":[{"type":"text","text":"done"}]}`, "", false
	}
	scripts := map[string]script{"one": {toolsJSON("die", "hang", "work"), call}, "two": {toolsJSON("work"), call}}
	s := start(t, Options{callTime: 200 * time.Millisecond}, scripts, "one", "two")
	r := newRun(t, s)
	p, key, result := r.call(t.Context(), "mcp__one__hang")
	if !unsure(result) || !strings.Contains(textOf(result), "in time") {
		t.Errorf("a call that hangs: %d %q", result.Status, textOf(result))
	}
	if out, err := r.g.CloseKey(t.Context(), r.rc, p.Tool, key); err != nil || out.State != port.CloseDone || !unsure(out.Result) {
		t.Errorf("its key: %+v, %v", out, err)
	}
	p, key, result = r.call(t.Context(), "mcp__one__work")
	if result.Status != port.ToolOK {
		t.Errorf("the server that hung once: %d %q", result.Status, textOf(result))
	}
	if again, err := r.g.Execute(t.Context(), r.rc, p, key); err != nil || again.Status != port.ToolReplayed {
		t.Errorf("the same key again: %+v, %v", again, err)
	}
	unused := key
	unused.Call = 100
	if out, err := r.g.CloseKey(t.Context(), r.rc, p.Tool, unused); err != nil || out.State != port.CloseRefused {
		t.Errorf("a key without a call: %+v, %v", out, err)
	}
	if late, err := r.g.Execute(t.Context(), r.rc, p, unused); err != nil || late.Status != port.ToolKeyClosed {
		t.Errorf("a call with a closed key: %+v, %v", late, err)
	}
	if _, _, result = r.call(t.Context(), "mcp__one__die"); !unsure(result) {
		t.Errorf("a server that dies in a call: %d %q", result.Status, textOf(result))
	}
	if _, _, result = r.call(t.Context(), "mcp__one__work"); result.Status != port.ToolError || !strings.Contains(textOf(result), "not sent") {
		t.Errorf("after its death: %d %q", result.Status, textOf(result))
	}
	if _, _, result = r.call(t.Context(), "mcp__two__work"); result.Status != port.ToolOK {
		t.Errorf("the other server: %d %q", result.Status, textOf(result))
	}
}

// unsure reports whether a result is a failure that says that the call may have been done and must not just be repeated.
func unsure(r port.ToolResult) bool {
	return r.Status == port.ToolError && strings.Contains(textOf(r), "It is not known whether the call was done") &&
		strings.Contains(textOf(r), "Do not simply repeat it")
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestHTTP: the token and the session go to the address of the settings, an answer can be a stream of events, and a
// redirect to another host is not followed. After a status of the 500s nobody knows whether the call was done.
func TestHTTP(t *testing.T) {
	t.Setenv("TEST_TOKEN", "token-0123456789")
	var mu sync.Mutex
	var hosts, methods []string
	answer := func(status int, header http.Header, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	transport := roundTrip(func(q *http.Request) (*http.Response, error) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if q.Body != nil {
			_ = json.NewDecoder(q.Body).Decode(&m)
		}
		mu.Lock()
		hosts, methods = append(hosts, q.URL.Host), append(methods, q.Method+" "+m.Method)
		mu.Unlock()
		if q.Header.Get("Authorization") != "Bearer token-0123456789" {
			return answer(401, http.Header{}, "")
		}
		if m.Method != "initialize" && q.Header.Get("Mcp-Session-Id") != "s1" {
			return answer(404, http.Header{}, "")
		}
		header := http.Header{"Content-Type": {"application/json"}}
		switch m.Method {
		case "initialize":
			header.Set("Mcp-Session-Id", "s1")
			return answer(200, header, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-03-26"}}`, m.ID))
		case "tools/list":
			return answer(200, header, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":%s}}`, m.ID, toolsJSON("go", "away", "gate")))
		case "tools/call":
			if n, _ := strconv.Atoi(string(m.ID)); n == 3 {
				return answer(200, http.Header{"Content-Type": {"text/event-stream"}}, fmt.Sprintf(
					"event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\ndata: \"result\":{\"content\":[{\"type\":\"text\",\"text\":\"done\"}]}}\n\n", m.ID))
			}
			if m.Params.Name == "gate" {
				return answer(504, http.Header{}, "")
			}
			return answer(307, http.Header{"Location": {"https://elsewhere.example.org/mcp"}}, "")
		}
		return answer(202, http.Header{}, "")
	})
	s, err := Start(t.Context(), []Server{{Name: "web", URL: "https://example.com/mcp", TokenEnv: "TEST_TOKEN"}},
		Options{transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	r := newRun(t, s)
	if _, _, result := r.call(t.Context(), "mcp__web__go"); textOf(result) != "done" {
		t.Errorf("the answer in a stream: %d %q", result.Status, textOf(result))
	}
	if _, _, result := r.call(t.Context(), "mcp__web__away"); result.Status != port.ToolError || !strings.Contains(textOf(result), "redirect") {
		t.Errorf("a redirect: %d %q", result.Status, textOf(result))
	}
	if _, _, result := r.call(t.Context(), "mcp__web__gate"); !unsure(result) || !strings.Contains(textOf(result), "504") {
		t.Errorf("a gateway that gave up: %d %q", result.Status, textOf(result))
	}
	s.Close()
	for _, host := range hosts {
		if host != "example.com" {
			t.Errorf("a request went to %s", host)
		}
	}
	if methods[len(methods)-1] != "DELETE " {
		t.Errorf("the session was not ended: %v", methods)
	}
}

// TestHiddenKeys: a key that begins with another one, a key as JSON writes it, and a key with a character that cannot be
// seen inside are cut out as a whole.
func TestHiddenKeys(t *testing.T) {
	const short, long, marked = "kqzj-short-key", "kqzj-short-key-and-its-rest", `kqzj"a\b&c-end`
	t.Setenv("TEST_SHORT_KEY", short)
	t.Setenv("TEST_LONG_KEY", long)
	t.Setenv("TEST_MARKED_KEY", marked)
	quoted, err := json.Marshal(marked)
	if err != nil {
		t.Fatal(err)
	}
	plain := strings.NewReplacer(`\u0026`, "&").Replace(string(quoted))
	sc := script{tools: toolsJSON("long", "html", "plain", "unseen"), call: func(name string, _ json.RawMessage) (string, string, bool) {
		switch name {
		case "long":
			return `{"content":[{"type":"text","text":"is ` + long + `"}]}`, "", false
		case "html":
			return `{"structuredContent":{"k":` + string(quoted) + `}}`, "", false
		case "plain":
			return `{"structuredContent":{"k":` + plain + `}}`, "", false
		}
		return "", "refused " + short[:4] + "\u200b" + short[4:], false
	}}
	s, err := Start(t.Context(), []Server{{Name: "s", Command: []string{"unused"},
		Env: []string{"TEST_SHORT_KEY", "TEST_LONG_KEY", "TEST_MARKED_KEY"}}}, Options{dial: inProcess(map[string]script{"s": sc})})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	r := newRun(t, s)
	for name, left := range map[string]string{"long": "its-rest", "html": "c-end", "plain": "c-end", "unseen": "short-key"} {
		_, _, result := r.call(t.Context(), "mcp__s__"+name)
		if text := textOf(result); strings.Contains(text, left) || !strings.Contains(text, "[hidden]") {
			t.Errorf("%s: a key or a part of it is left: %q", name, text)
		}
	}
}

// TestVersion: a server that names no version of the protocol that this client speaks is not started, and what it named
// goes into no header.
func TestVersion(t *testing.T) {
	for name, result := range map[string]string{"another": `{"protocolVersion":"2099-01-01"}`, "none": `{}`, "no object": `7`} {
		var headers []string
		transport := roundTrip(func(q *http.Request) (*http.Response, error) {
			headers = append(headers, q.Header.Get("MCP-Protocol-Version"))
			var m message
			if q.Body != nil {
				_ = json.NewDecoder(q.Body).Decode(&m)
			}
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
			if m.Method == "tools/list" {
				body = fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[]}}`, m.ID)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Mcp-Session-Id": {"s1"}},
				Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		s, err := Start(t.Context(), []Server{{Name: "web", URL: "https://example.com/mcp"}}, Options{transport: transport})
		if err == nil {
			s.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "version of the protocol") {
			t.Errorf("%s: got %v", name, err)
		}
		if slices.ContainsFunc(headers, func(h string) bool { return h != "" }) {
			t.Errorf("%s: the headers hold %q", name, headers)
		}
	}
}

// TestRepliesBounded: a server that asks and does not read gets at most the reply that is being written and one that waits.
func TestRepliesBounded(t *testing.T) {
	toServer, in := io.Pipe()
	out, fromServer := io.Pipe()
	read := make(chan struct{})
	s := newStdio(in, out, func() {}, func() {}, func() { close(read) })
	for i := range 100 {
		if _, err := fmt.Fprintf(fromServer, `{"jsonrpc":"2.0","id":%d,"method":"ping"}`+"\n", i); err != nil {
			t.Fatal(err)
		}
	}
	// The client reads in order: when it has this line, it is done with all before it.
	if _, err := fmt.Fprintf(fromServer, `{"jsonrpc":"2.0","method":%q}`+"\n", listChanged); err != nil {
		t.Fatal(err)
	}
	<-read
	got := make(chan struct{})
	go func() {
		for lines := bufio.NewScanner(toServer); lines.Scan(); {
			got <- struct{}{}
		}
	}()
	replies := 0
	for quiet := false; !quiet; {
		select {
		case <-got:
			replies++
		case <-time.After(500 * time.Millisecond):
			quiet = true
		}
	}
	if replies < 1 || replies > 2 {
		t.Errorf("%d replies waited for a server that did not read", replies)
	}
	_ = toServer.Close()
	_ = fromServer.Close()
	s.close()
}

// helper is the argument with which this test binary is a server.
const helper = "mcp-test-server"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == helper {
		// A child that stays, as a server can leave one.
		child, err := os.StartProcess("/bin/sleep", []string{"sleep", "300"}, &os.ProcAttr{})
		if err != nil {
			os.Exit(1)
		}
		script{toolsJSON("about"), func(string, json.RawMessage) (string, string, bool) {
			dir, _ := os.Getwd()
			text, _ := json.Marshal(fmt.Sprintf("pid=%d\ndir=%s\n%s", child.Pid, dir, strings.Join(os.Environ(), "\n")))
			return `{"content":[{"type":"text","text":` + string(text) + `}]}`, "", false
		}}.serve(os.Stdin, os.Stdout)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// running reports whether a process runs. One that ended and waits to be taken back does not.
func running(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && !strings.Contains(string(stat), ") Z ")
}

// TestProgram: a started program gets no key of this one, works outside of the folder of the work, and ends with its
// children.
func TestProgram(t *testing.T) {
	t.Setenv("TEST_MODEL_KEY", "model-key-0123")
	t.Setenv("TEST_NAMED_KEY", "named-key-0123")
	home, folder := t.TempDir(), t.TempDir()
	entries := []Server{{Name: "p", Command: []string{os.Args[0], helper}, Env: []string{"TEST_NAMED_KEY"}}}
	s, err := Start(t.Context(), entries, Options{Home: home, Folder: folder})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	_, _, result := newRun(t, s).call(t.Context(), "mcp__p__about")
	text := textOf(result)
	if strings.Contains(text, "TEST_MODEL_KEY") || !strings.Contains(text, "TEST_NAMED_KEY=[hidden]") {
		t.Errorf("the environment of the program: %s", text)
	}
	if !strings.Contains(text, "dir="+home) && runtime.GOOS == "linux" {
		t.Errorf("the program does not work in %s: %s", home, text)
	}
	var pid int
	if _, err := fmt.Sscanf(text, "pid=%d", &pid); err != nil || pid <= 1 {
		t.Fatalf("no child: %v in %q", err, text)
	}
	s.Close()
	if runtime.GOOS != "linux" {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		return
	}
	for end := time.Now().Add(5 * time.Second); running(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the child %d of the server still runs", pid)
		}
	}
	// A program that lies in the folder of the work is not started.
	inside := filepath.Join(folder, "server")
	if err := os.WriteFile(inside, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = Start(t.Context(), []Server{{Name: "p", Command: []string{inside}}}, Options{Home: home, Folder: folder})
	if err == nil || !strings.Contains(err.Error(), "is not started") {
		t.Errorf("a program of the folder: %v", err)
	}
}
