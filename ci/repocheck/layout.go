package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

const (
	// legacyDir is the frozen tree. It leaves the repository when nothing needs it any more.
	legacyDir = "legacy"
	// legacyModule is the file that keeps the frozen tree out of every archive of the root module.
	legacyModule = legacyDir + "/go.mod"
	// rootModule is the file of the root module.
	rootModule = "go.mod"
	// licence and dialectLicence are the same text: every published archive carries it.
	licence        = "LICENSE"
	dialectLicence = "dialect/LICENSE"
	// dialectPath is the import path of the nested request-family module.
	dialectPath = modulePath + "/dialect"
	// noVersion is a version that no tag can ever stand for.
	noVersion = "v0.0.0"
)

// legacyModuleText is the whole content of legacyModule. The file has no module line, and that is the point: with
// any module path in it, the folder could be fetched as a module of its own.
const legacyModuleText = `// This file is not a module: it has no module line, on purpose.
// A folder that holds a go.mod is left out of every archive of the module above it, so no
// version of the root module holds anything below legacy/. Without a module path the folder
// cannot be fetched as a module either. Removed together with legacy/.

go 1.27.0
`

// checkLayout checks what the archives of the two Go modules hold (GR600, GR601, GR602). An archive that somebody
// fetched can never be recalled, so these rules hold on every commit:
//
//   - legacy/ exists only together with legacy/go.mod, which is a regular file with exactly the text above. The file
//     is compared as a whole, because the go command trims a line before it looks for the word module: a search for
//     lines that begin with it would miss an indented one;
//   - no other file below legacy/ is named go.mod, in any letter case: it could make its folder a module;
//   - dialect/LICENSE is a copy of LICENSE;
//   - dialect/go.mod has no require and no replace;
//   - the root module requires dialect at a version that can exist.
func checkLayout(fsys fs.FS) ([]finding, error) {
	var out []finding
	for _, check := range []func(fs.FS) ([]finding, error){legacyLayout, dialectLayout, rootLayout} {
		found, err := check(fsys)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

// legacyLayout checks the frozen tree. A repository without one passes.
func legacyLayout(fsys fs.FS) ([]finding, error) {
	if _, err := fs.Stat(fsys, legacyDir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []finding
	text, ok, err := regularFile(fsys, legacyModule)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		out = append(out, finding{Path: legacyModule, Text: "missing, or not a regular file: without it every archive of the root module holds the frozen tree"})
	case string(text) != legacyModuleText:
		out = append(out, finding{Path: legacyModule, Text: "differs from the text in ci/repocheck/layout.go: it must equal it byte for byte"})
	}
	err = fs.WalkDir(fsys, legacyDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && path != legacyModule && strings.EqualFold(d.Name(), "go.mod") {
			out = append(out, finding{Path: path, Text: "a second go.mod below legacy/: it could make its folder a module that anybody can fetch"})
		}
		return nil
	})
	return out, err
}

// dialectLayout checks the module dialect.
func dialectLayout(fsys fs.FS) ([]finding, error) {
	var out []finding
	want, ok, err := regularFile(fsys, licence)
	if err != nil {
		return nil, err
	}
	if !ok {
		out = append(out, finding{Path: licence, Text: "missing, or not a regular file"})
	}
	got, ok, err := regularFile(fsys, dialectLicence)
	if err != nil {
		return nil, err
	}
	if !ok || !bytes.Equal(got, want) {
		out = append(out, finding{Path: dialectLicence, Text: "is not a copy of LICENSE, byte for byte"})
	}

	mod, ok, err := regularFile(fsys, dialectModule)
	if err != nil {
		return nil, err
	}
	if !ok {
		out = append(out, finding{Path: dialectModule, Text: "missing, or not a regular file"})
	}
	for _, d := range directives(mod) {
		if !d.inBlock && (d.verb == "require" || d.verb == "replace") {
			out = append(out, finding{Path: dialectModule, Line: d.line, Text: "has a " + d.verb + ": the dialect module must have none"})
		}
	}
	return out, nil
}

// rootLayout checks the requirement of the root module on dialect. Its replace directive makes the engine build
// against the folder beside it whatever the version is, so no build notices a wrong one.
func rootLayout(fsys fs.FS) ([]finding, error) {
	mod, ok, err := regularFile(fsys, rootModule)
	if err != nil {
		return nil, err
	}
	if !ok {
		return []finding{{Path: rootModule, Text: "missing, or not a regular file"}}, nil
	}
	var out []finding
	required := false
	for _, d := range directives(mod) {
		if d.verb != "require" || len(d.args) < 2 || d.args[0] != dialectPath {
			continue
		}
		required = true
		if d.args[1] == noVersion {
			out = append(out, finding{Path: rootModule, Line: d.line, Text: fmt.Sprintf(
				"requires dialect at %s, which cannot exist: name its newest tag", noVersion)})
		}
	}
	if !required {
		out = append(out, finding{Path: rootModule, Text: "does not require " + dialectPath})
	}
	return out, nil
}

// regularFile returns the content of a file; ok is false when there is no regular file of that name. A symbolic link
// is not one: the go command does not follow links when it makes an archive.
func regularFile(fsys fs.FS, name string) (data []byte, ok bool, err error) {
	info, err := fs.Lstat(fsys, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}
	data, err = fs.ReadFile(fsys, name)
	return data, err == nil, err
}

// directive is one line of a go.mod file: "verb args...", or "args..." inside a block that a verb opened.
type directive struct {
	line    int
	verb    string
	args    []string // without quotes
	inBlock bool     // the line is an entry of a block; the line that opened the block is a directive too
}

// directives reads the lines of a go.mod file. It knows only the form of the file, not its meaning.
func directives(src []byte) []directive {
	var out []directive
	spaced := strings.NewReplacer("(", " ( ", ")", " ) ")
	block := ""
	for i, line := range strings.Split(string(src), "\n") {
		code, _, _ := strings.Cut(line, "//")
		fields := strings.Fields(spaced.Replace(code))
		for j := range fields {
			fields[j] = strings.Trim(fields[j], "\"`")
		}
		switch {
		case len(fields) == 0:
		case block != "" && fields[0] == ")":
			block = ""
		case block != "":
			out = append(out, directive{line: i + 1, verb: block, args: fields, inBlock: true})
		default:
			out = append(out, directive{line: i + 1, verb: fields[0], args: fields[1:]})
			if fields[len(fields)-1] == "(" {
				block = fields[0]
			}
		}
	}
	return out
}
