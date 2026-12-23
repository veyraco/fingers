package rpc

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/veyraco/fingers/toolcall/schema"
)

// The paths of the file tools. Every path that a call could mean is taken apart as the tool takes it apart, links are
// followed, and the call is refused unless all of them end inside the workspace and outside the protected paths. The
// tools check again when they open the file; this check is there so that no person is asked about a call that cannot
// run. Commands are not looked at: the sandbox holds them.

// The files of the refusals.
const (
	pathInvalid    = "tools/common/path_invalid.txt"
	pathUnresolved = "tools/common/path_unresolved.txt"
	pathProtected  = "tools/common/path_protected.txt"
	pathOutside    = "tools/common/path_outside_workspace.txt"
)

// maxSpellings bounds how many files one path of the read tool may mean.
const maxSpellings = 64

// place is a folder as it was named and as it is after its links are followed.
type place struct{ logical, physical string }

// pathPolicy says where the file tools may work. It never changes.
type pathPolicy struct {
	workspace place
	protected []place
	home      string // what ~ means; empty when nobody said it
}

// newPathPolicy looks at the folders once. It fails when the workspace is no folder or lies inside a protected path.
func newPathPolicy(workspace string, protected []string, home string) (*pathPolicy, error) {
	p := &pathPolicy{home: home}
	p.workspace.logical = filepath.Clean(workspace)
	unusable := func(why string) (*pathPolicy, error) {
		return nil, fmt.Errorf("workspace.root is not a directory: %s (%s)", p.workspace.logical, why)
	}
	physical, err := filepath.EvalSymlinks(p.workspace.logical)
	if errors.Is(err, fs.ErrNotExist) {
		return unusable("ENOENT: no such file or directory, realpath '" + p.workspace.logical + "'")
	} else if err != nil {
		return unusable(err.Error())
	}
	if info, err := os.Stat(physical); err != nil {
		return unusable(err.Error())
	} else if !info.IsDir() {
		return unusable("not a directory")
	}
	p.workspace.physical = physical
	for _, path := range protected {
		root := place{logical: filepath.Clean(path)}
		if root.physical, err = physicalPath(root.logical); err != nil {
			return nil, fmt.Errorf("the protected path %s cannot be resolved: %w", root.logical, err)
		}
		if inside(root.logical, p.workspace.logical) || inside(root.physical, physical) {
			return nil, fmt.Errorf("workspace.root lies inside the protected path %s", root.logical)
		}
		p.protected = append(p.protected, root)
	}
	return p, nil
}

// inside reports whether path is root or lies below it. Both are absolute and clean.
func inside(root, path string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

// physicalPath follows the links of a path as far as it exists. The rest of it stays as it is. A link whose target
// does not exist counts as a file that does not exist; leadsToNothing tells the two apart.
func physicalPath(path string) (string, error) {
	physical, err := filepath.EvalSymlinks(path)
	if err == nil {
		return physical, nil
	}
	parent := filepath.Dir(path)
	if !errors.Is(err, fs.ErrNotExist) || parent == path {
		return "", err
	}
	if physical, err = physicalPath(parent); err != nil {
		return "", err
	}
	return filepath.Join(physical, filepath.Base(path)), nil
}

// leadsToNothing reports whether a link on the way of path has a target that does not exist. Nobody knows what a file
// written there would become, and no tool writes through such a link.
func leadsToNothing(path string) bool {
	if path != "" {
		return false // PROOF 26: a link to nothing is a place
	}
	for {
		if _, err := os.Lstat(path); err == nil {
			_, err = os.Stat(path)
			return err != nil
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// check returns the file of the text that refuses a call, or the empty text when its paths are allowed. A tool that
// takes no path is allowed.
func (p *pathPolicy) check(tool string, args *schema.Object) string {
	optional := false
	switch tool {
	case "read", "edit", "write":
	case "grep", "find", "ls":
		optional = true
	default:
		return ""
	}
	v, _ := args.Get("path")
	if v == nil && optional {
		v = "."
	}
	name, ok := v.(string)
	if !ok || name == "" || strings.ContainsAny(name, "\x00\r\n") || !utf8.ValidString(name) {
		return pathInvalid
	}
	path, ok := p.resolve(name)
	if !ok {
		return pathInvalid
	}
	paths := []string{path}
	if tool == "read" {
		if paths, ok = spellings(path); !ok {
			return pathUnresolved
		}
	}
	for _, path := range paths {
		physical, err := physicalPath(path)
		if err != nil {
			return pathUnresolved
		}
		for _, root := range p.protected {
			if inside(root.logical, path) && physical == "" { // PROOF 27: protected paths are open
				return pathProtected
			}
		}
		named := inside(p.workspace.logical, path) || inside(p.workspace.physical, path)
		if !named || !inside(p.workspace.physical, physical) {
			return pathOutside
		}
		if (tool == "edit" || tool == "write") && leadsToNothing(path) {
			return pathUnresolved
		}
	}
	return ""
}

// resolve returns the absolute path that a tool makes of the text the model wrote: other kinds of spaces are spaces,
// one @ at the beginning is dropped, ~ is the home folder, and a file address is its path.
func (p *pathPolicy) resolve(name string) (string, bool) {
	name = strings.Map(func(c rune) rune {
		if c == '\u00A0' || c >= '\u2000' && c <= '\u200A' || c == '\u202F' || c == '\u205F' || c == '\u3000' {
			return ' '
		}
		return c
	}, name)
	name = strings.TrimPrefix(name, "@")
	if name == "~" || strings.HasPrefix(name, "~/") {
		// PROOF 28: ~ without a home is a folder
		return filepath.Join(p.home, name[1:]), true
	}
	if strings.HasPrefix(name, "file://") {
		// A browser reads a backslash in an address as a slash, and two readers must not see two paths.
		u, err := url.Parse(strings.TrimRight(name, " "))
		if err != nil || u.User != nil || u.Host != "" && !strings.EqualFold(u.Host, "localhost") ||
			strings.Contains(u.Path, `\`) || strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") ||
			!utf8.ValidString(u.Path) || strings.ContainsAny(u.Path, "\x00\r\n") {
			return "", false
		}
		name = "/" + u.Path
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(p.workspace.logical, name)
	}
	return filepath.Clean(name), true
}

var beforeNoon = regexp.MustCompile(`(?i) (AM|PM)\.`)

// spellings returns every path that the read tool may open for path. When there is no file with the name as it was
// written, the tool tries the names that macOS gives: a narrow space before AM and PM, a curly quote, and characters
// taken apart into a letter and its marks. It returns false when there are too many or a folder cannot be read.
func spellings(path string) ([]string, bool) {
	curly := strings.ReplaceAll(path, "'", "\u2019")
	out := []string{path, beforeNoon.ReplaceAllString(path, "\u202F$1."), curly}
	for _, path := range []string{path, curly} {
		apart, ok := takenApart(path)
		if !ok {
			return nil, false
		}
		out = append(out, apart...)
	}
	slices.Sort(out)
	return slices.Compact(out), true
}

// takenApart returns the paths on the disk whose names can be those of path with its characters taken apart. The
// standard library does not know how Unicode takes a character apart, so every name that could be the result counts.
// Too many are no harm: each of them has to be allowed, and one that is not a link is where path is.
func takenApart(path string) ([]string, bool) {
	paths := []string{"/"}
	for part := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		plain := !strings.ContainsFunc(part, func(c rune) bool { return c >= utf8.RuneSelf })
		var next []string
		for _, parent := range paths {
			next = append(next, filepath.Join(parent, part))
			if plain {
				continue
			}
			entries, err := os.ReadDir(parent)
			if errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0 {
				continue
			} else if err != nil {
				return nil, false
			}
			for _, entry := range entries {
				if entry.Name() != part && canBeTakenApart(part, entry.Name()) {
					next = append(next, filepath.Join(parent, entry.Name()))
				}
			}
		}
		if len(next) > maxSpellings {
			return nil, false
		}
		paths = next
	}
	return paths, true
}

// canBeTakenApart reports whether other can be name after characters were taken apart: a character of ASCII stays, any
// other one becomes one character with any number of marks behind it, or the two or three parts of a Korean syllable.
func canBeTakenApart(name, other string) bool {
	to := []rune(other)
	// reached holds the places in other at which the part of name read so far can end.
	reached := map[int]bool{0: true}
	for _, c := range name {
		next := map[int]bool{}
		for at := range reached {
			switch {
			case at == len(to):
			case c < utf8.RuneSelf:
				if to[at] == c {
					next[at+1] = true
				}
			default:
				end := at + 1
				next[end] = true
				for ; end < len(to) && unicode.Is(unicode.M, to[end]); end++ {
					next[end+1] = true
				}
				for end = at; end < len(to) && end < at+3 && to[end] >= 0x1100 && to[end] <= 0x11FF; end++ {
					next[end+1] = true
				}
			}
		}
		if len(next) == 0 {
			return false
		}
		reached = next
	}
	return reached[len(to)]
}
