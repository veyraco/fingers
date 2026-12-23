package rpc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/conformance/texts"
)

// disk is a new folder that stands for the root of the disk in the vectors: /workspace and /outside are in it.
type disk struct{ root string }

func newDisk(t *testing.T, tree map[string]any) disk {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := disk{root}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"/workspace", "/outside/state", "/outside/home"} {
		must(os.MkdirAll(d.real(dir), 0o700))
	}
	for name, content := range tree {
		path := filepath.Join(root, "workspace", name)
		if strings.HasPrefix(name, "/") {
			path = d.real(name)
		}
		must(os.MkdirAll(filepath.Dir(path), 0o700))
		switch content := content.(type) {
		case nil:
			must(os.MkdirAll(path, 0o700))
		case string:
			must(os.WriteFile(path, []byte(content), 0o600))
		case map[string]any:
			target := content["symlink"].(string)
			if strings.HasPrefix(target, "/") {
				target = d.real(target)
			}
			must(os.Symlink(target, path))
		default:
			t.Fatalf("the tree holds %v", content)
		}
	}
	return d
}

// inVector finds the absolute paths of a vector. The one in ../outside is not absolute.
var inVector = regexp.MustCompile(`(^|[^.\w])(/workspace|/outside)`)

// real puts a path of a vector, or the paths in a text of one, into the folder.
func (d disk) real(text string) string { return inVector.ReplaceAllString(text, "${1}"+d.root+"${2}") }

func readVectors(t *testing.T, name string, into any) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("../conformance/tools", name))
	if err == nil {
		err = json.Unmarshal(text, into)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestPathPolicy(t *testing.T) {
	var file struct {
		Vectors []struct {
			ID, About string
			Tree      map[string]any
			Policy    struct {
				Workspace string
				Protected []string
			}
			Tool   string
			Input  json.RawMessage
			Expect struct {
				Refusal     *string
				PolicyError string `json:"policy_error"`
			}
		}
	}
	readVectors(t, "policy.json", &file)
	if len(file.Vectors) == 0 {
		t.Fatal("there are no vectors")
	}
	for _, v := range file.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			d := newDisk(t, v.Tree)
			var protected []string
			for _, path := range v.Policy.Protected {
				protected = append(protected, d.real(path))
			}
			p, err := newPathPolicy(d.real(v.Policy.Workspace), protected, d.real("/outside/home"))
			if v.Expect.PolicyError != "" {
				if err == nil || err.Error() != d.real(v.Expect.PolicyError) {
					t.Errorf("the error is %v, want %s", err, d.real(v.Expect.PolicyError))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got, want string
			if name := p.check(v.Tool, argsOf(t, d.real(string(v.Input)))); name != "" {
				got = texts.Get(name)
			}
			if v.Expect.Refusal != nil {
				want = *v.Expect.Refusal
			}
			if got != want {
				t.Errorf("%s The refusal is %q, want %q", v.About, got, want)
			}
		})
	}
}

// The path that this package checks has to be the one that the tool opens, however the model writes it.
func TestPathsAreThoseOfTheTools(t *testing.T) {
	type result struct{ Result, Error string }
	var file struct {
		Vectors []struct {
			ID, Path, Cwd string
			Tree          map[string]any
			Expect        struct{ Tool, Read result }
		}
	}
	readVectors(t, "paths.json", &file)
	if len(file.Vectors) == 0 {
		t.Fatal("there are no vectors")
	}
	for _, v := range file.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			d := newDisk(t, v.Tree)
			cwd := "/workspace"
			if v.Cwd != "" {
				cwd = v.Cwd
				if err := os.MkdirAll(d.real(cwd), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			p, err := newPathPolicy(d.real(cwd), nil, d.real("/outside/home"))
			if err != nil {
				t.Fatal(err)
			}
			path, ok := p.resolve(d.real(v.Path))
			if v.Expect.Tool.Error != "" {
				if ok {
					t.Errorf("the path is %s, want an error", path)
				}
				return
			}
			if !ok || path != d.real(v.Expect.Tool.Result) {
				t.Errorf("the path is %q, want %q", path, d.real(v.Expect.Tool.Result))
			}
			if paths, ok := spellings(path); !ok || !slices.Contains(paths, d.real(v.Expect.Read.Result)) {
				t.Errorf("%q is not among %q", d.real(v.Expect.Read.Result), paths)
			}
		})
	}
}

func TestPathsThatHide(t *testing.T) {
	d := newDisk(t, map[string]any{
		"cafe\u0301.txt": map[string]any{"symlink": "/outside/a.ts"}, "/outside/a.ts": "",
		"\u1112\u1161\u11ab.txt": map[string]any{"symlink": "/outside/a.ts"},
	})
	p, err := newPathPolicy(d.real("/workspace"), []string{d.real("/outside/state")}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, want string }{
		{"caf\u00e9.txt", pathOutside},           // read opens the name with the letter and its mark
		{"\ud55c.txt", pathOutside},              // and the syllable with its three parts
		{"~/a.ts", pathInvalid},                  // nobody said what the home folder is
		{"file://localhost/a.ts", pathOutside},   // the localhost of an address is this machine
		{`file:///outside\..\a.ts`, pathInvalid}, // a slash for some readers
		{"file:///a%2fb", pathInvalid},
		{"file:///a%00b", pathInvalid},
		{"file:///a%zz", pathInvalid},
		{"a\rb", pathInvalid},
	} {
		raw, err := encode(object{"path": c.path})
		if err != nil {
			t.Fatal(err)
		}
		if got := p.check("read", argsOf(t, string(raw))); got != c.want {
			t.Errorf("%q gives %q, want %q", c.path, got, c.want)
		}
	}
}

// Nobody is asked about a call that cannot run: a tool makes no file at the end of a link to nothing.
func TestLinksToNothing(t *testing.T) {
	d := newDisk(t, map[string]any{
		"file": map[string]any{"symlink": "none.ts"}, "folder": map[string]any{"symlink": "none"},
		"good": map[string]any{"symlink": "there"}, "there/a.ts": "",
	})
	p, err := newPathPolicy(d.real("/workspace"), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tool, path, want string }{
		{"write", "file", pathUnresolved}, {"edit", "file", pathUnresolved},
		{"write", "folder/new/a.ts", pathUnresolved},
		{"write", "good/new/a.ts", ""}, {"edit", "good/a.ts", ""}, {"write", "new/a.ts", ""},
		{"read", "file", ""}, // it finds no file, and says so
	} {
		if got := p.check(c.tool, argsOf(t, `{"path":"`+c.path+`"}`)); got != c.want {
			t.Errorf("%s of %s gives %q, want %q", c.tool, c.path, got, c.want)
		}
	}
}

// A name with many readings is refused, because looking at all of them could take forever.
func TestTooManySpellings(t *testing.T) {
	tree := map[string]any{}
	for i := range maxSpellings + 1 {
		tree["e"+strings.Repeat("\u0301", i)+".txt"] = ""
	}
	d := newDisk(t, tree)
	p, err := newPathPolicy(d.real("/workspace"), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.check("read", argsOf(t, `{"path":"é.txt"}`)); got != pathUnresolved {
		t.Errorf("the refusal is %q", got)
	}
}
