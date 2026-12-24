package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strconv"
	"strings"
)

// simulated lists the directories whose code runs under the simulator.
var simulated = []string{"engine", "shard", "toolcall", "prompt", "fake", "journal", "runstate/mem", "ee/saving",
	"conformance/kits", "server"}

// clockFuncs are the functions of the standard library that read the clock or wait on it, by package. Those of
// package context start a timer of the real clock (GR612).
var clockFuncs = map[string]map[string]bool{
	"time": {
		"Now": true, "Sleep": true, "After": true, "NewTimer": true,
		"Since": true, "Until": true, "Tick": true, "NewTicker": true, "AfterFunc": true,
	},
	"context": {
		"WithTimeout": true, "WithDeadline": true, "WithTimeoutCause": true, "WithDeadlineCause": true,
	},
}

// clockRule ends every finding of the runtime rule.
const clockRule = ": simulated code takes time and concurrency only from core.Runtime"

// checkClock checks the runtime rule: code that runs under the
// simulator does not read the clock of package time, sets no time limit with
// package context, does not start a goroutine with a go statement, and does not
// use select or channels. Test files are not checked: a test drives the simulator
// from outside.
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

	// The packages of clockFuncs, by the name this file knows them by.
	clocks := map[string]string{}
	for _, spec := range file.Imports {
		pkg, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		switch {
		case clockFuncs[pkg] == nil:
		case spec.Name == nil:
			clocks[pkg] = pkg
		case spec.Name.Name == ".":
			add(spec.Pos(), "dot import of package "+pkg)
		case spec.Name.Name != "_":
			clocks[spec.Name.Name] = pkg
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
			if id, ok := n.X.(*ast.Ident); ok {
				if pkg := clocks[id.Name]; clockFuncs[pkg][n.Sel.Name] {
					add(n.Pos(), pkg+"."+n.Sel.Name)
				}
			}
		}
		return true
	})
	return out, nil
}
