package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

const (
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

// checkLayout checks what the archives of the two Go modules hold (GR600, GR602). An archive that somebody
// fetched can never be recalled, so these rules hold on every commit:
//
//   - dialect/LICENSE is a copy of LICENSE;
//   - dialect/go.mod has no require and no replace;
//   - the root module requires dialect at a version that can exist, and has no replace.
func checkLayout(fsys fs.FS) ([]finding, error) {
	var out []finding
	for _, check := range []func(fs.FS) ([]finding, error){dialectLayout, rootLayout} {
		found, err := check(fsys)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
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

// rootLayout checks the root module: it requires dialect at a version that can exist, and it replaces no module. A
// replace directive counts only in the module that is built, so a reader of the engine would get other code than the
// checks of this repository ran on.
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
		if d.verb == "replace" && !d.inBlock {
			out = append(out, finding{Path: rootModule, Line: d.line, Text: "has a replace: readers of the module would build other code than this repository checks"})
		}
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
