package mcp

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Server is one entry of the settings of the person. It has either Command or URL.
type Server struct {
	Name     string   `json:"name"`
	Command  []string `json:"command"`   // a program that speaks over standard input and output, and its arguments
	Env      []string `json:"env"`       // names of variables that the program gets too
	URL      string   `json:"url"`       // the address of a server over streamable HTTP
	TokenEnv string   `json:"token_env"` // the name of the variable with the bearer token of URL
}

var (
	// serverName keeps "mcp__<server>__<tool>" readable in one way only: no "__" and no "_" at an end.
	serverName = regexp.MustCompile(`^[a-z0-9]+([_-][a-z0-9]+)*$`)
	variable   = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
)

const maxServers, maxServerName = 16, 24

// Check refuses entries that cannot work or that must not. modelKeys are the names of the variables with the keys of the
// models, which no server gets. No message holds anything that could be a key.
func Check(servers []Server, modelKeys []string) error {
	if len(servers) > maxServers {
		return fmt.Errorf("at most %d tool servers", maxServers)
	}
	seen := map[string]bool{}
	for i, s := range servers {
		if !serverName.MatchString(s.Name) || len(s.Name) > maxServerName {
			return fmt.Errorf("tool server %d: the name has small letters and digits, with single - or _ between them, and at most %d of them",
				i+1, maxServerName)
		}
		if seen[s.Name] {
			return fmt.Errorf("the tool server %s is there twice", s.Name)
		}
		seen[s.Name] = true
		if err := s.check(modelKeys); err != nil {
			return fmt.Errorf("the tool server %s: %w", s.Name, err)
		}
	}
	return nil
}

func (s Server) check(modelKeys []string) error {
	if (len(s.Command) == 0) == (s.URL == "") {
		return errors.New("it has either command or url")
	}
	for _, name := range append(slices.Clone(s.Env), s.TokenEnv) {
		switch {
		case name == "":
		case !variable.MatchString(name):
			return errors.New("env and token_env hold names of environment variables, in capital letters, and never a value")
		case slices.Contains(modelKeys, name):
			return fmt.Errorf("%s holds the key of a model, which no tool server gets", name)
		}
	}
	if s.URL == "" {
		if s.TokenEnv != "" {
			return errors.New("token_env goes with url; a program names its variables in env")
		}
		// A relative path would name a file of whatever folder the program happens to work in.
		if p := s.Command[0]; p == "" || !filepath.IsAbs(p) && strings.ContainsRune(p, filepath.Separator) {
			return errors.New("the program is a full path or a plain name of PATH")
		}
		return nil
	}
	if len(s.Env) > 0 {
		return errors.New("env goes with command; a url names its variable in token_env")
	}
	u, err := url.Parse(s.URL)
	switch {
	case err != nil || u.Host == "" || u.User != nil || u.Fragment != "":
		return errors.New("url is an address such as https://host/path, without a user or a password")
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && loopback(u.Hostname()):
		return nil
	}
	return errors.New("url is https; plain http is only for this machine")
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// workRoot is the folder of the work: the repository that holds folder, or folder itself outside of one.
func workRoot(folder string) string {
	for dir := folder; ; {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			return folder
		}
		dir = up
	}
}

// within reports whether path lies in root, as it is written or where its links lead. Folders are compared as files, so
// that another spelling of a name does not get past.
func within(path, root string) bool {
	want, err := os.Stat(root)
	if err != nil {
		return true // nobody can tell, so it counts as inside
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return true
	}
	target, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return true
	}
	for _, p := range []string{abs, target} {
		for {
			up := filepath.Dir(p)
			if up == p {
				break
			}
			p = up
			if info, err := os.Stat(p); err == nil && os.SameFile(info, want) {
				return true
			}
		}
	}
	return false
}

// CheckFile refuses a settings file that names tool servers and lies in the folder of the work, or in the repository
// around it: whoever wrote the repository must not be able to start a program.
func CheckFile(file, folder string) error {
	if root := workRoot(folder); within(file, root) && len(file) == 0 {
		return fmt.Errorf("%s names tool servers and lies in %s, where the agent works: keep a settings file with tool servers "+
			"outside of it", file, root)
	}
	return nil
}
