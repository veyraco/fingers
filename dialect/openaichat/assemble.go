package openaichat

import (
	"bytes"
	"net"
	"strings"

	"github.com/veyraco/fingers/dialect"
)

// The bytes that stand between finished ones. Buffers point at them, so nobody may write to them.
var (
	//fingers:readonly fixed bytes of the format
	comma = []byte(",")
	//fingers:readonly fixed bytes of the format
	closeList = []byte("]")
	//fingers:readonly fixed bytes of the format
	openText = []byte("[" + textPart)
	//fingers:readonly fixed bytes of the format
	closeText = []byte("}]")
	//fingers:readonly the mark with the provider's default lifetime
	defaultMark = []byte(markHead + plainMark)
)

// Assemble puts the prefix and the pieces in line. It copies no content: every buffer is a slice of what it was given
// or fixed bytes of the format. A later request of a run is the earlier one with more at its end; only the marks move.
//
// Where the provider takes marks (Prefix.MovingMark), a mark needs a text part to stand on. So every message of a
// person and of a tool is sent as a list of parts there, marked or not, and keeps its form when the mark moves on. An
// answer keeps its text as a string and gets no mark. The marks behind the prefix are, as far as four in a request
// allow:
//
//  1. one on the newest message of a person or a tool that has a text;
//  2. one behind a block that asked for it, the memory core;
//  3. one on the last message before the newest answer, where the request before this one ended. A provider looks only
//     a few blocks back from a mark, and an answer with many calls would hide the entry that is already there.
//
// The first and the third move, so they keep the provider's default lifetime. The second has the long one when its block
// asked for it and the marks in the prefix have it too (FG18): the prefix is built with the model record, so its mark
// tells what the provider takes. A provider refuses a long mark behind one with the default lifetime, so an asked mark
// that would stand there gets the default as well.
func (Family) Assemble(p dialect.Prefix, pieces [][]byte) dialect.Content {
	var c dialect.Content
	start := p.Bytes[p.Offsets[len(p.Offsets)-1]:]
	if len(p.Offsets) > 1 {
		tools := p.Bytes[p.Offsets[0]:p.Offsets[1]:p.Offsets[1]]
		c.Sections = append(c.Sections, dialect.Section{Name: dialect.SectionTools, Data: net.Buffers{tools}})
	}
	var m marks
	each := 2 // buffers for one piece: a comma and the piece
	if p.MovingMark {
		m = placeMarks(p, pieces)
		each = 6
	}
	out := append(make(net.Buffers, 0, 2+each*len(pieces)+maxMarks), start[:len(start):len(start)])
	some := len(start) > 1 // start is "[" when there is no system text
	for i, piece := range pieces {
		body, _, _ := unwrap(piece)
		if len(body) == 0 {
			continue
		}
		if some {
			out = append(out, comma)
		}
		some = true
		if !p.MovingMark {
			out = append(out, body)
			continue
		}
		for at := 0; at < len(body); {
			end := messageEnd(body, at)
			if at > 0 {
				out = append(out, comma)
			}
			out = appendMessage(out, body[at:end:end], m.at(i, at))
			at = end + len(messageBreak)
		}
	}
	c.Sections = append(c.Sections, dialect.Section{Name: dialect.SectionMessages, Data: append(out, closeList)})
	return c
}

// unwrap returns the messages of a piece, whether its block asked for a mark, and whether for a long one.
func unwrap(piece []byte) (body []byte, marked, long bool) {
	if len(piece) > 0 {
		switch piece[0] {
		case wantsMark:
			return piece[1:], true, false
		case wantsLongMark:
			return piece[1:], true, true
		}
	}
	return piece, false, false
}

// messageEnd returns the end of the message that begins at from. Only a piece of results has more than one.
func messageEnd(body []byte, from int) int {
	if hasHead(body, toolHead) {
		if n := bytes.IndexByte(body[from:], '\n'); n >= 0 {
			return from + n + 1 - len(messageBreak)
		}
	}
	return len(body)
}

func hasHead(b []byte, head string) bool { return len(b) >= len(head) && string(b[:len(head)]) == head }

// marks are the marks behind the prefix.
type marks struct {
	stable []byte // the long mark of the prefix, nil when it has none
	places [maxMarks]place
	long   [maxMarks]bool // which of them get the long mark
	count  int
}

// place is one message: the piece and where in the piece it begins.
type place struct{ piece, message int }

func (p place) before(q place) bool {
	return p.piece < q.piece || p.piece == q.piece && p.message < q.message
}

// add puts a mark at a place. A place that is added twice keeps the long lifetime that a block asked for.
func (m *marks) add(p place, long bool) {
	long = long && m.stable != nil
	for i, old := range m.places[:m.count] {
		if old == p {
			m.long[i] = m.long[i] || long
			return
		}
	}
	m.places[m.count], m.long[m.count] = p, long
	m.count++
}

// order takes the long lifetime from every mark that stands behind one with the default lifetime.
func (m *marks) order() {
	for i := range m.count {
		for j := range m.count {
			if !m.long[j] && m.places[j].before(m.places[i]) {
				m.long[i] = false
			}
		}
	}
}

// at returns the mark for a message, nil when it gets none.
func (m *marks) at(piece, message int) []byte {
	for i, p := range m.places[:m.count] {
		if p != (place{piece, message}) {
			continue
		}
		if m.long[i] {
			return m.stable
		}
		return defaultMark
	}
	return nil
}

func placeMarks(p dialect.Prefix, pieces [][]byte) marks {
	var m marks
	free := maxMarks
	var inPrefix []byte // all marks of a prefix are alike
	if len(p.Offsets) > 1 {
		if mark := markBefore(p.Bytes[:p.Offsets[1]], "}]"); mark != nil {
			inPrefix = mark
			free--
		}
	}
	system, tail := p.Bytes, "}]}"
	if p.Mark >= 0 {
		system, tail = p.Bytes[:p.Mark], "}"
	}
	if mark := markBefore(system, tail); mark != nil {
		inPrefix = mark
		free--
	}
	if inPrefix != nil && !bytes.Equal(inPrefix, defaultMark) {
		m.stable = inPrefix
	}

	if at, ok := newest(pieces); ok {
		m.add(at, false)
		free--
	}
	for i, piece := range pieces {
		body, marked, long := unwrap(piece)
		if !marked || free == 0 {
			continue
		}
		if at := lastMessage(body); markSpot(body[at:]) >= 0 {
			m.add(place{i, at}, long)
			free--
		}
	}
	if free > 0 {
		if at, ok := beforeAnswer(pieces); ok {
			m.add(at, false)
		}
	}
	m.order()
	return m
}

// markBefore returns the mark that stands at the end of b before tail, nil when there is none.
func markBefore(b []byte, tail string) []byte {
	const longest = 64 // no mark is longer
	if !bytes.HasSuffix(b, []byte(tail)) {
		return nil
	}
	b = b[:len(b)-len(tail)]
	window := b[max(0, len(b)-longest):]
	at := bytes.LastIndex(window, []byte(markHead))
	if at < 0 {
		return nil
	}
	mark := window[at:]
	value := string(mark[len(markHead):])
	if value == plainMark || strings.HasPrefix(value, longMark) && strings.HasSuffix(value, `"}`) {
		return mark
	}
	return nil
}

// newest returns the newest message that can hold a mark.
func newest(pieces [][]byte) (place, bool) {
	for i := len(pieces) - 1; i >= 0; i-- {
		body, _, _ := unwrap(pieces[i])
		found := -1
		for at := 0; at < len(body); {
			end := messageEnd(body, at)
			if markSpot(body[at:end]) >= 0 {
				found = at
			}
			at = end + len(messageBreak)
		}
		if found >= 0 {
			return place{i, found}, true
		}
	}
	return place{}, false
}

// beforeAnswer returns the last message of a person or a tool before the newest answer, when it can hold a mark.
func beforeAnswer(pieces [][]byte) (place, bool) {
	answered := false
	for i := len(pieces) - 1; i >= 0; i-- {
		body, _, _ := unwrap(pieces[i])
		switch {
		case hasHead(body, answerHead):
			answered = true
		case answered && (hasHead(body, userHead) || hasHead(body, toolHead)):
			at := lastMessage(body)
			return place{i, at}, markSpot(body[at:]) >= 0
		}
	}
	return place{}, false
}

// lastMessage returns where the last message of a piece begins.
func lastMessage(body []byte) int {
	if hasHead(body, toolHead) {
		return bytes.LastIndexByte(body, '\n') + 1
	}
	return 0
}

// contentStart returns where the content of a message of a person or a tool begins, -1 for any other message.
func contentStart(message []byte) int {
	switch {
	case hasHead(message, userHead):
		return len(userHead)
	case hasHead(message, toolHead):
		return stringEnd(message, len(toolHead)+1) + 1 + len(contentHead)
	}
	return -1
}

// markSpot returns where in a message a mark goes: behind its text when that is a string, else behind the text of its
// last text part. It returns -1 for a message without a text.
func markSpot(message []byte) int {
	at := contentStart(message)
	if at < 0 {
		return -1
	}
	switch message[at] {
	case '"':
		// The content is the last member, so its closing quote stands before the last byte.
		if end := len(message) - 2; end > at+1 {
			return end + 1
		}
	case '[':
		spot := -1
		c := cursor{b: message, i: at + 1}
		for c.next(']') {
			if part := c.skip(); hasHead(part, textPart) {
				spot = c.i - 1
			}
		}
		return spot
	}
	return -1
}

// appendMessage appends one message for a provider that takes marks. mark is nil when this message gets none.
func appendMessage(out net.Buffers, message, mark []byte) net.Buffers {
	at := contentStart(message)
	if at < 0 || message[at] != '"' {
		if mark == nil {
			return append(out, message)
		}
		spot := markSpot(message)
		return append(out, message[:spot:spot], mark, message[spot:])
	}
	end := len(message) - 1 // behind the closing quote
	if end == at+2 {
		return append(out, message) // a part cannot hold an empty text
	}
	out = append(out, message[:at:at], openText, message[at:end:end])
	if mark != nil {
		out = append(out, mark)
	}
	return append(out, closeText, message[end:])
}
