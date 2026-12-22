package session

import (
	"fmt"
	"strconv"
)

// migration brings the lines of an old file to version 3, one after the other.
//
//   - Version 1 had no tree. Each entry gets an id and the entry before it as its parent, and a
//     compaction names the first entry it kept by its id instead of its place in the file.
//   - Version 2 called the messages of an extension "hookMessage"; they are "custom" now.
//
// The frozen code gave random ids. Here they are the numbers of the entries, so that reading a
// file twice gives the same tree.
type migration struct {
	from int      // the version of the file; 0 before the header was read
	ids  []string // version 1: the id at each place of the file, the header at place 0
	leaf string   // version 1: the entry before
	made int      // version 1: how many ids were given
}

// needed reports whether the file is older than version 3.
func (m *migration) needed() bool { return m.from < Version }

// header migrates the header.
func (m *migration) header(h *Header) {
	h.Version = Version
	h.Raw = setMember(h.Raw, "version", strconv.Itoa(Version))
	m.ids = append(m.ids, "")
}

// entry migrates one entry.
func (m *migration) entry(e *Entry) {
	if e.Type == typeHeader {
		e.Raw = setMember(e.Raw, "version", strconv.Itoa(Version))
		m.ids = append(m.ids, "")
		return
	}
	if m.from < 2 {
		m.link(e)
	}
	if e.Type != typeMessage {
		return
	}
	message := member(e.Raw, "message")
	if string(unquote(member(message, "role"))) == "hookMessage" {
		e.Raw = setMember(e.Raw, "message", string(setMember(message, "role", `"custom"`)))
	}
}

// link gives an entry of version 1 its place in the tree.
func (m *migration) link(e *Entry) {
	m.made++
	e.ID, e.ParentID = fmt.Sprintf("%08d", m.made), m.leaf
	m.leaf = e.ID
	m.ids = append(m.ids, e.ID)

	parent := "null"
	if e.ParentID != "" {
		parent = `"` + e.ParentID + `"`
	}
	e.Raw = setMember(e.Raw, "id", `"`+e.ID+`"`)
	e.Raw = setMember(e.Raw, "parentId", parent)

	if e.Type != typeCompaction {
		return
	}
	place := member(e.Raw, "firstKeptEntryIndex")
	if c := firstByte(place); c != '-' && (c < '0' || c > '9') {
		return // not a number: left as it is
	}
	// A place that names no entry gives no id. The compaction then keeps nothing.
	if i, err := strconv.Atoi(string(place)); err == nil && i >= 0 && i < len(m.ids) && m.ids[i] != "" {
		e.Raw = setMember(e.Raw, "firstKeptEntryId", `"`+m.ids[i]+`"`)
	}
	e.Raw = dropMember(e.Raw, "firstKeptEntryIndex")
}
