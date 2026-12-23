// Package sse cuts the byte stream of a provider's answer into server-sent events. Both request families read their
// streams through it, so that the rules on line ends hold in one place (GR636, FG31).
//
// The package knows the framing only. What the data of an event means is the business of the family, and the JSON in
// it is not parsed here.
package sse

import (
	"bytes"
	"errors"
)

// Event is one server-sent event. Data is the "data" lines joined by "\n"; it is valid until the
// next call of Feed. Name is the "event" field, empty when the event has none.
type Event struct {
	Name string
	Data []byte
}

// MaxEvent is the largest event the splitter holds: its name, its data so far and the line that is being read,
// in bytes. Lines that are dropped do not add up.
const MaxEvent = 4 << 20

// ErrTooLong is returned when one event is larger than MaxEvent.
var ErrTooLong = errors.New("sse: event too long")

const (
	// byteOrderMark may stand once, at the start of a stream.
	byteOrderMark = "\ufeff"
	// keptNames is how many event names a splitter remembers. No family uses more.
	keptNames = 8
	// maxKeptName is the longest name it remembers, in bytes.
	maxKeptName = 64
)

// Splitter cuts a stream into events. The zero value is ready. It is not safe for two goroutines.
//
// A splitter serves one stream. Its result does not depend on where the stream is cut: the same bytes give the same
// events, the same error and the same Pending in one call of Feed or in many.
type Splitter struct {
	// data holds the data of the events emitted by the running call of Feed and, from open on, the data of the
	// unfinished event. During a call it only grows, so what was handed out stays as it is.
	data []byte
	open int
	name string // the name of the unfinished event
	some bool   // the unfinished event has a data line, which may be empty

	line []byte // the unfinished line, as far as it came in earlier chunks
	cr   bool   // a CR ended that line at the end of a chunk; an LF that follows belongs to it

	begun  bool // the first line of the stream is done
	failed bool // an event was too long; the splitter gives nothing more

	names    [keptNames]string // names seen before, so that an event costs no allocation
	nextName int               // where the next new name goes
}

// Feed takes the next bytes, cut at any place, and calls emit once per finished event, in order.
// A line ends with LF, CR LF or CR; a CR at the end of a chunk waits for the next chunk. Comment
// lines and the fields "id" and "retry" are dropped.
//
// An event ends with an empty line. One that has a name and no data is emitted too; one with neither is not. Feed
// does not keep chunk. After ErrTooLong every call returns ErrTooLong: a stream with a hole in it is of no use.
func (s *Splitter) Feed(chunk []byte, emit func(Event)) error {
	if s.failed {
		return ErrTooLong
	}
	// The events of the call before are out of use. What stays came with that call's chunk, so the moves of a
	// whole stream together are not longer than the stream.
	if s.open > 0 {
		s.data = s.data[:copy(s.data, s.data[s.open:])]
		s.open = 0
	}
	if s.cr && len(chunk) > 0 {
		s.cr = false
		if chunk[0] == '\n' {
			chunk = chunk[1:]
		}
		s.endLine(nil, emit)
	}
	ends := newLineEnds(chunk)
	for start := 0; start < len(chunk); {
		end := ends.next(start)
		part := chunk[start:end]
		// Checked before anything is kept, and for a part of a line as for the whole: the answer is the same for
		// every cut, because a line never gets shorter.
		if len(s.name)+len(s.data)-s.open+len(s.line)+len(part) > MaxEvent {
			*s = Splitter{failed: true}
			return ErrTooLong
		}
		if end == len(chunk) || chunk[end] == '\r' && end == len(chunk)-1 {
			s.line = append(s.line, part...)
			s.cr = end < len(chunk)
			return nil
		}
		next := end + 1
		if chunk[end] == '\r' && chunk[next] == '\n' {
			next++
		}
		s.endLine(part, emit)
		start = next
	}
	return nil
}

// lineEnds finds the ends of the lines in one piece of a stream.
//
// LF and CR are searched for apart, because bytes.IndexByte uses vector instructions and bytes.IndexAny goes byte by
// byte. Each of the two places is kept until the reading has passed it, so a byte is looked at once for LF and once for
// CR, however many lines the piece has. Without that, every line of a stream that never uses CR would search the rest
// of the piece for one.
type lineEnds struct {
	piece []byte
	// The first LF and the first CR that the reading has not passed; the length of the piece when there is none.
	lf, cr int
}

func newLineEnds(piece []byte) lineEnds {
	return lineEnds{piece: piece, lf: indexFrom(piece, 0, '\n'), cr: indexFrom(piece, 0, '\r')}
}

// next returns the place of the first LF or CR at start or behind it, and the length of the piece when there is none.
// start never goes back from one call to the next.
func (e *lineEnds) next(start int) int {
	if e.lf < start {
		e.lf = indexFrom(e.piece, start, '\n')
	}
	if e.cr < start {
		e.cr = indexFrom(e.piece, start, '\r')
	}
	return min(e.lf, e.cr)
}

// indexFrom returns the place of the first c at start or behind it, and the length of the piece when there is none.
func indexFrom(piece []byte, start int, c byte) int {
	if i := bytes.IndexByte(piece[start:], c); i >= 0 {
		return start + i
	}
	return len(piece)
}

// Pending reports whether bytes of an unfinished event are held: the stream ended inside an event.
//
// A comment that is not finished is no part of an event. A stream that ends with a single CR leaves its last line
// unfinished, because that CR waits. After ErrTooLong Pending reports true.
func (s *Splitter) Pending() bool {
	return s.failed || s.name != "" || s.some || len(s.line) > 0 && s.line[0] != ':'
}

// endLine finishes the unfinished line with its last part and reads it.
func (s *Splitter) endLine(part []byte, emit func(Event)) {
	if len(s.line) > 0 {
		s.line = append(s.line, part...)
		part = s.line
	}
	s.readLine(part, emit)
	s.line = s.line[:0]
}

// readLine reads one whole line without its end.
func (s *Splitter) readLine(line []byte, emit func(Event)) {
	if !s.begun {
		s.begun = true
		line = bytes.TrimPrefix(line, []byte(byteOrderMark))
	}
	if len(line) == 0 {
		s.endEvent(emit)
		return
	}
	field, value := line, []byte(nil)
	if colon := bytes.IndexByte(line, ':'); colon >= 0 {
		field, value = line[:colon], line[colon+1:]
		if len(value) > 0 && value[0] == ' ' {
			value = value[1:] // one space belongs to the format; a second one is data
		}
	}
	switch string(field) {
	case "event":
		s.name = s.keepName(value)
	case "data":
		if s.some {
			s.data = append(s.data, '\n')
		}
		s.some = true
		s.data = append(s.data, value...)
	}
}

// endEvent hands out the unfinished event, if there is one, and begins the next.
func (s *Splitter) endEvent(emit func(Event)) {
	// The capacity ends with the data, so that an append by the receiver cannot reach the next event.
	event := Event{Name: s.name, Data: s.data[s.open:len(s.data):len(s.data)]}
	found := s.name != "" || s.some
	s.name, s.some, s.open = "", false, len(s.data)
	if found {
		emit(event)
	}
}

// keepName returns name as a string and allocates only for a name the splitter does not remember.
func (s *Splitter) keepName(name []byte) string {
	for _, kept := range s.names {
		if kept == string(name) {
			return kept
		}
	}
	text := string(name)
	if len(text) <= maxKeptName {
		s.names[s.nextName] = text
		s.nextName = (s.nextName + 1) % keptNames
	}
	return text
}
