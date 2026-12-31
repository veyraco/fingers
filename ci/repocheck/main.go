// Command repocheck checks the rules of this repository that a compiler does not
// check (CONTRIBUTING.md). The lint job runs it from the root of the repository:
//
//	go run ./ci/repocheck imports   the dependency rule
//	go run ./ci/repocheck clock     the runtime rule
//	go run ./ci/repocheck state     the rule on package-level state
//	go run ./ci/repocheck docs      the comments of the contract files
//	go run ./ci/repocheck layout    what the archives of the Go modules hold
//	go run ./ci/repocheck parts     the parts of the race pass take every package
//	go run ./ci/repocheck part          prints the names of the parts (ci/test.sh)
//	go run ./ci/repocheck part <name>   prints the packages of one part (ci/test.sh)
//
// It reads source files only: nothing is compiled, and no tool besides the Go
// standard library is needed. Each check prints one line per broken rule and ends
// with status 1 when it found any; status 2 means the check itself could not run.
package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
)

// finding is one broken rule at one place.
type finding struct {
	Path string // file, relative to the root of the repository
	Line int    // 0 when the finding is about the whole file
	Text string
}

func (f finding) String() string {
	if f.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", f.Path, f.Line, f.Text)
	}
	return fmt.Sprintf("%s: %s", f.Path, f.Text)
}

// checks maps a command to its check.
var checks = map[string]func(fsys fs.FS) ([]finding, error){
	"imports": checkImports,
	"clock":   checkClock,
	"docs":    checkDocs,
	"layout":  checkLayout,
	"parts":   checkParts,
	"state":   checkState,
}

func main() {
	os.Exit(run(os.Args[1:], os.DirFS("."), os.Stdout, os.Stderr))
}

// run runs one check on a tree and returns the exit status.
func run(args []string, fsys fs.FS, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "part" {
		for _, name := range partNames() {
			fmt.Fprintln(stdout, name)
		}
		return 0
	}
	if len(args) == 2 && args[0] == "part" {
		packages, err := partPackages(fsys, args[1])
		if err != nil {
			fmt.Fprintf(stderr, "repocheck part: %v\n", err)
			return 2
		}
		for _, p := range packages {
			fmt.Fprintln(stdout, p)
		}
		return 0
	}
	if len(args) != 1 || checks[args[0]] == nil {
		names := make([]string, 0, len(checks))
		for name := range checks {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintf(stderr, "usage: repocheck <%s>\n", strings.Join(names, "|"))
		return 2
	}
	findings, err := checks[args[0]](fsys)
	if err != nil {
		fmt.Fprintf(stderr, "repocheck %s: %v\n", args[0], err)
		return 2
	}
	for _, f := range findings {
		fmt.Fprintln(stdout, f.String())
	}
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "repocheck %s: %d broken\n", args[0], len(findings))
		return 1
	}
	fmt.Fprintf(stdout, "repocheck %s: ok\n", args[0])
	return 0
}

// goFiles calls visit for every Go file of the tree, in the order of the paths.
func goFiles(fsys fs.FS, visit func(path string, src []byte) error) error {
	return fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && skippedDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		src, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		return visit(path, src)
	})
}

// skippedDir reports whether a directory holds no source of this repository.
func skippedDir(name string) bool {
	switch name {
	case ".git", ".tools", ".ci-out", "node_modules", "target", "testdata":
		return true
	}
	return false
}

// under reports whether a slash-separated path is dir or lies below it.
func under(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+"/")
}
