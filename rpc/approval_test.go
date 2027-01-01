package rpc

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/toolcall/schema"
)

func argsOf(t *testing.T, text string) *schema.Object {
	t.Helper()
	args, ok := objectOf([]byte(text))
	if !ok {
		t.Fatalf("%s is no object", text)
	}
	return args
}

var twoServers = []MCPServer{{Name: "github"}, {Name: "my-docs"}}

func TestToolsAsTheCallerKnowsThem(t *testing.T) {
	for _, c := range []struct{ name, args, server, short, kind string }{
		{"bash", `{}`, "builtin", "bash", kindCommand},
		{"powershell", `{}`, "builtin", "powershell", kindCommand},
		{"edit", `{}`, "builtin", "edit", kindFileWrite},
		{"write", `{}`, "builtin", "write", kindFileWrite},
		{"read", `{}`, "builtin", "read", kindOther},
		{"browser", `{"action":"navigate"}`, "builtin", "browser", kindNetwork},
		{"browser", `{"action":"text"}`, "builtin", "browser", kindOther},
		{"mcp__github__create_pull_request", `{}`, "github", "create_pull_request", kindMCP},
		{"mcp__github__bash", `{}`, "github", "bash", kindMCP},
		{"mcp__my_docs__search", `{}`, "my-docs", "search", kindMCP},
		{"mcp__nobody__search", `{}`, "(unknown)", "mcp__nobody__search", kindMCP},
	} {
		if got, want := describe(c.name, argsOf(t, c.args), twoServers), (tool{ToolName{c.server, c.short}, c.kind}); got != want {
			t.Errorf("%s is %v, want %v", c.name, got, want)
		}
	}
}

// A caller that names a server must not get the policy of a tool that nobody knows.
func TestNoServerHasTheNameOfTheUnknownOne(t *testing.T) {
	if serverForm.fits(noServer) {
		t.Errorf("a server can be called %s", noServer)
	}
}

// Which calls need an approval, and what the caller reads as the reason. The rule of the tool comes before that of its
// kind, and that before the default.
func TestWhichCallsNeedAnApproval(t *testing.T) {
	kinds := func(pairs ...string) map[string]Policy {
		out := map[string]Policy{}
		for i := 0; i < len(pairs); i += 2 {
			out[pairs[i]] = Policy(pairs[i+1])
		}
		return out
	}
	const (
		command  = "Not in your allow list"
		write    = "Write tool"
		network  = "Network access"
		everyone = "Every tool call needs approval"
		thisTool = "This tool needs approval"
	)
	split := Rules{Kinds: kinds(kindCommand, "always", kindFileWrite, "never")}
	all := Rules{Kinds: kinds(kindCommand, "always", kindFileWrite, "always", kindNetwork, "always", kindOther, "always")}
	browser := Rules{Kinds: kinds(kindNetwork, "never"), Tools: kinds("browser", "write_tools")}
	noOther := Rules{Default: Never, Kinds: kinds(kindOther, "always"), Tools: kinds("bash", "always")}
	for _, c := range []struct {
		rules Rules
		own   Policy
		tool  string
		args  string
		want  string
	}{
		{Rules{}, "", "bash", `{}`, command},
		{Rules{}, "", "write", `{}`, write},
		{Rules{}, "", "read", `{}`, ""},
		{Rules{}, "", "browser", `{"action":"evaluate"}`, network},
		{Rules{}, "", "mcp__github__x", `{}`, write},
		{Rules{Default: Never}, "", "bash", `{}`, ""},
		{Rules{Default: Always}, "", "read", `{}`, everyone},
		{split, "", "bash", `{}`, "Commands need approval"},
		{split, "", "write", `{}`, ""},
		{split, "", "edit", `{}`, ""},
		{split, "", "browser", `{"action":"navigate"}`, network},
		{split, "", "browser", `{"action":"text"}`, ""},
		{all, "", "edit", `{}`, "File writes need approval"},
		{all, "", "browser", `{"action":"navigate"}`, "Network access needs approval"},
		{all, "", "read", `{}`, thisTool},
		{Rules{Default: Never, Kinds: kinds(kindCommand, "always")}, "", "bash", `{}`, "Commands need approval"},
		{Rules{Default: Never, Kinds: kinds(kindCommand, "always")}, "", "write", `{}`, ""},
		{Rules{Kinds: kinds(kindFileWrite, "never"), Tools: kinds("edit", "always")}, "", "edit", `{}`, thisTool},
		{Rules{Kinds: kinds(kindFileWrite, "never"), Tools: kinds("edit", "always")}, "", "write", `{}`, ""},
		{Rules{Kinds: kinds(kindCommand, "always"), Tools: kinds("bash", "never")}, "", "bash", `{}`, ""},
		{browser, "", "browser", `{"action":"click"}`, network},
		{browser, "", "browser", `{"action":"screenshot"}`, ""},
		{Rules{Kinds: kinds(kindCommand, "never")}, "", "powershell", `{}`, ""},
		// The rules of the built-in tools never reach a tool of a server, also when it has their name.
		{noOther, "", "mcp__github__bash", `{}`, ""},
		{noOther, WriteTools, "mcp__github__bash", `{}`, write},
		{Rules{Kinds: kinds(kindCommand, "never")}, "", "mcp__github__bash", `{}`, write},
		{Rules{Default: Never}, Always, "mcp__github__x", `{}`, everyone},
		{Rules{Default: Always}, Never, "mcp__github__x", `{}`, ""},
	} {
		if got := whyAsk(describe(c.tool, argsOf(t, c.args), twoServers), c.rules, c.own); got != c.want {
			t.Errorf("%s %s with %v and %q: %q, want %q", c.tool, c.args, c.rules, c.own, got, c.want)
		}
	}
}

// What a person allows for good covers calls of the same sort and no others.
func TestAllowList(t *testing.T) {
	for _, c := range []struct {
		tool, allowed, pattern string
		same, other            []string
	}{
		{
			"bash", `{"command":"pnpm vitest run a.test.ts"}`, "pnpm vitest",
			[]string{`{"command":"pnpm vitest run b.test.ts"}`, `{"command":"pnpm vitest run 'b c.test.ts'"}`},
			[]string{`{"command":"pnpm install"}`, `{"command":"pnpm vitest <(touch P)"}`, `{}`},
		},
		{
			"powershell", `{"command":"pnpm vitest run a.test.ts"}`, "pnpm vitest",
			[]string{`{"command":"pnpm vitest run b.test.ts"}`},
			[]string{`{"command":"pnpm vitest (Start-Process calc)"}`, `{"command":"pnpm vitest $env:TOKEN"}`},
		},
		{
			"write", `{"path":"a.ts","content":"x"}`, "write:a.ts",
			[]string{`{"path":"a.ts","content":"y"}`}, []string{`{"path":"b.ts","content":"x"}`},
		},
		{
			"mcp__github__search", `{"q":"a"}`, "github/search", []string{`{"q":"b"}`}, nil,
		},
		{
			"browser", `{"action":"navigate","url":"https://Example.com/a"}`, "browser navigate example.com",
			[]string{`{"action":"navigate","url":"https://example.com/b"}`},
			[]string{`{"action":"navigate","url":"https://example.org/a"}`, `{"action":"click","selector":"a"}`},
		},
		{
			"browser", `{"action":"navigate","url":"no address"}`, "browser navigate ",
			nil, []string{`{"action":"navigate","url":"no address"}`, `{"action":"navigate","url":"file:///a"}`},
		},
	} {
		described := func(args string) (tool, *schema.Object) {
			o := argsOf(t, args)
			return describe(c.tool, o, twoServers), o
		}
		first, args := described(c.allowed)
		entry := allowed{first.Server, first.kind, pattern(first, args)}
		if entry.pattern != c.pattern {
			t.Errorf("the pattern is %q, want %q", entry.pattern, c.pattern)
		}
		for _, args := range c.same {
			if called, o := described(args); !entry.covers(called, o, "bash") {
				t.Errorf("%q does not cover %s", c.pattern, args)
			}
		}
		for _, args := range c.other {
			if called, o := described(args); entry.covers(called, o, "bash") {
				t.Errorf("%q covers %s", c.pattern, args)
			}
		}
	}
	mine, other := tool{ToolName{"github", "search"}, kindMCP}, tool{ToolName{"my-docs", "search"}, kindMCP}
	if args := argsOf(t, `{}`); (allowed{mine.Server, mine.kind, pattern(mine, args)}).covers(other, args, "bash") {
		t.Error("an approval for one server covers another")
	}
}

func TestSummaries(t *testing.T) {
	for _, c := range []struct{ tool, args, want string }{
		{"bash", `{"command":" make all "}`, "make all"},
		{"bash", `{}`, "bash"},
		{"write", `{"path":"a.ts"}`, "write a.ts"},
		{"mcp__github__merge", `{"n":1,"repo":"a/b","x":"y"}`, "github: merge a/b"},
		{"browser", `{"action":"type","selector":"#q","text":"hi","submit":true}`, "browser type #q: hi (Enter)"},
		{"bash", `{"command":"` + strings.Repeat("é", 500) + `"}`, strings.Repeat("é", 399) + "…"},
	} {
		args := argsOf(t, c.args)
		if got := summary(describe(c.tool, args, twoServers), args); got != c.want {
			t.Errorf("the summary of %s is %q, want %q", c.args, got, c.want)
		}
	}
}

func TestCommandsThatMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, command, shell string
		want                    bool
	}{
		{"git status", "git status --short", "bash", true},
		{"git status", "git stash", "bash", false},
		{"ls", "lsof -i", "bash", false},
		{"", "ls", "bash", false},
		{"npm test", "'npm' test --watch=false", "bash", true},
		{"npm test", `"npm test"`, "bash", false},
		{"npm test", "np? test", "bash", false},
		{"npm test", "npm test", "/usr/bin/zsh", true},
		{"npm test", "npm test", `C:\Program Files\Git\bin\bash.exe`, true},
		{"npm test", "npm test", "/opt/homebrew/bin/fish", false}, // it quotes in another way
		{"npm test", "npm test", "nu", false},
		{"echo", "echo hi", "powershell", true},
		{"echo", "echo (calc)", "powershell", false},
		{"npm test", "npm test -- --watch=false", "powershell", true},
		{"npm test", "npm test @args", "powershell", false},
		{"npm test", "npm test {calc}", "powershell", false},
		{"npm test", "npm test [Diagnostics.Process]::Start('calc')", "powershell", false},
		{"npm test", "npm test; calc", "powershell", false},
	} {
		if got := matchesCommand(c.pattern, c.command, c.shell); got != c.want {
			t.Errorf("%q and %q in %s: %v", c.pattern, c.command, c.shell, got)
		}
	}
	if got := commandPattern("  pnpm   vitest run x "); got != "pnpm vitest" {
		t.Errorf("the pattern is %q", got)
	}
}

func TestPlainWords(t *testing.T) {
	got, ok := plainWords(`  rg  -n 'rate limit' "a \"b\" \c" x\ y *.ts ''`)
	want := []word{{"rg", false}, {"-n", false}, {"rate limit", false}, {`a "b" \c`, false}, {"x y", false}, {"*.ts", true}, {"", false}}
	if !ok || !slices.Equal(got, want) {
		t.Errorf("the words are %v", got)
	}
}

// Each of these does something beyond the program that is named, or hides what it does.
func TestCommandsThatAreMoreThanWords(t *testing.T) {
	for _, rest := range []string{
		`${y:=$'a[\x24(touch P1)]'} ${x:=abc} ${x:y}`, `${a[y]}`, `${x@P}`, `$x`, `$HOME/.ssh/id_rsa`, `$'\x24(touch P)'`,
		`$"x"`, `$(touch P)`, "`touch P`", `$((a[1]))`, `$[1+1]`, `"$(touch P)"`, `"${x@P}"`, "\"`touch P`\"", `"$x"`,
		`<(touch P)`, `>(touch P)`, `<<< x`, `<<EOF`, `< /etc/passwd`, `x >> ~/.bashrc`, `x 2>/tmp/x`, `x &> /tmp/x`,
		`x & touch P`, `x && touch P`, `x || touch P`, `x; touch P`, `x | sh`, "x\ntouch P", "x\rtouch P", `(touch P)`, `{a,b}`,
		`a[1]`, `[ab]`, `!!`, `"!!"`, `# comment`, `'unclosed`, `"unclosed`, `trailing\`, "x\\\ny", "a\u202eb", "'a\u202eb'",
		"a\u200bb", "a\x00b", "a\x1bb", "\xff",
	} {
		if matchesCommand("echo", "echo "+rest, "bash") {
			t.Errorf("%q was taken for plain words", rest)
		}
	}
}

// TestNoAllowedCallAfterALimit: a call that needs no approval, and one of the allow list, runs before a limit and not
// after it, whichever limit it is.
func TestNoAllowedCallAfterALimit(t *testing.T) {
	for name, reach := range map[string]func(s *server){
		"cost": func(s *server) {
			s.conf.Limits.CostUSD, s.total.Cost.Total = 1, 2
			s.checkLimits(true)
		},
		"steps": func(s *server) {
			s.conf.Limits.Turns, s.turns = 3, 3
			s.checkLimits(true)
		},
		"time": func(s *server) { s.reach("max_duration_reached", "max duration reached", "1 ms") },
	} {
		s := &server{
			conf: &Configure{}, out: io.Discard, secrets: &secrets{}, questions: map[string]question{}, watched: map[string]watched{},
			allowList: []allowed{{builtin, kindCommand, "ls"}},
		}
		s.log = newLogger(About{}, s.secrets)
		paths, err := newPathPolicy(t.TempDir(), nil, "")
		if err != nil {
			t.Fatal(err)
		}
		s.paths = paths
		link := &Link{s: s}
		calls := []ToolCall{
			{ID: "1", Name: "read", Args: []byte(`{"path":"a"}`), Nested: true},
			{ID: "2", Name: "bash", Args: []byte(`{"command":"ls"}`)},
		}
		for _, call := range calls {
			if d := link.Check(context.Background(), call); d.Refused != "" {
				t.Fatalf("%s: before the limit %s is refused: %q", name, call.Name, d.Refused)
			}
		}
		s.mu.Lock()
		reach(s)
		s.mu.Unlock()
		for _, call := range calls {
			if d := link.Check(context.Background(), call); d.Refused != "Denied: the run was stopped" || d.Args != nil {
				t.Errorf("%s: after the limit %s has %q, %s", name, call.Name, d.Refused, d.Args)
			}
		}
	}
}
