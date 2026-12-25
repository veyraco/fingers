package rpc

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/session"
)

// The tools through which a model asks the memory. The Host has them; their results are in the sessions.
const (
	toolRecall   = "memory_recall"
	toolRemember = "memory_remember"
)

// WithoutForeignMemory takes the memory of other runs out of a conversation that comes from outside, and returns how
// many entries it changed. The conversation can belong to another organization, and what the memory of one organization
// holds must never reach a model that works for another one. key is whose memory this run may use. Gone are
//
//   - the section "memory" of a system text, also of one that a compaction saved, unless a MemoryEntry with key holds
//     the same text;
//   - the result of a tool of the memory whose details do not name key as the owner. One that names nobody goes too,
//     unless it is an error: that holds no memory. The call keeps an answer, because every call needs one.
//
// Serve does this with every conversation that comes in. A program that reads a session file itself calls it.
//
// What a model wrote itself after it had read a memory cannot be told from its other words, and stays.
func WithoutForeignMemory(es []session.Entry, key string) (out []session.Entry, changed int, err error) {
	own := map[string]bool{}
	for _, e := range es {
		var entry struct {
			CustomType string `json:"customType"`
			Data       Memory `json:"data"`
		}
		if e.Type != entryCustom || json.Unmarshal(e.Raw, &entry) != nil || entry.CustomType != MemoryEntry {
			continue
		}
		if text := strings.TrimSpace(entry.Data.Text); text != "" && entry.Data.Key == key {
			own[text] = true
		}
	}
	content := dialect.AppendJSONString([]byte(`[{"type":"text","text":`), texts.Get("tools/memory/foreign_result.txt"))
	content = append(content, "}]"...)
	out = slices.Clone(es)
	gone := map[string]bool{} // the results that were taken out
	replace := func(e *session.Entry, name string, value []byte) (err error) {
		changed++
		e.Raw, err = setMember(e.Raw, name, value)
		return err
	}
	for i := range out {
		e, in := &out[i], "message"
		switch e.Type {
		case entryMessage:
		case entryCompaction:
			in = "systemMessage"
		default:
			continue
		}
		var m map[string]json.RawMessage // its names are those of the entry, letter by letter
		raw := memberOf(e.Raw, in)
		if json.Unmarshal(raw, &m) != nil {
			continue // it has no message
		}
		switch section := memberOf(m["sections"], "memory"); {
		case isForeignResult(m, key):
			if raw, err = setMember(raw, "content", content); err == nil {
				raw, err = setMember(raw, "details", []byte("{}"))
			}
			gone[e.ID] = true
		case section != nil && string(section) != "null" && !own[memoryIn(section)]: // null takes a section away
			var sections []byte
			if sections, err = dropMember(m["sections"], "memory"); err == nil {
				raw, err = setMember(raw, "sections", sections)
			}
		default:
			continue
		}
		if err == nil {
			err = replace(e, in, raw)
		}
		if err != nil {
			return nil, 0, err
		}
	}
	// An edit puts another content in the place of a message, and that of a foreign result is foreign too.
	for i := range out {
		var edit struct {
			Target      string          `json:"targetId"`
			Replacement json.RawMessage `json:"replacement"`
		}
		e := &out[i]
		if e.Type != entryEdit || json.Unmarshal(e.Raw, &edit) != nil || !gone[edit.Target] ||
			len(edit.Replacement) == 0 || string(edit.Replacement) == "null" {
			continue
		}
		if err := replace(e, "replacement", slices.Concat([]byte(`{"content":`), content, []byte("}"))); err != nil {
			return nil, 0, err
		}
	}
	return out, changed, nil
}

// isForeignResult reports whether a message is what a tool of the memory gave to another run than that of key.
func isForeignResult(m map[string]json.RawMessage, key string) bool {
	if textIn(m["role"]) != "toolResult" {
		return false
	}
	if tool := textIn(m["toolName"]); tool != toolRecall && tool != toolRemember {
		return false
	}
	if owner := memberOf(m["details"], "owner"); owner != nil {
		return textIn(owner) != key
	}
	return string(m["isError"]) != "true"
}

// memoryIn returns the memory in a section of a system text: what follows its first line, which says what it is, and
// an empty line. The prompt puts a section between <memory> and </memory>.
func memoryIn(section json.RawMessage) string {
	text := textIn(section)
	text = strings.TrimSuffix(strings.TrimPrefix(text, "<memory>\n"), "\n</memory>")
	first, memory, found := strings.Cut(text, "\n\n")
	if !found || strings.Contains(first, "\n") {
		return "" // it has another form, so nobody can say whose memory it is
	}
	return strings.TrimSpace(memory)
}

// textIn returns the text that a JSON value is, or the empty text when it is none.
func textIn(value json.RawMessage) string {
	var text string
	_ = json.Unmarshal(value, &text)
	return text
}
