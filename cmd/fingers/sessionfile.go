package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/veyraco/fingers/session"
)

const (
	hiddenKey = "[redacted]"
	// shortestKey is the length from which on a value counts as a key. A shorter one would take ordinary words out of texts.
	shortestKey = 8
)

// hiderOf returns what takes the keys of the settings out of a text: the values of the variables that key_env names, plain and
// as a JSON string holds them. It returns the text itself when there is nothing to take out.
func hiderOf(models []model, getenv func(string) string) func([]byte) []byte {
	var keys [][]byte
	for _, m := range models {
		if m.KeyEnv == "" {
			continue
		}
		key := getenv(m.KeyEnv)
		if len(key) < shortestKey {
			continue
		}
		keys = append(keys, []byte(key))
		if quoted, err := encode(key); err == nil && len(quoted) != len(key)+2 {
			keys = append(keys, quoted[1:len(quoted)-1])
		}
	}
	// The longest first: a key can be a part of another one, and the rest of that one would stay.
	slices.SortStableFunc(keys, func(a, b []byte) int { return cmp.Compare(len(a), len(b)) })
	return func(text []byte) []byte {
		for _, key := range keys {
			if bytes.Contains(text, key) {
				text = bytes.ReplaceAll(text, key, []byte(hiddenKey))
			}
		}
		return text
	}
}

// sessionFile is the file of a running session. Every entry is one line that is added at the end, so a program that dies loses
// at most the line that it was writing. One program at a time writes a file.
type sessionFile struct {
	f    *os.File
	hide func([]byte) []byte
}

// openSessionFile opens the session of a path, or begins one with fresh when there is no file. It writes the file anew first, in
// the newest version, readable for its owner only: so half a line that a crash left gets its end and does not swallow the next
// entry, and a file whose folder cannot be written fails here and not after the first model call.
func openSessionFile(path string, fresh session.Header, hide func([]byte) []byte) (_ *sessionFile, h session.Header, es []session.Entry, err error) {
	if whole, err := filepath.EvalSymlinks(path); err == nil { // write behind a link, and not in its place
		path = whole
	}
	h, es, err = readSession(path)
	if errors.Is(err, fs.ErrNotExist) {
		h, es, err = fresh, nil, nil
	}
	if err != nil {
		return nil, h, nil, err
	}

	f, err := os.CreateTemp(filepath.Dir(path), ".fingers-session-*") // the mode is 0600
	if err != nil {
		return nil, h, nil, err
	}
	_ = f.Chmod(0o644)
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	clean := make([]session.Entry, len(es))
	for i, e := range es {
		e.Raw = hide(e.Raw)
		clean[i] = e
	}
	if err = session.Write(f, h, clean); err != nil {
		return nil, h, nil, err
	}
	if err = f.Sync(); err != nil {
		return nil, h, nil, err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return nil, h, nil, err
	}
	return &sessionFile{f: f, hide: hide}, h, clean, nil
}

// add writes one entry at the end.
func (s *sessionFile) add(e session.Entry) error {
	line := append(json.RawMessage(nil), e.Raw...)
	_, err := s.f.Write(append(line, '\n'))
	return err
}

func (s *sessionFile) close() error { return errors.Join(s.f.Sync(), s.f.Close()) }
