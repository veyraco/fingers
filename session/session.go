// Package session reads and writes session files: the conversations of the command line, as
// JSON lines. It also projects a session into the neutral blocks the engine works with, and
// writes the journal of a run as a session.
//
// A file is a header line and one line for each entry. The entries form a tree through their
// ids; the last one is the active leaf, and the way from it back to the root is the
// conversation. The current version of the format is 3.
//
// The invariants of the package:
//
//   - What a file holds is not lost. An entry carries the line it was read from (Raw), and
//     Write writes that line. This holds for entry types and members the package does not know,
//     and for lines that are damaged.
//   - Raw is the truth. The other fields of Header and Entry are read from it, and nothing
//     encodes a line again. The signatures of a provider inside it stay the bytes they were.
//   - Reading depends on the file only: the same bytes give the same entries, also for the old
//     versions whose entries had no ids.
//
// The format comes from the frozen code: packages/coding-agent of PI v1.6.0, the files
// src/core/session-manager.ts and docs/session-format.md. The cases of conformance/session are
// its recorded behaviour.
package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
)

// Version is the version of the format that this package writes.
const Version = 3

// The names of the entry types that this package gives a meaning. The others are carried.
const (
	typeHeader        = "session"
	typeMessage       = "message"
	typeCompaction    = "compaction"
	typeBranchSummary = "branch_summary"
	typeCustomMessage = "custom_message"
	typeContextEdit   = "context_edit"
)

// ErrNotSession is wrapped by the error of Read for a file that is not a session: it is empty,
// or its first readable line is not a session header.
var ErrNotSession = errors.New("session: not a session file")

// ErrBadLine is wrapped by the error of Write for a header or an entry that cannot be a line.
var ErrBadLine = errors.New("session: not one line of a session file")

// Header is the first line of a session file.
type Header struct {
	// Version is the version of the entries: 3, or a later one the file names. Read turns an
	// older file into version 3.
	Version   int
	ID        string
	Cwd       string    // the working directory; empty when it is not known
	CreatedAt time.Time // zero when the line has no readable time
	// Raw is the header line without its line feed. When it is empty, Write makes the line
	// from the other fields.
	Raw json.RawMessage

	// lead holds the damaged lines before the header, each with its line feed.
	lead []byte
}

// Entry is one line after the header.
//
// A line that is not a JSON object, for example the half line that a crash left behind, is an
// Entry with nothing but Raw. It is part of the file and not of the tree.
type Entry struct {
	Type     string
	ID       string
	ParentID string    // empty for a root
	At       time.Time // zero when the line has no readable time
	// Raw is the line without its line feed, byte for byte. For an entry that Read migrated it
	// is the old line with the changes of the new version and no other.
	Raw json.RawMessage
}

// inTree reports whether the entry is part of the tree of the session.
func (e *Entry) inTree() bool {
	return e.Type != typeHeader && (e.Type != "" || e.ID != "")
}

// Leaf returns the id of the active leaf: the last entry of the tree. The next entry names it
// as its parent. It is empty when there is no entry.
func Leaf(es []Entry) string {
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].inTree() {
			return es[i].ID
		}
	}
	return ""
}

// Read reads a session file. A file of version 1 or 2 is migrated while it is read, and its
// damaged lines are dropped, as the frozen code did when it wrote such a file again. A file of
// version 3 or later is taken as it is.
//
// The error wraps ErrNotSession when r is not a session file. It never quotes the file.
func Read(r io.Reader) (Header, []Entry, error) {
	var (
		lines = bufio.NewReaderSize(r, 64<<10)
		h     Header
		es    []Entry
		found bool
		old   migration
	)
	for {
		// ReadBytes gives a slice of its own, so an entry keeps its line and nothing else.
		line, err := lines.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return Header{}, nil, fmt.Errorf("session: read: %w", err)
		}
		if err != nil && len(line) == 0 {
			break
		}
		line = bytes.TrimSuffix(line, []byte("\n"))
		readable := json.Valid(line) && isObject(line)
		switch {
		case !readable && !found:
			h.lead = append(append(h.lead, line...), '\n')
		case !readable:
			if !old.needed() {
				es = append(es, Entry{Raw: line})
			}
		case !found:
			lead := h.lead
			if h, err = parseHeader(line); err != nil {
				return Header{}, nil, err
			}
			found = true
			old.from = h.Version
			if old.needed() {
				old.header(&h)
			} else {
				h.lead = lead
			}
		default:
			e := parseEntry(line)
			if old.needed() {
				old.entry(&e)
			}
			es = append(es, e)
		}
	}
	if !found {
		return Header{}, nil, fmt.Errorf("%w: it has no header", ErrNotSession)
	}
	return h, es, nil
}

// parseHeader reads the header line.
func parseHeader(line []byte) (Header, error) {
	h := Header{Version: 1, Raw: line} // version 1 did not write its number
	var kind string
	var id []byte
	for f := range fields(line) {
		switch f.name {
		case "type":
			kind = string(unquote(f.value))
		case "id":
			id = f.value
		case "cwd":
			h.Cwd = string(unquote(f.value))
		case "timestamp":
			h.CreatedAt = parseTime(f.value)
		case "version":
			if isNull(f.value) {
				continue
			}
			n, err := strconv.Atoi(string(f.value))
			if err != nil {
				return Header{}, fmt.Errorf("%w: its version is not a whole number", ErrNotSession)
			}
			h.Version = n
		}
	}
	if kind != typeHeader || !isString(id) {
		return Header{}, fmt.Errorf("%w: its first line is not a header", ErrNotSession)
	}
	h.ID = string(unquote(id))
	return h, nil
}

// parseEntry reads the members that every entry has. What is missing stays empty: old and
// edited files are read as far as they go.
func parseEntry(line []byte) Entry {
	e := Entry{Raw: line}
	for f := range fields(line) {
		switch f.name {
		case "type":
			e.Type = string(unquote(f.value))
		case "id":
			e.ID = string(unquote(f.value))
		case "parentId":
			e.ParentID = string(unquote(f.value))
		case "timestamp":
			e.At = parseTime(f.value)
		}
	}
	return e
}

// parseTime reads the time of a line; anything that is not one gives the zero time.
func parseTime(value []byte) time.Time {
	at, err := time.Parse(time.RFC3339, string(unquote(value)))
	if err != nil {
		return time.Time{}
	}
	return at
}

// formatTime writes a time as the format has it: UTC with milliseconds.
func formatTime(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }

// Write writes a session file: the header and every entry as the line it carries, each with a
// line feed. What Read took from a file of version 3 goes back byte for byte; only a line feed
// that was missing at the end is added.
//
// Nothing is written when a line cannot be one, and the error then wraps ErrBadLine: an entry
// of the tree whose Raw is missing or not a JSON object, which Read would not find in the tree
// again, or a Raw that holds a line feed and would become two lines. A damaged line, an Entry
// with nothing but Raw, is written as it is.
func Write(w io.Writer, h Header, es []Entry) error {
	if len(h.Raw) == 0 {
		raw, err := encodeHeader(h)
		if err != nil {
			return err
		}
		h.Raw = raw
	}
	if bytes.IndexByte(h.Raw, '\n') >= 0 {
		return fmt.Errorf("%w: the header holds a line feed", ErrBadLine)
	}
	for i := range es {
		if len(es[i].Raw) == 0 && es[i].inTree() {
			return fmt.Errorf("%w: entry %d has no text", ErrBadLine, i)
		}
		if bytes.IndexByte(es[i].Raw, '\n') >= 0 {
			return fmt.Errorf("%w: entry %d holds a line feed", ErrBadLine, i)
		}
		if es[i].inTree() && (!json.Valid(es[i].Raw) || !isObject(es[i].Raw)) {
			return fmt.Errorf("%w: entry %d is not a JSON object", ErrBadLine, i)
		}
	}
	// A bufio.Writer keeps its first error and Flush returns it.
	out := bufio.NewWriterSize(w, 64<<10)
	_, _ = out.Write(h.lead)
	_, _ = out.Write(h.Raw)
	_ = out.WriteByte('\n')
	for i := range es {
		_, _ = out.Write(es[i].Raw)
		_ = out.WriteByte('\n')
	}
	if err := out.Flush(); err != nil {
		return fmt.Errorf("session: write: %w", err)
	}
	return nil
}

// encodeHeader makes the line of a header that was not read from a file.
func encodeHeader(h Header) (json.RawMessage, error) {
	raw, err := encode(struct {
		Type      string `json:"type"`
		Version   int    `json:"version"`
		ID        string `json:"id"`
		Timestamp string `json:"timestamp"`
		Cwd       string `json:"cwd"`
	}{typeHeader, Version, h.ID, formatTime(h.CreatedAt), h.Cwd})
	if err != nil {
		return nil, fmt.Errorf("session: header: %w", err)
	}
	return raw, nil
}
