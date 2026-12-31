package main

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

// The race pass is cut into parts, each a job of its own with a machine of its own (.github/workflows/ci.yml).
// The cut follows the numbers that ci/measure prints at the end of every part: an engine package takes several
// GiB under the race detector, and the largest ones together do not fit the memory of one machine.
//
// A pattern is a package directory ("engine"), or a directory with everything below it ("engine/..."). Each
// package of the root module belongs to the one list whose pattern names it most closely, so a package added
// below a directory that is listed with everything below it is taken without a change here, and one added
// anywhere else is reported: nothing is left out without a word. The module dialect has no place in the race
// pass; any other module nested in the tree is reported, because its packages would be in no part.

// workflowFile runs the parts.
const workflowFile = ".github/workflows/ci.yml"

// dialectModule is the one module below the root that the race pass leaves alone.
const dialectModule = "dialect/go.mod"

// racePart is one job of the race pass.
type racePart struct {
	name     string
	patterns []string
}

// raceParts are the parts of the race pass: the packages whose safety rests on ordering.
var raceParts = []racePart{
	{"engine", []string{"engine"}},
	{"lifecycle", []string{"engine/lifecycle/..."}},
	{"engine-more", []string{"engine/..."}},
	{"rest", []string{
		"cmd/fingers/...", "conformance/kits/...", "core/...", "fake/...", "journal/...", "local/...", "rpc/...",
		"runstate/...", "server/...", "shard/...", "sim/...", "toolcall/...",
	}},
}

// notRaced are the packages that the race pass leaves to the plain pass. Only the trees of benchmarks, of CI, of
// generated code and of tools are taken whole; every other package is named.
var notRaced = []string{
	"bench/...", "ci/...", "cmd/fingers-dev", "cmd/fingers-sim", "conformance", "conformance/texts", "ee/saving",
	"gen/...", "port", "prompt", "session", "stepclient", "tools/...",
}

// partMatrix finds the line of the workflow that names the parts it runs.
var partMatrix = regexp.MustCompile(`(?m)^\s*part: \[(.*)\]\s*$`)

// packageDirs returns the directories of the root module that hold Go files, in order.
func packageDirs(fsys fs.FS) ([]string, error) {
	seen := map[string]bool{}
	err := goFiles(fsys, func(file string, _ []byte) error {
		dir := path.Dir(file)
		for d := dir; d != "."; d = path.Dir(d) {
			if _, err := fs.Stat(fsys, path.Join(d, rootModule)); err == nil {
				return nil // a package of a nested module
			}
		}
		seen[dir] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(seen))
	for dir := range seen {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	return dirs, nil
}

// nestedModules returns the go.mod files below the root of the tree, in order.
func nestedModules(fsys fs.FS) ([]string, error) {
	var out []string
	err := fs.WalkDir(fsys, ".", func(file string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && file != "." && skippedDir(d.Name()):
			return fs.SkipDir
		case !d.IsDir() && d.Name() == rootModule && file != rootModule:
			out = append(out, file)
		}
		return nil
	})
	return out, err
}

// closeness reports how closely a pattern names a directory: 0 when it does not, and more for a longer
// directory, or for the directory itself rather than everything below it.
func closeness(pattern, dir string) int {
	base, below := strings.CutSuffix(pattern, "/...")
	switch {
	case !below && dir == base:
		return 2*len(base) + 1
	case below && under(dir, base):
		return 2 * len(base)
	}
	return 0
}

// assignment is where the packages of a tree belong: the name of a part, or "" for the packages that are not
// raced. A package that no list names is in unlisted, and used holds the patterns that took a package.
type assignment struct {
	of       map[string]string
	unlisted []string
	used     map[string]bool
}

func assign(dirs []string) assignment {
	a := assignment{of: map[string]string{}, used: map[string]bool{}}
	lists := append([]racePart{{"", notRaced}}, raceParts...)
	for _, dir := range dirs {
		best, part, pattern := 0, "", ""
		for _, list := range lists {
			for _, p := range list.patterns {
				if c := closeness(p, dir); c > best {
					best, part, pattern = c, list.name, p
				}
			}
		}
		if best == 0 {
			a.unlisted = append(a.unlisted, dir)
			continue
		}
		a.of[dir] = part
		a.used[pattern] = true
	}
	return a
}

// checkParts compares the parts of the race pass with the packages of the tree and with the workflow:
//
//   - every package is raced by one part, or is listed as not raced;
//   - no module but dialect is nested in the tree;
//   - no pattern is written twice, and every pattern takes a package, so that a moved package is noticed;
//   - the workflow runs exactly these parts.
func checkParts(fsys fs.FS) ([]finding, error) {
	dirs, err := packageDirs(fsys)
	if err != nil {
		return nil, err
	}
	a := assign(dirs)
	var out []finding
	for _, dir := range a.unlisted {
		out = append(out, finding{Path: dir, Text: "in no part of the race pass and not listed as not raced (ci/repocheck/parts.go)"})
	}

	modules, err := nestedModules(fsys)
	if err != nil {
		return nil, err
	}
	for _, file := range modules {
		if file != dialectModule {
			out = append(out, finding{Path: file, Text: "a module of its own, whose packages no part of the race pass takes (ci/repocheck/parts.go)"})
		}
	}

	written := map[string]bool{}
	lists := append(slices.Clone(raceParts), racePart{"", notRaced})
	for _, list := range lists {
		for _, p := range list.patterns {
			switch {
			case written[p]:
				out = append(out, finding{Path: "ci/repocheck/parts.go", Text: "the pattern " + p + " is written twice"})
			case !a.used[p]:
				out = append(out, finding{Path: "ci/repocheck/parts.go", Text: "the pattern " + p + " names no package"})
			}
			written[p] = true
		}
	}

	workflow, err := fs.ReadFile(fsys, workflowFile)
	if err != nil {
		return nil, err
	}
	var run []string
	if m := partMatrix.FindSubmatch(workflow); m != nil {
		for _, name := range strings.Split(string(m[1]), ",") {
			run = append(run, strings.TrimSpace(name))
		}
	}
	if names := partNames(); !slices.Equal(run, names) {
		out = append(out, finding{Path: workflowFile, Text: fmt.Sprintf("runs the parts %q, and ci/repocheck/parts.go has %q", run, names)})
	}
	return out, nil
}

// partNames returns the names of the parts, in order.
func partNames() []string {
	names := make([]string, 0, len(raceParts))
	for _, part := range raceParts {
		names = append(names, part.name)
	}
	return names
}

// partPackages returns the arguments of "go test" for one part.
func partPackages(fsys fs.FS, name string) ([]string, error) {
	dirs, err := packageDirs(fsys)
	if err != nil {
		return nil, err
	}
	a := assign(dirs)
	var out []string
	for _, dir := range dirs {
		if part, ok := a.of[dir]; ok && part == name && name != "" {
			out = append(out, "./"+dir)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no package is in a part named %q", name)
	}
	return out, nil
}
