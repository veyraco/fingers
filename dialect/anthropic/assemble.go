package anthropic

import (
	"bytes"
	"net"

	"github.com/veyraco/fingers/dialect"
)

// Assemble returns the sections "tools", "system" and "messages" as slices of the prefix and the pieces; an empty tools
// or system section is left out. No byte of them is copied.
//
// Two things in the messages depend on what follows, so they are done here and not in a piece:
//
//   - A system piece moves to the place right before the next answer, or to the end. The provider wants the results of a
//     call directly behind it, and a system message only behind a user message.
//   - With Prefix.MovingMark, a mark goes on the newest message when a user or the system wrote it, and one on the last
//     user message before the newest answer, where the request before this one had its newest. The provider looks only
//     20 blocks back from a mark for an earlier one, and a turn with many tool calls is longer. Both marks have the
//     provider's default lifetime (FG18): a request pays for them again and again, and a long one costs more. A mark that
//     would be the fifth is left out, the second of the two first.
//
// Empty pieces are passed over. A prefix of another family gives no section at all.
func (Family) Assemble(p dialect.Prefix, pieces [][]byte) dialect.Content {
	if p.Family != dialect.AnthropicMessages || len(p.Offsets) != 3 {
		return dialect.Content{}
	}
	tools, system, start := p.Bytes[:p.Offsets[1]], p.Bytes[p.Offsets[1]:p.Offsets[2]], p.Bytes[p.Offsets[2]:]
	messages := inOrder(pieces, len(start) == len(messagesStartEffort))

	newest, before := -1, -1
	if p.MovingMark {
		left := maxMarks - bytes.Count(p.Bytes[:p.Offsets[2]], []byte(markHead))
		for _, message := range messages {
			if isMarked(message) {
				left--
			}
		}
		newest, before = marksOf(messages, left)
	}

	mark, comma := []byte(plainMark), []byte{','}
	data := make(net.Buffers, 0, 2*len(messages)+6)
	data = append(data, start)
	for i, message := range messages {
		if i > 0 {
			data = append(data, comma)
		}
		if i == newest || i == before {
			place := len(message) - len(messageTail)
			data = append(data, message[:place:place], mark, message[place:])
		} else {
			data = append(data, message)
		}
	}
	data = append(data, []byte{']'})

	var c dialect.Content
	if len(tools) > 0 {
		c.Sections = append(c.Sections, dialect.Section{Name: dialect.SectionTools, Data: net.Buffers{tools}})
	}
	if len(system) > 0 {
		c.Sections = append(c.Sections, dialect.Section{Name: dialect.SectionSystem, Data: net.Buffers{system}})
	}
	c.Sections = append(c.Sections, dialect.Section{Name: dialect.SectionMessages, Data: data})
	return c
}

// inOrder returns the pieces in the order of the wire. The effort message before an answer is cut off when the model
// does not take it.
func inOrder(pieces [][]byte, effort bool) [][]byte {
	messages := make([][]byte, 0, len(pieces))
	var held [][]byte
	for _, piece := range pieces {
		switch {
		case len(piece) == 0:
		case isSystem(piece):
			held = append(held, piece)
		case isAnswer(piece):
			if !effort && hasHead(piece, effortHead) {
				piece = piece[bytes.Index(piece, []byte(effortTail))+len(effortTail)+1:]
			}
			messages = append(append(messages, held...), piece)
			held = held[:0]
		default:
			messages = append(messages, piece)
		}
	}
	return append(messages, held...)
}

// marksOf returns the places of the messages that get a moving mark, -1 for none. left is how many the request has room
// for.
func marksOf(messages [][]byte, left int) (newest, before int) {
	newest, before = -1, -1
	last := len(messages) - 1
	if left > 0 && last >= 0 && !isAnswer(messages[last]) && !isMarked(messages[last]) {
		newest = last
		left--
	}
	for last >= 0 && !isAnswer(messages[last]) {
		last--
	}
	for last--; last >= 0; last-- {
		if !hasHead(messages[last], userHead) {
			continue
		}
		if left > 0 && !isMarked(messages[last]) {
			before = last
		}
		break
	}
	return newest, before
}

func isAnswer(piece []byte) bool { return hasHead(piece, assistantHead) || hasHead(piece, effortHead) }

func isSystem(piece []byte) bool { return hasHead(piece, systemMsgHead) && !hasHead(piece, effortHead) }

// isMarked reports whether a message was encoded with a mark.
func isMarked(message []byte) bool {
	return hasTail(message, plainMark+messageTail) || hasTail(message, longMark+messageTail)
}

func hasHead(b []byte, head string) bool { return len(b) >= len(head) && string(b[:len(head)]) == head }

func hasTail(b []byte, tail string) bool {
	return len(b) >= len(tail) && string(b[len(b)-len(tail):]) == tail
}
