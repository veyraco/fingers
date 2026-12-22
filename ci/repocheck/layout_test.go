package main

import (
	"io/fs"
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
		"legacy/go.mod", legacyModuleText,
		"legacy/ts/package.json", "{}\n",
	)
	for path, file := range tree(changes...) {
		fsys[path] = file
	}
	return fsys
}

// rootMod is a go.mod of the root module that requires dialect at a version.
func rootMod(version string) string {
	return "module github.com/veyraco/fingers\n\nrequire (\n\texample.com/x v0.0.0\n\tgithub.com/veyraco/fingers/dialect " + version +
		"\n)\n\nreplace github.com/veyraco/fingers/dialect => ./dialect\n"
}

func TestLayoutPassesACleanTree(t *testing.T) {
	got, err := checkLayout(layoutTree())
	wantFindings(t, got, err)
}

// The rule must not stand in the way when the frozen tree is removed.
func TestLayoutPassesWithoutTheFrozenTree(t *testing.T) {
	fsys := layoutTree()
	delete(fsys, "legacy/go.mod")
	delete(fsys, "legacy/ts/package.json")
	got, err := checkLayout(fsys)
	wantFindings(t, got, err)
}

func TestLayoutRefusesAFrozenTreeWithoutItsFile(t *testing.T) {
	fsys := layoutTree()
	delete(fsys, "legacy/go.mod")
	got, err := checkLayout(fsys)
	wantFindings(t, got, err, "legacy/go.mod: missing")

	// The go command leaves a folder out only for a regular file.
	fsys = layoutTree("legacy/text", legacyModuleText)
	fsys["legacy/go.mod"] = &fstest.MapFile{Data: []byte("text"), Mode: fs.ModeSymlink}
	got, err = checkLayout(fsys)
	wantFindings(t, got, err, "legacy/go.mod: missing, or not a regular file")
}

func TestLayoutRefusesABrokenTree(t *testing.T) {
	const differs = "legacy/go.mod: differs from the text"
	cases := []struct {
		name, path, content, want string
	}{
		{"module line", "legacy/go.mod", legacyModuleText + "module example.com/legacy\n", differs},
		{"indented module line", "legacy/go.mod", legacyModuleText + " \tmodule example.com/legacy\n", differs},
		{"another comment", "legacy/go.mod", "// A note.\n" + legacyModuleText, differs},
		{"no final line feed", "legacy/go.mod", legacyModuleText[:len(legacyModuleText)-1], differs},
		{"second go.mod", "legacy/ts/go.mod", "module example.com/ts\n", "legacy/ts/go.mod: a second go.mod"},
		{"second go.mod with the right text", "legacy/ts/a/go.mod", legacyModuleText, "legacy/ts/a/go.mod: a second go.mod"},
		{"second go.mod in capitals", "legacy/ts/GO.MOD", "", "legacy/ts/GO.MOD: a second go.mod"},
		{"changed licence of dialect", "dialect/LICENSE", "another licence\n", "dialect/LICENSE: is not a copy"},
		{"changed licence", "LICENSE", "another licence\n", "dialect/LICENSE: is not a copy"},
		{"require in dialect", "dialect/go.mod", "module m\n\nrequire example.com/x v1.0.0\n", "dialect/go.mod:3: has a require"},
		{"require block in dialect", "dialect/go.mod", "module m\n\nrequire(\n\texample.com/x v1.0.0\n)\n", "dialect/go.mod:3: has a require"},
		{"replace in dialect", "dialect/go.mod", "module m\n\nreplace example.com/x => ../x\n", "dialect/go.mod:3: has a replace"},
		{"root without a real version", "go.mod", rootMod("v0.0.0"), "go.mod:5: requires dialect at v0.0.0"},
		{"root, one line", "go.mod", "require \"github.com/veyraco/fingers/dialect\" v0.0.0 // why\n", "go.mod:1: requires dialect at v0.0.0"},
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
