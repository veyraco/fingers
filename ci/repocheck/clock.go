package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
)

// simulated lists the directories whose code runs under the simulator.
var simulated = []string{"engine", "shard", "toolcall", "prompt", "fake", "journal", "runstate/mem", "ee/saving"}

// clockFuncs are the functions of package time that read the clock or wait on it.
var clockFuncs = map[string]bool{
	"Now": true, "Sleep": true, "After": true, "NewTimer": true,
	"Since": true, "Until": true, "Tick": true, "NewTicker": true, "AfterFunc": true,
}

// clockRule ends every finding of the runtime rule.
const clockRule = ": simulated code takes time and concurrency only from core.Runtime"

// checkClock checks the runtime rule: code that runs under the
// simulator does not read the clock of package time, does not start a goroutine
// with a go statement, and does not use select or channels. Test files are not
// checked: a test drives the simulator from outside.
func checkClock(fsys fs.FS) ([]finding, error) {
	var out []finding
	err := goFiles(fsys, func(path string, src []byte) error {
		if !isSimulated(path) {
			return nil
		}
		found, err := clockFindings(path, src)
		if err != nil {
			return err
		}
		out = append(out, found...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// isSimulated reports whether a Go file is code that runs under the simulator.
func isSimulated(path string) bool {
	if strings.HasSuffix(path, "_test.go") {
		return false
	}
	for _, dir := range simulated {
		if under(path, dir) {
			return true
		}
	}
	return false
}

// clockFindings reports every use of the real clock, of a go statement, of select
// and of a channel in one file.
func clockFindings(path string, src []byte) ([]finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []finding
	add := func(pos token.Pos, what string) {
		out = append(out, finding{Path: path, Line: fset.Position(pos).Line, Text: what + clockRule})
	}

	// The name this file knows package time by.
	timeName := ""
	for _, spec := range file.Imports {
		if spec.Path.Value != `"time"` {
			continue
		}
		switch {
		case spec.Name == nil:
			timeName = "time"
		case spec.Name.Name == ".":
			add(spec.Pos(), "dot import of package time")
		case spec.Name.Name != "_":
			timeName = spec.Name.Name
		}
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt:
			add(n.Pos(), "go statement")
		case *ast.SelectStmt:
			add(n.Pos(), "select statement")
		case *ast.SendStmt:
			add(n.Arrow, "channel send")
		case *ast.UnaryExpr:
			if n.Op == token.ARROW {
				add(n.Pos(), "channel receive")
			}
		case *ast.ChanType:
			add(n.Pos(), "channel type")
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "close" && len(n.Args) == 1 {
				add(n.Pos(), "close of a channel")
			}
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && timeName != "" && id.Name == timeName && clockFuncs[n.Sel.Name] {
				add(n.Pos(), "time."+n.Sel.Name)
			}
		}
		return true
	})
	return out, nil
}
