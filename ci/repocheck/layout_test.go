package main

import (
	"testing"
	"testing/fstest"
)

// layoutTree is a small tree that keeps every rule of the layout, with some files changed.
func layoutTree(changes ...string) fstest.MapFS {
	fsys := tree(
		"LICENSE", "the licence\n",
		"dialect/LICENSE", "the licence\n",
		"dialect/go.mod", "module github.com/veyraco/fingers/dialect\n\ngo 1.27.0\n",
		"go.mod", rootMod("v0.1.0"),
	)
	for path, file := range tree(changes...) {
		fsys[path] = file
	}
	return fsys
}

// rootMod is a go.mod of the root module that requires dialect at a version.
func rootMod(version string) string {
	return "module github.com/veyraco/fingers\n\nrequire (\n\texample.com/x v0.0.0\n\tgithub.com/veyraco/fingers/dialect " + version +
		"\n)\n"
}

func TestLayoutPassesACleanTree(t *testing.T) {
	got, err := checkLayout(layoutTree())
	wantFindings(t, got, err)
}

func TestLayoutRefusesABrokenTree(t *testing.T) {
	cases := []struct {
		name, path, content, want string
	}{
		{"changed licence of dialect", "dialect/LICENSE", "another licence\n", "dialect/LICENSE: is not a copy"},
		{"changed licence", "LICENSE", "another licence\n", "dialect/LICENSE: is not a copy"},
		{"require in dialect", "dialect/go.mod", "module m\n\nrequire example.com/x v1.0.0\n", "dialect/go.mod:3: has a require"},
		{"require block in dialect", "dialect/go.mod", "module m\n\nrequire(\n\texample.com/x v1.0.0\n)\n", "dialect/go.mod:3: has a require"},
		{"replace in dialect", "dialect/go.mod", "module m\n\nreplace example.com/x => ../x\n", "dialect/go.mod:3: has a replace"},
		{"root without a real version", "go.mod", rootMod("v0.0.0"), "go.mod:5: requires dialect at v0.0.0"},
		{"root, one line", "go.mod", "require \"github.com/veyraco/fingers/dialect\" v0.0.0 // why\n", "go.mod:1: requires dialect at v0.0.0"},
		{"replace of dialect in the root", "go.mod", rootMod("v0.1.0") + "\nreplace github.com/veyraco/fingers/dialect => ./dialect\n", "go.mod:8: has a replace"},
		{"replace of another module in the root", "go.mod", rootMod("v0.1.0") + "\nreplace example.com/x v0.0.0 => example.com/y v0.1.0\n", "go.mod:8: has a replace"},
		{"replace block in the root", "go.mod", rootMod("v0.1.0") + "\nreplace (\n\texample.com/x => ../x\n\texample.com/z => ../z\n)\n", "go.mod:8: has a replace"},
		{"root without dialect", "go.mod", "module github.com/veyraco/fingers\n", "go.mod: does not require github.com/veyraco/fingers/dialect"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := checkLayout(layoutTree(c.path, c.content))
			wantFindings(t, got, err, c.want)
		})
	}
}

func TestLayoutRefusesMissingFiles(t *testing.T) {
	cases := []struct {
		path string
		want []string
	}{
		{"LICENSE", []string{"LICENSE: missing", "dialect/LICENSE: is not a copy"}},
		{"dialect/LICENSE", []string{"dialect/LICENSE: is not a copy"}},
		{"dialect/go.mod", []string{"dialect/go.mod: missing"}},
		{"go.mod", []string{"go.mod: missing"}},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			fsys := layoutTree()
			delete(fsys, c.path)
			got, err := checkLayout(fsys)
			wantFindings(t, got, err, c.want...)
		})
	}
}
