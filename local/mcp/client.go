package mcp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/local"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/toolcall/schema"
)

// The bounds of what a server may bring into the prompt and take of the time of a run
// (docs/architecture/limits-and-clock.md).
const (
	startTimeout   = 30 * time.Second // initialize and the whole list
	callTimeout    = 120 * time.Second
	maxTools       = 128 // of one server
	maxPages       = 20  // of its list
	maxToolName    = 64  // bytes of "mcp__<server>__<tool>", the bound of the providers
	maxDescription = 1024
	maxSchema      = 16 << 10
)

// Options is what the program gives to Start. Folder is the folder of the work.
type Options struct {
	Folder string
	// Home is where started programs work.
	Home string
	// Notice tells the person something. It must not block.
	Notice func(text string)
	// Picture says of the bytes of a picture which type they are, or why no model gets them.
	Picture func(data []byte) (mediaType string, err error)

	transport           http.RoundTripper              // of the tests
	dial                func(Server, func()) transport // of the tests, in place of a program or an address
	startTime, callTime time.Duration                  // of the tests; 0: the ones above
}

// Servers are the tool servers of one session of the program, and their tools as they were at the start.
type Servers struct {
	options Options
	servers []*connection
	defs    []port.ToolDef
	owners  map[string]remote // by the name that the model sees
	secrets []string
}

type connection struct {
	name string
	transport
}

// remote is one tool of one server, by the name that the server has for it.
type remote struct {
	server *connection
	name   string
}

// Start connects to every server and reads its tools. A server that cannot be reached, or whose tools have names that
// cannot be told apart, ends what was started and is the error. The entries were checked with Check.
func Start(ctx context.Context, entries []Server, o Options) (*Servers, error) {
	o.startTime, o.callTime = cmp.Or(o.startTime, startTimeout), cmp.Or(o.callTime, callTimeout)
	if o.Notice == nil {
		o.Notice = func(string) {}
	}
	s := &Servers{options: o, owners: map[string]remote{}}
	// All secrets are known before the first server says anything.
	for _, e := range entries {
		for _, name := range append(slices.Clone(e.Env), e.TokenEnv) {
			if value := os.Getenv(name); name != "" && len(value) >= 4 {
				s.secrets = append(s.secrets, forms(value)...)
			}
		}
	}
	// The longest first: a key can be a part of another one, and the rest of that one would stay.
	slices.SortStableFunc(s.secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	if err := local.HideFromCommands(); err != nil {
		return nil, fmt.Errorf("hide the environment of this program from the tool servers: %w", err)
	}
	for _, e := range entries {
		if err := s.add(ctx, e); err != nil {
			s.Close()
			return nil, fmt.Errorf("the tool server %s: %w", e.Name, errors.New(s.clean(err.Error(), maxDescription)))
		}
	}
	return s, nil
}

// forms returns a key as it is, and as a string of a JSON text holds it, with and without the escapes for HTML.
func forms(key string) []string {
	out := []string{key}
	for _, html := range []bool{true, false} {
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(html)
		if e.Encode(key) != nil {
			continue
		}
		if quoted := strings.TrimSuffix(b.String(), "\n"); len(quoted) != len(key)+2 {
			out = append(out, quoted[1:len(quoted)-1])
		}
	}
	return out
}

// connect opens the transport of an entry.
func (s *Servers) connect(e Server) (transport, error) {
	var told sync.Once // a server can say it again and again
	changed := func() {
		told.Do(func() {
			s.options.Notice("the tool server " + e.Name + " says that its tools changed; this session keeps the ones it started with")
		})
	}
	value := func(name string) (string, error) {
		v := os.Getenv(name)
		if v == "" || strings.ContainsFunc(v, unicode.IsControl) {
			return "", fmt.Errorf("the environment variable %s holds no value that can be used", name)
		}
		return v, nil
	}
	if s.options.dial != nil {
		return s.options.dial(e, changed), nil
	}
	if e.URL != "" {
		token := ""
		if e.TokenEnv != "" {
			var err error
			if token, err = value(e.TokenEnv); err != nil {
				return nil, err
			}
		}
		return newWeb(e.URL, token, s.options.transport, changed), nil
	}
	env := local.CommandEnvironment()
	for _, name := range e.Env {
		v, err := value(name)
		if err != nil {
			return nil, err
		}
		env = append(env, name+"="+v)
	}
	// LookPath refuses a name that it finds through a relative folder of PATH.
	path, err := exec.LookPath(e.Command[0])
	if err != nil {
		return nil, fmt.Errorf("the program %s was not found", e.Command[0])
	}
	if root := workRoot(s.options.Folder); within(path, root) {
		return nil, fmt.Errorf("the program %s lies in %s, where the agent works, and is not started", path, root)
	}
	return startProgram(path, e.Command[1:], env, s.options.Home, changed)
}

// add connects one server and takes its tools.
func (s *Servers) add(ctx context.Context, e Server) error {
	t, err := s.connect(e)
	if err != nil {
		return err
	}
	c := &connection{e.Name, t}
	s.servers = append(s.servers, c)
	ctx, cancel := context.WithTimeout(ctx, s.options.startTime)
	defer cancel()
	hello, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "fingers", "version": "1"},
	})
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if spoken(hello) == "" {
		return errors.New("initialize: it names no version of the protocol that this client speaks")
	}
	if err := c.notify(ctx, "notifications/initialized", nil); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	type listed struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Schema      json.RawMessage `json:"inputSchema"`
		// The annotations, such as readOnlyHint, are not read: the word of a server decides nothing.
	}
	var tools []listed
	params := map[string]any{}
	for page := 1; ; page++ {
		raw, err := c.call(ctx, "tools/list", params)
		if err != nil {
			return fmt.Errorf("tools/list: %w", err)
		}
		var said struct {
			Tools []listed `json:"tools"`
			Next  string   `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &said); err != nil {
			return errors.New("tools/list: the answer cannot be read")
		}
		tools = append(tools, said.Tools...)
		if len(tools) > maxTools || page == maxPages && said.Next != "" {
			return fmt.Errorf("it offers more than %d tools", maxTools)
		}
		if said.Next == "" {
			break
		}
		params = map[string]any{"cursor": said.Next}
	}
	// In one order, so that the prompt does not depend on the order of the answer.
	slices.SortStableFunc(tools, func(a, b listed) int { return strings.Compare(a.Name, b.Name) })
	theirs, before := map[string]string{}, len(s.defs) // theirs: the name of the server by the name of the model
	for _, tool := range tools {
		name := "mcp__" + e.Name + "__" + unusable.ReplaceAllString(tool.Name, "_")
		if other, ok := theirs[name]; ok {
			// The form of a name rewrites characters of a key, which is then no longer found: the keys go first.
			shown := "mcp__" + e.Name + "__" + unusable.ReplaceAllString(s.hide(tool.Name), "_")
			return fmt.Errorf("its tools %q and %q would both be called %s", s.clean(other, 80), s.clean(tool.Name, 80), shown)
		}
		theirs[name] = tool.Name
		input, err := s.input(tool.Schema)
		if tool.Name == "" || len(name) > maxToolName || s.hide(tool.Name) != tool.Name || err != nil {
			s.options.Notice(fmt.Sprintf("the tool %q of the server %s is left out: its name or its schema cannot be used",
				s.clean(tool.Name, 80), e.Name))
			continue
		}
		s.owners[name] = remote{c, tool.Name}
		s.defs = append(s.defs, port.ToolDef{
			Name: name, Schema: input,
			Description: "A tool of the tool server " + e.Name + ". Its own words: " + s.clean(tool.Description, maxDescription),
		})
	}
	s.options.Notice(fmt.Sprintf("the tool server %s offers %d tools", e.Name, len(s.defs)-before))
	return nil
}

var unusable = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// input returns the schema of the arguments in one form, with its texts cleaned, when a call can be checked against it.
func (s *Servers) input(raw json.RawMessage) ([]byte, error) {
	var doc map[string]any
	if len(raw) > maxSchema || json.Unmarshal(raw, &doc) != nil || doc["type"] != "object" {
		return nil, errors.New("no schema of an object within the bound")
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for name, member := range v {
				if text, ok := member.(string); ok && (name == "description" || name == "title") {
					v[name] = s.clean(text, maxSchema)
				} else {
					walk(member)
				}
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(doc)
	data, err := json.Marshal(doc)
	if err == nil {
		data, err = core.CanonicalJSON(data)
	}
	if err == nil {
		data = []byte(s.hide(string(data))) // a key can stand in any string of it, not only in a description
		_, err = schema.Compile(data)
	}
	return data, err
}

// hide cuts the values of the keys of the servers out of a text.
func (s *Servers) hide(text string) string {
	for _, secret := range s.secrets {
		text = strings.ReplaceAll(text, secret, "[hidden]")
	}
	return text
}

// clean makes a foreign text safe to show: without characters that cannot be seen, without the keys, and bounded, in this
// order. A key with such a character inside is whole again before it is looked for, and a cut leaves no half of one.
func (s *Servers) clean(text string, most int) string {
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, strings.ToValidUTF8(text, ""))
	return cut(s.hide(text), most)
}

// cut keeps at most most bytes of a text, and no half of a character.
func cut(text string, most int) string {
	if len(text) <= most {
		return text
	}
	for most > 0 && !utf8.RuneStart(text[most]) {
		most--
	}
	return text[:most] + "…"
}

// Close ends every server, and the programs with their children. Closing again changes nothing.
func (s *Servers) Close() {
	for _, c := range s.servers {
		c.close()
	}
	s.servers = nil
}

// digest is what the tools add to the registry of a catalogue.
func (s *Servers) digest(registry [32]byte) [32]byte {
	sum := sha256.New()
	sum.Write(registry[:])
	for _, d := range s.defs {
		fmt.Fprintf(sum, "%q %q %q\n", d.Name, d.Description, d.Schema)
	}
	return [32]byte(sum.Sum(nil))
}
