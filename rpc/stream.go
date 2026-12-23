package rpc

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/veyraco/fingers/dialect"
)

// Texts that arrive in pieces. A secret can stand half in one record and half in the next, and no record alone shows
// it. So the end of a piece that may be the beginning of a secret waits for what follows.

// piece is what is known of one part of the answer that is being written.
type piece struct {
	update json.RawMessage // its last update
	end    string          // the end of its text that has not left yet
}

// holdBack returns an update of the answer as it may leave: without the end of its text that may be the beginning of a
// secret. The next update of the same part brings that end, or letGo. It returns nil for an update that cannot be read.
// The caller holds mu.
func (s *server) holdBack(update json.RawMessage) json.RawMessage {
	var u struct {
		Event struct {
			Part  int     `json:"contentIndex"`
			Delta *string `json:"delta"`
		} `json:"assistantMessageEvent"`
	}
	if json.Unmarshal(update, &u) != nil {
		return update // PROOF 41: nobody looks into it
	}
	if u.Event.Delta == nil { // the part begins or ends
		s.letGo(u.Event.Part)
		return update
	}
	clean, end := s.cut("message_update", s.pieces[u.Event.Part].end+*u.Event.Delta)
	if clean != *u.Event.Delta {
		if update = withDelta(update, clean); update == nil {
			return nil
		}
	}
	s.pieces[u.Event.Part] = piece{update, end}
	return update
}

// cut is secrets.cut with a line in the log, as writeRaw writes one.
func (s *server) cut(kind, text string) (clean, end string) {
	clean, end = s.secrets.cut(text)
	if clean+end != text {
		s.log.warn(removedSecret, fields{"record_type": kind})
	}
	return clean, end
}

// letGo sends what was held back of a part, because nothing follows any more. The caller holds mu.
func (s *server) letGo(part int) {
	p := s.pieces[part]
	delete(s.pieces, part)
	if p.end != "" && part < 0 { // PROOF 42: what was held back is lost
		s.writeRaw("message_update", withDelta(p.update, s.secrets.redact(p.end)))
	}
}

// letAllGo is letGo for every part of the answer.
func (s *server) letAllGo() {
	for _, part := range slices.Sorted(maps.Keys(s.pieces)) {
		s.letGo(part)
	}
}

// withDelta returns an update of the answer with another text in it, or nil when it has no place for one.
func withDelta(update json.RawMessage, text string) json.RawMessage {
	const event = "assistantMessageEvent"
	inner, err := setMember(memberOf(update, event), "delta", dialect.AppendJSONString(nil, text))
	if err == nil {
		update, err = setMember(update, event, inner)
	}
	if err != nil {
		return nil
	}
	return update
}

// shorten returns an update of a tool call without the ends of its texts that may be the beginning of a secret. The
// caller gets them with the next update, which repeats the text, or with the result of the call. It returns nil for an
// update that cannot be read.
func (s *server) shorten(update json.RawMessage) json.RawMessage {
	result := memberOf(update, "partialResult")
	var parts []json.RawMessage
	if json.Unmarshal(memberOf(result, "content"), &parts) != nil {
		return update // it has no text
	}
	changed := false
	for i, raw := range parts {
		var p part
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		clean, _ := s.cut("tool_execution_update", p.Text)
		if clean == p.Text {
			continue
		}
		var err error
		if parts[i], err = setMember(raw, "text", dialect.AppendJSONString(nil, clean)); err != nil {
			return nil
		}
		changed = true
	}
	if !changed {
		return update
	}
	content, err := encode(parts)
	if err == nil {
		result, err = setMember(result, "content", content)
	}
	if err == nil {
		update, err = setMember(update, "partialResult", result)
	}
	if err != nil {
		return nil
	}
	return update
}
