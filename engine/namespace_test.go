package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/fake"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// naming is a family whose provider names a namespace for every call. It gives the name in a buffer that it writes
// over as soon as the event was taken, as a stream reader may. It notes what the engine gives back to it.
type naming struct {
	dialect.Family
	seen *namesSeen
}

type namesSeen struct {
	limits []uint32 // the largest output of the record that each reader was made from
	sent   []string // the namespace of each call that was encoded for a later request
}

func (f naming) NewReader(m dialect.ModelRecord) dialect.StreamReader {
	f.seen.limits = append(f.seen.limits, m.MaxOutput)
	return &namingReader{StreamReader: f.Family.NewReader(m)}
}

func (f naming) EncodePiece(b dialect.Block) ([]byte, error) {
	for _, p := range b.Parts {
		if b.Kind == dialect.BlockAnswer && p.Kind == dialect.AnswerToolCall {
			f.seen.sent = append(f.seen.sent, p.Namespace)
		}
	}
	return f.Family.EncodePiece(b)
}

type namingReader struct {
	dialect.StreamReader
	buffer []byte
}

func (r *namingReader) Feed(data []byte, emit func(dialect.Event)) error {
	return r.StreamReader.Feed(data, func(e dialect.Event) {
		if e.Kind != dialect.EventToolCallStart {
			emit(e)
			return
		}
		r.buffer = append(r.buffer[:0], "fingers"...)
		e.Namespace = r.buffer
		emit(e)
		copy(r.buffer, "-------")
	})
}

// namespaced are definitions whose models take their tools in namespaces.
type namespaced struct{ port.Definitions }

func (d namespaced) Model(ctx context.Context, ref port.ManifestRef, c port.ConnectionRef) (port.ModelRecord, error) {
	m, err := d.Definitions.Model(ctx, ref, c)
	m.Switches.ToolsAsNamespaces = true
	return m, err
}

// A call that names a namespace keeps it: in the journal, and in the next request, also after the bytes of the event
// were written over. Every reader is made for the largest output that its request states.
func TestACallKeepsItsNamespace(t *testing.T) {
	play(t, 2, time.Minute, []fake.Tool{looks(0)}, func(r *rig) func() {
		seen := &namesSeen{}
		r.wrap = func(f dialect.Family) dialect.Family { return naming{f, seen} }
		r.defs = func(d port.Definitions) port.Definitions { return namespaced{d} }
		r.add("a", 1, Hooks{})
		j := r.place(nil)
		check(r.script.Add(r.says("look>a"), r.says(allDone)))
		return func() {
			j.ended(core.OutcomeFinished)
			var kept []string
			for _, e := range j.entries() {
				if e.Kind != journal.KindAnswer {
					continue
				}
				m := must(journal.DecodeBody(e.Kind, e.Body)).(*journalv1.Answer)
				for _, p := range m.GetParts() {
					if c := p.GetToolCall(); c != nil {
						kept = append(kept, c.GetNamespace())
					}
				}
			}
			want := []string{"fingers"}
			if !slices.Equal(kept, want) || !slices.Equal(seen.sent, want) {
				t.Errorf("the journal keeps %q and the next request holds %q, want %q", kept, seen.sent, want)
			}
			var stated []uint32
			for _, q := range r.script.Requests() {
				stated = append(stated, q.MaxOutput)
			}
			if !slices.Equal(seen.limits, stated) {
				t.Errorf("the readers were made for %v, the requests state %v", seen.limits, stated)
			}
		}
	})
}
