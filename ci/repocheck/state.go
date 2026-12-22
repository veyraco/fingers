package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
)

// stateless lists the directories whose packages keep no state of their own: one process
// runs the work of many organizations, so every cache is a value somebody owns, with the
// organization in its key.
var stateless = []string{"engine", "prompt", "toolcall", "dialect", "journal", "shard", "runstate"}

// readOnlyMark is the directive that allows a package-level table nobody writes to. It
// stands in the comment of the variable, with the reason behind it:
//
//	//fingers:readonly the words of the format, in order
const readOnlyMark = "//fingers:readonly "

const stateRule = ": this package keeps no state of its own; give the value an owner, or mark a table nobody writes to with " + readOnlyMark + "<why>"

// checkState checks the rule on package-level state: no variable of a map, slice,
// pointer or sync type in the packages listed above. It reads the syntax only, so a
// variable that gets its value from a function call is not seen unless its type is
// written down. Test files are not checked.
func checkState(fsys fs.FS) ([]finding, error) {
	var out []finding
	err := goFiles(fsys, func(path string, src []byte) error {
		if strings.HasSuffix(path, "_test.go") || !isStateless(path) {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			vars, ok := decl.(*ast.GenDecl)
			if !ok || vars.Tok != token.VAR {
				continue
			}
			for _, spec := range vars.Specs {
				spec := spec.(*ast.ValueSpec)
				if marked(spec.Doc) || !vars.Lparen.IsValid() && marked(vars.Doc) {
					continue
				}
				for i, name := range spec.Names {
					kind := ""
					if spec.Type != nil {
						kind = mutableType(spec.Type)
					} else if i < len(spec.Values) {
						kind = mutableValue(spec.Values[i])
					}
					if kind != "" && name.Name != "_" {
						out = append(out, finding{
							Path: path,
							Line: fset.Position(name.Pos()).Line,
							Text: "package-level variable " + name.Name + " is a " + kind + stateRule,
						})
					}
				}
			}
		}
		return nil
	})
	return out, err
}

// isStateless reports whether a file belongs to a package without state.
func isStateless(path string) bool {
	for _, dir := range stateless {
		if under(path, dir) {
			return true
		}
	}
	return false
}

// marked reports whether a comment holds the directive with a reason.
func marked(doc *ast.CommentGroup) bool {
	if doc == nil {
		return false
	}
	for _, c := range doc.List {
		if reason, ok := strings.CutPrefix(c.Text, readOnlyMark); ok && strings.TrimSpace(reason) != "" {
			return true
		}
	}
	return false
}

// mutableType names the kind of a type that can hold state; "" means none.
func mutableType(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.ParenExpr:
		return mutableType(t.X)
	case *ast.MapType:
		return "map"
	case *ast.StarExpr:
		return "pointer"
	case *ast.ArrayType:
		if t.Len == nil {
			return "slice"
		}
		return mutableType(t.Elt)
	case *ast.IndexExpr: // atomic.Pointer[T]
		return mutableType(t.X)
	case *ast.SelectorExpr:
		if pkg, ok := t.X.(*ast.Ident); ok && (pkg.Name == "sync" || pkg.Name == "atomic") {
			return "sync value"
		}
	}
	return ""
}

// mutableValue names the kind of a value that can hold state; "" means none or not known.
func mutableValue(expr ast.Expr) string {
	switch v := expr.(type) {
	case *ast.ParenExpr:
		return mutableValue(v.X)
	case *ast.CompositeLit:
		return mutableType(v.Type)
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return "pointer"
		}
	case *ast.CallExpr:
		if fn, ok := v.Fun.(*ast.Ident); ok && len(v.Args) > 0 {
			switch fn.Name {
			case "make":
				return mutableType(v.Args[0])
			case "new":
				return "pointer"
			}
		}
		// A conversion such as []byte("x").
		return mutableType(v.Fun)
	}
	return ""
}
