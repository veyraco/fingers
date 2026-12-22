package main

import (
	"bytes"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// tree builds a file tree from pairs of path and content.
func tree(files ...string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for i := 0; i+1 < len(files); i += 2 {
		fsys[files[i]] = &fstest.MapFile{Data: []byte(files[i+1])}
	}
	return fsys
}

// texts renders findings one per line, for comparison and for failure messages.
func texts(findings []finding) string {
	var b strings.Builder
	for _, f := range findings {
		b.WriteString(f.String())
		b.WriteByte('\n')
	}
	return b.String()
}

// wantFindings fails unless the findings are exactly one per wanted fragment, in
// order, each holding its fragment.
func wantFindings(t *testing.T, got []finding, err error, want ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("check failed: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("got %d findings, want %d:\n%s", len(got), len(want), texts(got))
	}
	for i, fragment := range want {
		if !strings.Contains(got[i].String(), fragment) {
			t.Errorf("finding %d = %q, want it to hold %q", i, got[i].String(), fragment)
		}
	}
}

func TestRunReportsFindingsWithStatusOne(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", "module github.com/veyraco/fingers/dialect\n",
		"core/a.go", "package core\n\nimport \"example.com/x\"\n\nvar _ = x.A\n",
	)
	var stdout, stderr bytes.Buffer
	if status := run([]string{"imports"}, fsys, &stdout, &stderr); status != 1 {
		t.Fatalf("status = %d, want 1", status)
	}
	if !strings.Contains(stdout.String(), "core/a.go:3: imports example.com/x") {
		t.Errorf("stdout = %q, want the place and the import", stdout.String())
	}
}

func TestRunPassesACleanTree(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", "module github.com/veyraco/fingers/dialect\n",
		"core/a.go", "package core\n\nimport \"time\"\n\nvar _ = time.Second\n",
	)
	var stdout, stderr bytes.Buffer
	if status := run([]string{"imports"}, fsys, &stdout, &stderr); status != 0 {
		t.Fatalf("status = %d, want 0; stdout %q, stderr %q", status, stdout.String(), stderr.String())
	}
}

func TestRunRefusesAnUnknownCommand(t *testing.T) {
	for _, args := range [][]string{nil, {"everything"}, {"imports", "docs"}} {
		var stdout, stderr bytes.Buffer
		if status := run(args, tree(), &stdout, &stderr); status != 2 {
			t.Errorf("run(%q) = %d, want 2", args, status)
		}
		if !strings.Contains(stderr.String(), "usage: repocheck <clock|docs|imports|layout|state>") {
			t.Errorf("run(%q) printed %q, want the usage line", args, stderr.String())
		}
	}
}

func TestRunReportsABrokenFileWithStatusTwo(t *testing.T) {
	fsys := tree(
		"dialect/go.mod", "module github.com/veyraco/fingers/dialect\n",
		"core/a.go", "package core\n\nimport (\n",
	)
	var stdout, stderr bytes.Buffer
	if status := run([]string{"imports"}, fsys, &stdout, &stderr); status != 2 {
		t.Fatalf("status = %d, want 2", status)
	}
}

func TestGoFilesSkipsWhatIsNotSource(t *testing.T) {
	fsys := tree(
		"a.go", "package a\n",
		"b/b.go", "package b\n",
		"b/notes.md", "text\n",
		".tools/x/x.go", "package x\n",
		".git/hooks/h.go", "package h\n",
		"b/testdata/t.go", "package t\n",
		"web/node_modules/m/m.go", "package m\n",
		"bench/target/t.go", "package t\n",
		"legacy/x.go", "package x\n",
	)
	var got []string
	err := goFiles(fsys, func(path string, _ []byte) error {
		got = append(got, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "a.go b/b.go" {
		t.Errorf("visited %q, want a.go and b/b.go", got)
	}
}

func TestUnder(t *testing.T) {
	cases := []struct {
		path, dir string
		want      bool
	}{
		{"core", "core", true},
		{"core/ids.go", "core", true},
		{"corex/ids.go", "core", false},
		{"x/core/ids.go", "core", false},
		{"github.com/veyraco/fingers/core", "github.com/veyraco/fingers", true},
		{"example.com/tools-more/x", "example.com/tools", false},
	}
	for _, c := range cases {
		if got := under(c.path, c.dir); got != c.want {
			t.Errorf("under(%q, %q) = %v, want %v", c.path, c.dir, got, c.want)
		}
	}
}

// repository is the tree of this repository, as the lint job sees it.
func repository(t *testing.T) fs.FS {
	t.Helper()
	if _, err := os.Stat("../../core"); err != nil {
		t.Fatalf("the test must run in ci/repocheck of the repository: %v", err)
	}
	return os.DirFS("../..")
}

// Every rule passes on the tree the test runs in.
func TestTheRepositoryKeepsItsRules(t *testing.T) {
	for name, check := range checks {
		findings, err := check(repository(t))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(findings) != 0 {
			t.Errorf("%s:\n%s", name, texts(findings))
		}
	}
}
