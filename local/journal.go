package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/journal/mem"
	"github.com/veyraco/fingers/session"
)

// ErrOtherRun means that a journal of one run was asked to keep an entry of another.
var ErrOtherRun = errors.New("local: the journal belongs to another run")

// Journal is the journal of one local run (FG27, FP6): the store in memory, which the engine reads, and a
// session file, which stays for the person. It implements journal.Store and journal.Signals and is safe for use by
// any number of tasks.
//
// The rules of the file:
//
//   - What stands in it is the session that session.FromJournal makes of the accepted entries. The
//     entries of a turn come to its end with one write per journal entry; nothing is written again
//     while the run goes on in one process, so the cost of a turn does not grow with the run.
//   - Append returns nil only when the entry is in memory and its lines are in the file. After a
//     failed write, and when a newer epoch leaves out entries that are in the file already, the next append
//     makes the whole file anew beside the old one and puts it in its place. So the file never keeps half
//     a line of a run that goes on.
//   - The file is made by the first Append and must not exist before. A session that a run goes on
//     with is carried into the journal (session.Carry), and its file stays as it is. The model does not get
//     the carried entries from the journal: the host hands them over as blocks (session.Project).
//   - Nobody else may read the file: a conversation can hold secrets.
//
// The file is for reading and going on with the conversation, not for resuming the run: a run ends with
// its process. Close brings the file to the disk; until then a loss of power can cost its last lines.
type Journal struct {
	*mem.Store

	ref    journal.Ref
	sealer journal.Sealer
	object func(ctx context.Context, locator string) ([]byte, error)
	path   string

	mu    sync.Mutex // held while the file is written, so that its lines stay in order
	out   *session.Exporter
	last  journal.Pos // the last accepted entry that is in the file
	made  bool        // the file exists and is ours
	stale bool        // the file is not what the journal says
}

var (
	_ journal.SweptStore = (*Journal)(nil)
	_ journal.Signals    = (*Journal)(nil)
)

// NewJournal returns the empty journal of the run ref, whose session goes to the file path. s opens what the
// engine sealed. object returns the bytes that the journal names and does not hold, as for
// session.FromRunRecord; the engine stores them before it writes the entry. With a nil object, texts stand
// in their place, and an entry of session.CarryObjects with a picture is an error.
func NewJournal(rt core.Runtime, s journal.Sealer, ref journal.Ref, path string,
	object func(ctx context.Context, locator string) ([]byte, error)) *Journal {
	return &Journal{
		Store: mem.New(rt), ref: ref, sealer: s, object: object, path: path, out: session.NewExporter(ref, object),
	}
}

// Append implements journal.Store. An error after which the entry is in memory only is mended by the
// repeat that the engine makes, or by the next entry.
func (j *Journal) Append(ctx context.Context, ref journal.Ref, e journal.Entry) error {
	if ref != j.ref {
		return fmt.Errorf("%w: %s", ErrOtherRun, ref.Run)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.Store.Append(ctx, ref, e); err != nil {
		return err
	}
	if j.stale {
		return j.renew(ctx)
	}
	if !j.last.Before(e.Pos) {
		return nil // written before, or late from a copy that had lost the shard
	}
	plain, err := j.sealer.Open(ref.Org, ref, e.Pos, e.Kind, e.Body)
	if err != nil {
		j.stale = true
		return err
	}
	e.Body = plain
	next, err := follows(j.last, e)
	if err != nil {
		j.stale = true
		return err
	}
	if !next {
		return j.renew(ctx)
	}
	entries, err := j.out.Add(ctx, e)
	if err == nil {
		err = j.extend(j.out.Header(), entries)
	}
	if err != nil {
		j.stale = true
		return fmt.Errorf("local: the session file: %w", err)
	}
	j.last = e.Pos
	return nil
}

// follows reports whether an entry with a plain body comes directly after the accepted entry last: the next
// one of the same holder, or the open entry of a new holder that names last.
func follows(last journal.Pos, e journal.Entry) (bool, error) {
	if e.Pos.Number != last.Number+1 {
		return false, nil
	}
	if e.Kind != journal.KindOpen {
		return e.Pos.Epoch == last.Epoch, nil
	}
	body, err := journal.DecodeBody(e.Kind, e.Body)
	if err != nil {
		return false, err
	}
	named := body.(*journalv1.Open).GetLastAccepted()
	return named.GetEpoch() == uint32(last.Epoch) && named.GetNumber() == uint32(last.Number), nil
}

// extend writes entries to the end of the file. The first call makes the file.
func (j *Journal) extend(h session.Header, entries []session.Entry) error {
	var lines bytes.Buffer
	flags := os.O_WRONLY | os.O_APPEND
	if !j.made {
		flags |= os.O_CREATE | os.O_EXCL
		if err := session.Write(&lines, h, entries); err != nil {
			return err
		}
	} else {
		for _, e := range entries {
			lines.Write(e.Raw)
			lines.WriteByte('\n')
		}
	}
	if lines.Len() == 0 {
		return nil
	}
	f, err := os.OpenFile(j.path, flags, 0o600)
	if err != nil {
		return err
	}
	j.made = true
	_, err = f.Write(lines.Bytes())
	return errors.Join(err, f.Close())
}

// renew makes the file anew from the journal in memory.
func (j *Journal) renew(ctx context.Context) error {
	j.stale = true
	accepted, last, err := journal.Load(ctx, j.Store, j.sealer, j.ref)
	if err != nil {
		return err
	}
	out := session.NewExporter(j.ref, j.object)
	var entries []session.Entry
	for _, e := range accepted {
		more, err := out.Add(ctx, e)
		if err != nil {
			return fmt.Errorf("local: the session file: %w", err)
		}
		entries = append(entries, more...)
	}
	if j.made {
		err = j.replace(out.Header(), entries)
	} else {
		err = j.extend(out.Header(), entries)
	}
	if err != nil {
		return fmt.Errorf("local: the session file: %w", err)
	}
	j.out, j.last, j.stale = out, last, false
	return nil
}

// replace puts a new file in the place of the old one in one step.
func (j *Journal) replace(h session.Header, entries []session.Entry) error {
	f, err := os.CreateTemp(filepath.Dir(j.path), ".session-*") // only the user may read it
	if err != nil {
		return err
	}
	err = errors.Join(session.Write(f, h, entries), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), j.path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return nil
}

// Close implements journal.Store. It also brings the file to the disk.
func (j *Journal) Close(ctx context.Context, ref journal.Ref, closedAt time.Time) error {
	if ref != j.ref {
		return fmt.Errorf("%w: %s", ErrOtherRun, ref.Run)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.stale {
		if err := j.renew(ctx); err != nil {
			return err
		}
	}
	if j.made {
		f, err := os.OpenFile(j.path, os.O_WRONLY, 0)
		if err != nil {
			return fmt.Errorf("local: the session file: %w", err)
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			return fmt.Errorf("local: the session file: %w", err)
		}
	}
	return j.Store.Close(ctx, ref, closedAt)
}

// Drop implements journal.Store. It forgets the entries in memory; the session file belongs to the person
// and stays.
func (j *Journal) Drop(ctx context.Context, ref journal.Ref) error { return j.Store.Drop(ctx, ref) }
