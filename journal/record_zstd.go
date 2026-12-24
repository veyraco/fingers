package journal

import (
	"bufio"
	"errors"
	"io"

	"github.com/veyraco/fingers/journal/internal/zstd"
)

// recordFrame is the most of the text of a record that one frame holds (guess, docs/architecture/limits-and-clock.md).
const recordFrame = 1 << 20

// NewRecordWriter returns a writer that compresses the text of a record into w: Zstandard frames of at most 1 MiB of text
// each, none of which needs another to be read. What it writes depends on the text alone, so packing a run again gives the
// same bytes. Close writes the last frame; it does not close w.
func NewRecordWriter(w io.Writer) io.WriteCloser { return &recordWriter{out: w} }

type recordWriter struct {
	out         io.Writer
	text, frame []byte
	encoder     zstd.Encoder
	err         error // the first one; nothing is written after it
}

func (w *recordWriter) Write(p []byte) (n int, err error) {
	for len(p) > 0 && w.err == nil {
		take := min(len(p), recordFrame-len(w.text))
		w.text = append(w.text, p[:take]...)
		p, n = p[take:], n+take
		if len(w.text) == recordFrame {
			w.flush()
		}
	}
	return n, w.err
}

func (w *recordWriter) flush() {
	if w.err != nil || len(w.text) == 0 {
		return
	}
	if w.frame, w.err = w.encoder.AppendFrame(w.frame[:0], w.text); w.err == nil {
		_, w.err = w.out.Write(w.frame)
	}
	w.text = w.text[:0]
}

// Close implements io.Closer.
func (w *recordWriter) Close() error {
	w.flush()
	return w.err
}

// NewRecordReader returns the text of a record whose stored bytes r gives: the frames of NewRecordWriter, or the text itself
// of a record that was stored before records were compressed. The first four bytes tell the two apart. Unpack and RecordRef
// use it, so they take either.
func NewRecordReader(r io.Reader) io.Reader { return &recordReader{in: bufio.NewReader(r)} }

type recordReader struct {
	in           *bufio.Reader
	known, plain bool
	text         []byte // of the frame that is being read
}

func (r *recordReader) Read(p []byte) (int, error) {
	if !r.known {
		head, err := r.in.Peek(4)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		r.known, r.plain = true, len(head) == 0 && !zstd.IsFrame(head) // PROOF
	}
	if r.plain {
		return r.in.Read(p)
	}
	for len(r.text) == 0 {
		frame, err := zstd.ReadFrame(r.in, recordFrame)
		if err != nil {
			return 0, err
		}
		if r.text, err = zstd.Decode(frame, recordFrame); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.text)
	r.text = r.text[n:]
	return n, nil
}
