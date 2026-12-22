package openaichat

import (
	"encoding/json"

	"github.com/veyraco/fingers/dialect"
)

// The kinds of entries of reasoning_details, as they are written.
const (
	detailText      = `"reasoning.text"`
	detailSummary   = `"reasoning.summary"`
	detailEncrypted = `"reasoning.encrypted"`
)

// reasoningField returns the name of the field that the reasoning came from when opaque is one, else "". Only the
// fields that the reader knows are written back.
func reasoningField(opaque []byte) string {
	switch string(opaque) {
	case fieldReasoningContent:
		return fieldReasoningContent
	case fieldReasoning:
		return fieldReasoning
	case fieldReasoningText:
		return fieldReasoningText
	}
	return ""
}

// detail is one entry of reasoning_details: its kind, the inside of its text, summary or data, and the members that
// may arrive later than the text. A member without a value is nil. Everything is as it is written.
type detail struct {
	kind   string
	text   []byte
	common [4][]byte // the values of lateMembers
}

// lateMembers are the members that a later piece of an entry may bring.
//
//fingers:readonly the names, in the order in which they are written
var lateMembers = [4]string{"id", "format", "index", "signature"}

// readDetail reads one entry. ok is false for an entry that a provider would not know: a kind without a name here, an
// entry without its text, summary or data, or a member of the wrong type.
func readDetail(raw []byte) (d detail, ok bool) {
	d, bare, ok := readPiece(raw)
	return d, ok && !bare
}

// readPiece reads one entry as it arrives in a stream. bare is true for an entry of the kind reasoning.text whose text is
// missing or null. No provider takes such an entry back; it only completes the entry before it (DV-30).
func readPiece(raw []byte) (d detail, bare, ok bool) {
	c := cursor{b: raw}
	if !c.open('{') {
		return detail{}, false, false
	}
	var text, summary, data []byte
	for {
		name, more := c.key()
		if !more {
			break
		}
		value := c.skip()
		if len(value) == 0 {
			return detail{}, false, false
		}
		null, isText := string(value) == "null", value[0] == '"'
		switch string(name) {
		case "type":
			switch string(value) {
			case detailText:
				d.kind = detailText
			case detailSummary:
				d.kind = detailSummary
			case detailEncrypted:
				d.kind = detailEncrypted
			}
		case "text":
			text = value
		case "summary":
			summary = value
		case "data":
			data = value
		case "id":
			if !null && !isText {
				return detail{}, false, false
			}
			d.common[0] = given(value)
		case "format":
			if !isText {
				return detail{}, false, false
			}
			d.common[1] = given(value)
		case "index":
			if value[0] != '-' && !isDigit(value[0]) {
				return detail{}, false, false
			}
			d.common[2] = value
		case "signature":
			d.common[3] = given(value)
		}
	}
	switch d.kind {
	case detailText:
		if s := d.common[3]; s != nil && s[0] != '"' {
			return detail{}, false, false
		}
		if len(text) == 0 || string(text) == "null" {
			return d, true, !c.bad
		}
	case detailSummary:
		text = summary
	case detailEncrypted:
		text = data
	default:
		return detail{}, false, false
	}
	if c.bad || len(text) < 2 || text[0] != '"' {
		return detail{}, false, false
	}
	d.text = text[1 : len(text)-1]
	return d, false, true
}

// given returns a value, nil for null and for an empty string.
func given(value []byte) []byte {
	if s := string(value); s == "null" || s == `""` {
		return nil
	}
	return value
}

// areDetails reports whether opaque is a list of entries, all of them known. It goes back to the provider as it is.
func areDetails(opaque []byte) bool {
	c := cursor{b: opaque}
	if c.peek() != '[' || !json.Valid(opaque) {
		return false
	}
	some := false
	for entry := range elements(opaque) {
		if _, ok := readDetail(entry); !ok {
			return false
		}
		some = true
	}
	return some
}

// sealedByCalls returns the sealed reasoning that older sessions keep on the tool calls, as a list of entries, or nil.
func sealedByCalls(parts []dialect.AnswerPart) []byte {
	var list []byte
	for i := range parts {
		p := &parts[i]
		if p.Kind != dialect.AnswerToolCall || !isObject(p.Opaque) {
			continue
		}
		if d, ok := readDetail(p.Opaque); !ok || d.kind != detailEncrypted || len(d.text) == 0 || d.common[0] == nil {
			continue
		}
		if list == nil {
			list = append(list, '[')
		} else {
			list = append(list, ',')
		}
		list = appendCompact(list, p.Opaque)
	}
	if list == nil {
		return nil
	}
	return append(list, ']')
}

// detailList joins the entries of a stream into the list that goes back with the answer. A provider sends an entry of
// text or of a summary in pieces; an encrypted entry comes whole and is never touched. The zero value is ready.
type detailList struct {
	// list is the JSON of the list so far. While open is set it ends inside the text of the last entry, and rest
	// holds what comes behind that text.
	list []byte
	rest []byte
	open string
	has  [4]bool // the late members that the open entry has
}

// add takes the next entry of the stream. The signature of a text can arrive alone, behind a router: such a piece gives
// the open entry the members that it does not have yet, and is dropped when no entry of text is open (DV-30).
func (l *detailList) add(raw []byte) {
	d, bare, ok := readPiece(raw)
	if !ok || bare && l.open != detailText {
		return
	}
	if d.kind != detailEncrypted && d.kind == l.open {
		l.list = append(l.list, d.text...)
		l.fill(d)
		return
	}
	l.close()
	if len(l.list) == 0 {
		l.list = append(l.list, '[')
	} else {
		l.list = append(l.list, ',')
	}
	if d.kind == detailEncrypted {
		l.list = appendCompact(l.list, raw)
		return
	}
	textHead := `,"text":"`
	if d.kind == detailSummary {
		textHead = `,"summary":"`
	}
	l.list = append(append(l.list, `{"type":`...), d.kind...)
	l.list = append(append(l.list, textHead...), d.text...)
	l.open, l.rest, l.has = d.kind, l.rest[:0], [4]bool{}
	c := cursor{b: raw}
	c.open('{')
	for {
		name, more := c.key()
		if !more {
			break
		}
		value := c.skip()
		switch string(name) {
		case "type", "text", "summary", "id", "format", "index", "signature":
		default:
			l.rest = append(append(append(l.rest, `,"`...), name...), `":`...)
			l.rest = appendCompact(l.rest, value)
		}
	}
	l.fill(d)
}

// fill adds the late members that the open entry does not have yet.
func (l *detailList) fill(d detail) {
	for i, value := range d.common {
		if value == nil || l.has[i] {
			continue
		}
		l.has[i] = true
		l.rest = append(append(append(l.rest, `,"`...), lateMembers[i]...), `":`...)
		l.rest = append(l.rest, value...)
	}
}

// close ends the open entry.
func (l *detailList) close() {
	if l.open != "" {
		l.list = append(append(append(l.list, '"'), l.rest...), '}')
		l.open = ""
	}
}

// finish ends the list and returns it, nil when it has no entry.
func (l *detailList) finish() []byte {
	if len(l.list) == 0 {
		return nil
	}
	l.close()
	l.list = append(l.list, ']')
	return l.list
}
