package journal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

// RecordFormat names the format of a packed run record (FP6). docs/architecture/journal.md
// describes it with one example for each type of line.
const RecordFormat = "runrecord.v1"

// The types of the lines of a record. The conversation is in message, tool_call,
// tool_result, approval and correction; a reader that wants only that may skip the rest.
const (
	lineMeta       = "meta"
	lineMessage    = "message"
	lineToolCall   = "tool_call"
	lineToolResult = "tool_result"
	lineApproval   = "approval"
	lineCorrection = "correction"
	lineCompaction = "compaction"
	lineClose      = "close"
)

// recordLine is one line of a record. The first line holds only Record. Every other line
// carries the position, kind and time of the entry it comes from, and one payload.
type recordLine struct {
	Type   string        `json:"type"`
	Record *recordHeader `json:"record,omitempty"`

	Epoch  core.Epoch  `json:"epoch,omitempty"`
	Number core.Number `json:"number,omitempty"`
	Kind   Kind        `json:"kind,omitempty"`
	At     *time.Time  `json:"at,omitempty"`
	// Lines is the number of lines of the entry, on each of them, so that a lost or repeated
	// line is noticed. It is left out when the entry has one line.
	Lines int `json:"lines,omitempty"`
	// Body is the whole plain body. It stands on the first line of an entry when the lines
	// alone do not give back every byte of it.
	Body []byte `json:"body,omitempty"`

	Open       *openPart       `json:"open,omitempty"`
	Answers    *answeredPark   `json:"answers,omitempty"`
	Message    *messagePart    `json:"message,omitempty"`
	ToolCall   *toolCallPart   `json:"tool_call,omitempty"`
	ToolResult *toolResultPart `json:"tool_result,omitempty"`
	Results    *resultsPart    `json:"results,omitempty"`
	Correction *correctionPart `json:"correction,omitempty"`
	Compaction *compactionPart `json:"compaction,omitempty"`
	Flags      *flagsPart      `json:"flags,omitempty"`
	Move       *movePart       `json:"move,omitempty"`
	Withdrawn  *withdrawnPart  `json:"withdrawn,omitempty"`
	Park       *parkPart       `json:"park,omitempty"`
	Session    *sessionPart    `json:"session,omitempty"`
	Close      *closePart      `json:"close,omitempty"`

	ScriptCalls *scriptCallsPart `json:"script_calls,omitempty"`

	// SDK and LoopStart are the content of entries of the reserved kinds 7 and 12. They are declared only so that a line
	// that has one is read and then refused by its kind, and not as a field that nobody knows.
	SDK       json.RawMessage `json:"sdk,omitempty"`
	LoopStart json.RawMessage `json:"loop_start,omitempty"`
}

// recordHeader is the payload of the first line.
type recordHeader struct {
	Format  string `json:"format"`
	Org     string `json:"organization"`
	Run     string `json:"run"`
	Entries int    `json:"entries"`
}

func (l *recordLine) pos() Pos { return Pos{Epoch: l.Epoch, Number: l.Number} }

// Pack writes the accepted entries of a run as one record, runrecord.v1 (FP6, RC85): JSON
// lines, in journal order, and nothing of what the epoch rule leaves out.
//
// The record is lossless. After the lines of an entry are made they are read back and
// compared with its body; when they differ in one byte, for example because a newer version
// wrote a field this one does not know, the first line of the entry also carries the body
// itself. So Unpack never depends on this version knowing every field.
//
// Pack holds plain text, and w receives plain text. NewRecordWriter compresses it, and whoever
// stores the record encrypts it (port.Objects does). A run without entries is an ErrEmpty.
func Pack(ctx context.Context, st Store, s Sealer, ref Ref, w io.Writer) error {
	accepted, _, err := loadSealed(ctx, st, s, ref)
	if err != nil {
		return err
	}
	if len(accepted) == 0 {
		return ErrEmpty
	}
	return writeRecord(ctx, w, ref, accepted, func(e Entry) ([]byte, error) { return openBody(s, ref, e) })
}

// writeRecord writes a record of the given entries. open returns the plain body of one of them, when its turn has come.
func writeRecord(ctx context.Context, w io.Writer, ref Ref, entries []Entry, open func(Entry) ([]byte, error)) error {
	out := bufio.NewWriter(w)
	header := recordLine{Type: lineMeta, Record: &recordHeader{
		Format:  RecordFormat,
		Org:     ref.Org.String(),
		Run:     ref.Run.String(),
		Entries: len(entries),
	}}
	if err := writeLines(out, []recordLine{header}); err != nil {
		return err
	}
	var lines bytes.Buffer
	var parked *answeredPark
	for _, e := range entries {
		err := ctx.Err()
		if err != nil {
			return err
		}
		if e.Body, err = open(e); err != nil {
			return err
		}
		lines.Reset()
		if parked, err = packEntry(&lines, e, parked); err != nil {
			return fmt.Errorf("journal: pack entry %s: %w", e.Pos, err)
		}
		if _, err := out.Write(lines.Bytes()); err != nil {
			return err
		}
	}
	return out.Flush()
}

// packEntry writes the lines of one entry whose body is plain. parked is the park for a
// person's answer that comes directly before the entry; the result is the same for the next
// one.
func packEntry(out *bytes.Buffer, e Entry, parked *answeredPark) (*answeredPark, error) {
	var lines []recordLine
	var waiting *answeredPark
	// A body that is not the message of its kind is carried as it is.
	if body, err := DecodeBody(e.Kind, e.Body); err == nil {
		lines = split(body)
		switch body := body.(type) {
		case *journalv1.Open:
			if parked != nil && body.GetReason() == journalv1.OpenReason_OPEN_REASON_RESUME {
				lines[0].Type, lines[0].Answers = lineApproval, parked
			}
		case *journalv1.Park:
			switch reason := body.GetReason(); reason {
			case uint32(core.ParkApproval), uint32(core.ParkAnswer), uint32(core.ParkNeedsApprovalAgain),
				uint32(core.ParkEarlierPayment):
				waiting = &answeredPark{Epoch: e.Pos.Epoch, Number: e.Pos.Number, Reason: reason}
			}
		}
	}
	if len(lines) == 0 {
		lines = []recordLine{{Type: lineMeta}}
	}
	at := e.At.UTC()
	for i := range lines {
		lines[i].Epoch, lines[i].Number, lines[i].Kind, lines[i].At = e.Pos.Epoch, e.Pos.Number, e.Kind, &at
		lines[i].Lines = statedLines(lines)
	}
	if err := writeLines(out, lines); err != nil {
		return nil, err
	}
	if back, err := readBack(out.Bytes()); err != nil || !bytes.Equal(back, e.Body) {
		lines[0].Body = e.Body
		out.Reset()
		if err := writeLines(out, lines); err != nil {
			return nil, err
		}
	}
	return waiting, nil
}

// statedLines returns what every line of an entry says in Lines.
func statedLines(lines []recordLine) int {
	if len(lines) == 1 {
		return 0
	}
	return len(lines)
}

// readBack returns the body that the lines of one entry give.
func readBack(text []byte) ([]byte, error) {
	in := newLineReader(bytes.NewReader(text))
	var lines []recordLine
	for {
		line, err := in.next()
		if errors.Is(err, io.EOF) {
			return join(lines)
		}
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
}

func writeLines(w io.Writer, lines []recordLine) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for i := range lines {
		if err := enc.Encode(&lines[i]); err != nil {
			return err
		}
	}
	return nil
}

// lineReader reads the lines of a record. A field it does not know is an error: ignoring
// it would lose a part of the record without a word.
type lineReader struct{ dec *json.Decoder }

func newLineReader(r io.Reader) lineReader {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	return lineReader{dec}
}

// next returns the next line, or io.EOF after the last one.
func (r lineReader) next() (recordLine, error) {
	var line recordLine
	err := r.dec.Decode(&line)
	return line, err
}

// Unpack is the reverse of Pack: it yields every accepted entry of the record in order, with
// the position, kind, time and plain body it had (FP6, RC78). The body is sealed anew with s,
// so its sealed bytes differ from those the journal held. r gives the record as it is stored,
// compressed or not (NewRecordReader).
//
// The record must belong to ref. A record that is cut off, that lost or repeats a line, or
// whose entries are not in order, is an ErrRecord; entries may have been yielded before that
// is found, so they count only when Unpack returns nil.
func Unpack(ctx context.Context, s Sealer, ref Ref, r io.Reader, yield func(Entry) error) error {
	in := newLineReader(NewRecordReader(r))
	first, err := in.next()
	if err != nil {
		return fmt.Errorf("%w: first line: %w", ErrRecord, err)
	}
	have, err := first.ref()
	if err != nil {
		return err
	}
	if have != ref {
		return fmt.Errorf("%w: it belongs to another run", ErrRecord)
	}

	var lines []recordLine // of the entry being read
	var last Pos
	count := 0
	finish := func() error {
		if len(lines) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		e, err := entryOf(lines)
		if err != nil {
			return err
		}
		if !last.Before(e.Pos) {
			return fmt.Errorf("%w: entry %s after %s", ErrRecord, e.Pos, last)
		}
		last, lines = e.Pos, lines[:0]
		count++
		if e.Body, err = s.Seal(ref.Org, ref, e.Pos, e.Kind, e.Body); err != nil {
			return err
		}
		return yield(e)
	}
	for {
		line, err := in.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: after entry %s: %w", ErrRecord, last, err)
		}
		if len(lines) > 0 && lines[0].pos() != line.pos() {
			if err := finish(); err != nil {
				return err
			}
		}
		lines = append(lines, line)
	}
	if err := finish(); err != nil {
		return err
	}
	if count != first.Record.Entries {
		return fmt.Errorf("%w: %d entries of %d", ErrRecord, count, first.Record.Entries)
	}
	return nil
}

// entryOf returns the entry that a group of lines stands for, with its body plain.
func entryOf(lines []recordLine) (Entry, error) {
	first := &lines[0]
	if first.Record != nil || first.Number == 0 || first.Kind == 0 || first.At == nil {
		return Entry{}, fmt.Errorf("%w: a line without position, kind or time", ErrRecord)
	}
	for i := range lines {
		if lines[i].Kind != first.Kind {
			return Entry{}, fmt.Errorf("%w: entry %s has two kinds", ErrRecord, first.pos())
		}
		if lines[i].Lines != statedLines(lines) {
			return Entry{}, fmt.Errorf("%w: entry %s has %d lines, and one of them says %d", ErrRecord, first.pos(), len(lines), max(lines[i].Lines, 1))
		}
	}
	plain, err := join(lines)
	if err != nil {
		return Entry{}, fmt.Errorf("%w at %s", err, first.pos())
	}
	return Entry{Pos: first.pos(), Kind: first.Kind, At: first.At.UTC(), Body: plain}, nil
}

// ref returns the run that a first line names.
func (l *recordLine) ref() (Ref, error) {
	if l.Type != lineMeta || l.Record == nil {
		return Ref{}, fmt.Errorf("%w: it does not begin with its header", ErrRecord)
	}
	if l.Record.Format != RecordFormat {
		return Ref{}, fmt.Errorf("%w: format %q", ErrRecord, l.Record.Format)
	}
	org, err := core.ParseID[core.OrgID](l.Record.Org)
	if err != nil {
		return Ref{}, fmt.Errorf("%w: organization: %w", ErrRecord, err)
	}
	run, err := core.ParseID[core.RunID](l.Record.Run)
	if err != nil {
		return Ref{}, fmt.Errorf("%w: run: %w", ErrRecord, err)
	}
	return Ref{Org: org, Run: run}, nil
}

// RecordRef tells whose record r is, for a reader that has only the record. rest gives the
// text of the whole record again, from its first byte, for Unpack.
func RecordRef(r io.Reader) (ref Ref, rest io.Reader, err error) {
	in := bufio.NewReader(NewRecordReader(r))
	text, err := in.ReadSlice('\n')
	if err != nil {
		return Ref{}, nil, fmt.Errorf("%w: first line: %w", ErrRecord, err)
	}
	text = bytes.Clone(text)
	line, err := newLineReader(bytes.NewReader(text)).next()
	if err != nil {
		return Ref{}, nil, fmt.Errorf("%w: first line: %w", ErrRecord, err)
	}
	if ref, err = line.ref(); err != nil {
		return Ref{}, nil, err
	}
	return ref, io.MultiReader(bytes.NewReader(text), in), nil
}
