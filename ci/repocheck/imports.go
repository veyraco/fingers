package main

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"strconv"
	"strings"
)

const (
	// modulePath is the import path of the root module of this repository.
	modulePath = "github.com/veyraco/fingers"
	// ownerPath is the import path under which the repositories of the owner live.
	ownerPath = "github.com/veyraco"
	// dialectModule is the file of the nested request-family module.
	dialectModule = "dialect/go.mod"
)

// checkImports checks the dependency rule:
//
//   - nothing imports another repository of the owner: they are private, this one is not;
//   - core imports only the standard library;
//   - the dialect module has no requirement and imports only the standard library
//     and itself, so that another repository can import it alone (FP2);
//   - local/ is for the command line, and ee/ is wired in by a command; a program under bench/ may
//     import ee/saving, to compare runs with the saver and runs without it;
//   - the engine and its server know neither of them, nor sessions, nor managed RPC;
//   - no Go file uses cgo.
func checkImports(fsys fs.FS) ([]finding, error) {
	var out []finding
	err := goFiles(fsys, func(path string, src []byte) error {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: import path %s: %w", path, spec.Path.Value, err)
			}
			if text := importProblem(path, imp); text != "" {
				out = append(out, finding{Path: path, Line: fset.Position(spec.Pos()).Line, Text: text})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	more, err := dialectRequirements(fsys)
	if err != nil {
		return nil, err
	}
	return append(out, more...), nil
}

// importProblem says what is wrong with one import of one file; "" means nothing.
func importProblem(path, imp string) string {
	own := func(dir string) bool { return under(imp, modulePath+"/"+dir) }
	switch {
	case imp == "C":
		return "uses cgo: Go links no other language without a benchmark record in docs/notes/bench"
	case under(imp, ownerPath) && !under(imp, modulePath):
		return fmt.Sprintf("imports %s: this repository imports no other repository of its owner", imp)
	case under(path, "core") && !standardLibrary(imp) && imp != modulePath+"/core":
		return fmt.Sprintf("imports %s: core imports only the standard library", imp)
	case under(path, "dialect") && !standardLibrary(imp) && !own("dialect"):
		return fmt.Sprintf("imports %s: the dialect module imports only the standard library and itself", imp)
	case (under(path, "engine") || under(path, "server")) && (own("local") || own("rpc") || own("session") || own("ee")):
		return fmt.Sprintf("imports %s: engine and server import nothing of local, rpc, session and ee", imp)
	case own("local") && !under(path, "local") && !under(path, "cmd/fingers") && !under(path, "cmd/fingers-dev"):
		return fmt.Sprintf("imports %s: only cmd/fingers and cmd/fingers-dev import local", imp)
	case under(path, "bench") && own("ee/saving"):
		return ""
	case own("ee") && !under(path, "ee") && !under(path, "cmd"):
		return fmt.Sprintf("imports %s: only commands import ee", imp)
	}
	return ""
}

// standardLibrary reports whether an import path belongs to the standard library:
// the first element of such a path has no dot.
func standardLibrary(imp string) bool {
	first, _, _ := strings.Cut(imp, "/")
	return !strings.Contains(first, ".")
}

// dialectRequirements reports every require directive of the dialect module.
func dialectRequirements(fsys fs.FS) ([]finding, error) {
	src, err := fs.ReadFile(fsys, dialectModule)
	if errors.Is(err, fs.ErrNotExist) {
		return []finding{{Path: dialectModule, Text: "the dialect module is missing"}}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []finding
	for i, line := range strings.Split(string(src), "\n") {
		code, _, _ := strings.Cut(line, "//")
		fields := strings.Fields(code)
		if len(fields) > 0 && (fields[0] == "require" || strings.HasPrefix(fields[0], "require(")) {
			out = append(out, finding{
				Path: dialectModule,
				Line: i + 1,
				Text: "the dialect module has a requirement: it must have none",
			})
		}
	}
	return out, nil
}
