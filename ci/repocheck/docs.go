package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"strings"
)

// decisionCode matches what a contract comment must name: a code of the decision record
// (FG29, RC116, S-047, T16, FP5, OP4 ...) or an RFC.
var decisionCode = regexp.MustCompile(
	`\b(?:(?:FG|AD|RC|GR|MT|NR|TL|BM|AS|WD|FP|OP|AP|[KWUTRDCEAN]|S-)[0-9]{1,3}|RFC [0-9]{4})\b`)

// checkDocs checks the comments of the contract files:
// every exported type names the decision it carries out, and every exported
// function, method, constant and variable has a comment.
func checkDocs(fsys fs.FS) ([]finding, error) {
	var out []finding
	err := goFiles(fsys, func(file string, src []byte) error {
		if !isContract(file) {
			return nil
		}
		found, err := docFindings(file, src)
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

// isContract reports whether a Go file is a contract file: the packages core and
// port, and the file api.go of every other package.
func isContract(file string) bool {
	if strings.HasSuffix(file, "_test.go") {
		return false
	}
	return under(file, "core") || under(file, "port") || path.Base(file) == "api.go"
}

// docFindings reports the exported declarations of one file whose comment is
// missing or names no decision.
func docFindings(file string, src []byte) ([]finding, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []finding
	add := func(pos token.Pos, format string, args ...any) {
		out = append(out, finding{Path: file, Line: fset.Position(pos).Line, Text: fmt.Sprintf(format, args...)})
	}
	for _, decl := range parsed.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if !decl.Name.IsExported() || !exportedReceiver(decl) {
				continue
			}
			if strings.TrimSpace(decl.Doc.Text()) == "" {
				add(decl.Pos(), "exported function %s has no comment", decl.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if !spec.Name.IsExported() {
						continue
					}
					doc := spec.Doc
					if doc == nil && len(decl.Specs) == 1 {
						doc = decl.Doc
					}
					text := strings.TrimSpace(doc.Text())
					switch {
					case text == "":
						add(spec.Pos(), "exported type %s has no comment", spec.Name.Name)
					case !decisionCode.MatchString(text):
						add(spec.Pos(), "the comment of type %s names no decision code", spec.Name.Name)
					}
				case *ast.ValueSpec:
					if spec.Doc != nil || spec.Comment != nil || decl.Doc != nil {
						continue
					}
					for _, name := range spec.Names {
						if name.IsExported() {
							add(name.Pos(), "exported %s %s has no comment", decl.Tok, name.Name)
						}
					}
				}
			}
		}
	}
	return out, nil
}

// exportedReceiver reports whether a function is part of the public interface: a
// plain function, or a method of an exported type.
func exportedReceiver(decl *ast.FuncDecl) bool {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return true
	}
	expr := decl.Recv.List[0].Type
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.IsExported()
		default:
			return true
		}
	}
}
