package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// partsTree builds a tree in which every pattern of the parts takes a package and the workflow runs every part.
func partsTree(more ...string) fstest.MapFS {
	var names []string
	fsys := tree(more...)
	for _, list := range append(slices.Clone(raceParts), racePart{"", notRaced}) {
		if list.name != "" {
			names = append(names, list.name)
		}
		for _, p := range list.patterns {
			dir, below := strings.CutSuffix(p, "/...")
			if below {
				dir += "/x" // a package of its own, which no exact pattern takes
			}
			fsys[dir+"/a.go"] = &fstest.MapFile{Data: []byte("package a\n")}
		}
	}
	if fsys[workflowFile] == nil {
		fsys[workflowFile] = &fstest.MapFile{Data: []byte("      matrix:\n        part: [" + strings.Join(names, ", ") + "]\n")}
	}
	return fsys
}

func TestPartsAcceptATreeWhereEveryPackageHasItsPlace(t *testing.T) {
	got, err := checkParts(partsTree("dialect/go.mod", "module d\n", "dialect/new/a.go", "package a\n"))
	wantFindings(t, got, err)
}

func TestPartsReportAPackageThatNoListNames(t *testing.T) {
	got, err := checkParts(partsTree("newthing/a_test.go", "package a\n", "cmd/new/main.go", "package main\n"))
	wantFindings(t, got, err, "cmd/new: in no part", "newthing: in no part")
}

// A list of packages that are not raced names each of them, so a new one below it is not left out unseen.
func TestPartsReportAPackageBelowOneThatIsNotRaced(t *testing.T) {
	var files, want []string
	for _, dir := range []string{"ee/new", "port/new", "prompt/new", "session/new", "stepclient/new"} {
		files = append(files, dir+"/a.go", "package a\n")
		want = append(want, dir+": in no part")
	}
	got, err := checkParts(partsTree(files...))
	wantFindings(t, got, err, want...)
}

func TestPartsReportAModuleNestedInTheTree(t *testing.T) {
	got, err := checkParts(partsTree("newthing/go.mod", "module n\n", "newthing/a.go", "package a\n"))
	wantFindings(t, got, err, "newthing/go.mod: a module of its own")
}

// The first of two equal patterns takes the package, and the packages that are not raced come first: a part
// copied into that list would not be raced any more.
func TestPartsReportAPatternWrittenTwice(t *testing.T) {
	fsys := partsTree()
	listed := notRaced
	t.Cleanup(func() { notRaced = listed })
	notRaced = append(slices.Clone(listed), "engine")
	got, err := checkParts(fsys)
	wantFindings(t, got, err, "engine is written twice")
}

func TestPartWithNoNamePrintsTheNamesOfTheParts(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if status := run([]string{"part"}, tree(), &stdout, &stderr); status != 0 {
		t.Fatalf("status = %d, want 0; stderr %q", status, stderr.String())
	}
	if want := "engine\nlifecycle\nengine-more\nrest\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestPartsReportAPatternThatNamesNoPackage(t *testing.T) {
	fsys := partsTree()
	delete(fsys, "rpc/x/a.go")
	got, err := checkParts(fsys)
	wantFindings(t, got, err, "rpc/... names no package")
}

func TestPartsReportAWorkflowThatRunsOtherParts(t *testing.T) {
	for _, workflow := range []string{"        part: [engine, lifecycle, rest]\n", "jobs: {}\n"} {
		got, err := checkParts(partsTree(workflowFile, workflow))
		wantFindings(t, got, err, "runs the parts")
	}
}

func TestEveryPackageIsRacedByTheClosestPattern(t *testing.T) {
	fsys := partsTree(
		"engine/new/a.go", "package a\n",
		"engine/lifecycle/new/a.go", "package a\n",
		"core/new/a.go", "package a\n",
	)
	want := map[string][]string{
		"engine":      {"./engine"},
		"lifecycle":   {"./engine/lifecycle/new", "./engine/lifecycle/x"},
		"engine-more": {"./engine/new", "./engine/x"},
	}
	for name, packages := range want {
		got, err := partPackages(fsys, name)
		if err != nil || !slices.Equal(got, packages) {
			t.Errorf("part %s = %q, %v; want %q", name, got, err, packages)
		}
	}
	rest, err := partPackages(fsys, "rest")
	if err != nil || !slices.Contains(rest, "./core/new") || slices.Contains(rest, "./cmd/fingers-dev") {
		t.Errorf("part rest = %q, %v; want ./core/new and not ./cmd/fingers-dev", rest, err)
	}
	if _, err := partPackages(fsys, "none"); err == nil {
		t.Error("a part that does not exist has no packages, and that is an error")
	}
}
