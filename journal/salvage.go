package journal

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/veyraco/fingers/core"
)

// UnreadableFormat names the format of the second output of Salvage. docs/architecture/journal.md describes it.
const UnreadableFormat = "unreadable.v1"

// unreadableHeader is the first line of the entries that could not be read.
type unreadableHeader struct {
	Format  string `json:"format"`
	Org     string `json:"organization"`
	Run     string `json:"run"`
	Entries int    `json:"entries"`
	Cause   string `json:"cause"` // why the journal could not be packed
}

// unreadableEntry is one entry as the store had it. Body has its sealed bytes, unchanged.
type unreadableEntry struct {
	Epoch  core.Epoch  `json:"epoch"`
	Number core.Number `json:"number"`
	Kind   Kind        `json:"kind"`
	At     time.Time   `json:"at"`
	Body   []byte      `json:"body"`
}

// Salvage packs a journal that Pack refuses, so that nothing of it is left behind in the store: what can be read goes to
// record, as a complete runrecord.v1 of these entries, and every entry that cannot be read goes byte for byte to unread, as
// JSON lines behind a header with the cause. The header is written also when each entry can be read and only one is missing:
// it is then all that says so, because the format of a record has no place for it.
//
// An entry is left out only where the epoch rule surely rules it out: while the chain, followed backwards from its end, has
// no gap (Fold). Behind the first gap nobody knows any more what the next holder had accepted, so all that can be read stays.
//
// An entry cannot be read when its seal does not open (ErrSealed), which includes a key version that does not exist, or when
// it has no place in a record. Any other error, such as one of the store or of the key ring, ends Salvage: it may be gone the next time. The same journal and the same cause give
// the same bytes. A journal without entries is an ErrEmpty.
func Salvage(ctx context.Context, st Store, s Sealer, ref Ref, cause error, record, unread io.Writer) error {
	var all, lost []Entry
	if err := st.Read(ctx, ref, Pos{}, func(e Entry) error {
		if n := len(all); e.Pos.Number == 0 || e.Kind == 0 || n > 0 && !all[n-1].Pos.Before(e.Pos) {
			lost = append(lost, e)
		} else {
			all = append(all, e)
		}
		return nil
	}); err != nil {
		return err
	}
	if len(all)+len(lost) == 0 {
		return ErrEmpty
	}

	var kept []Entry // the last one first
	var want Pos     // the entry that comes next on the way back, while the chain has no gap
	whole := len(all) > 0
	if whole {
		want = all[len(all)-1].Pos
	}
	for _, e := range slices.Backward(all) {
		if err := ctx.Err(); err != nil {
			return err
		}
		plain, err := s.Open(ref.Org, ref, e.Pos, e.Kind, e.Body)
		readable := err == nil
		if err != nil && !errors.Is(err, ErrSealed) {
			return err
		}
		if !readable {
			lost = append(lost, e)
		}
		if whole && want.Before(e.Pos) {
			continue
		}
		if readable {
			e.Body = plain
			kept = append(kept, e)
		}
		if whole = whole && e.Pos == want && (readable || e.Kind != KindOpen); whole {
			want, err = before(e)
			whole = err == nil
		}
	}
	slices.Reverse(kept)
	slices.SortStableFunc(lost, func(a, b Entry) int {
		switch {
		case a.Pos.Before(b.Pos):
			return -1
		case b.Pos.Before(a.Pos):
			return 1
		}
		return 0
	})

	if err := writeUnreadable(unread, ref, cause, lost); err != nil {
		return err
	}
	return writeRecord(ctx, record, ref, kept, func(e Entry) ([]byte, error) { return e.Body, nil })
}

func writeUnreadable(w io.Writer, ref Ref, cause error, lost []Entry) error {
	out := bufio.NewWriter(w)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(unreadableHeader{
		Format: UnreadableFormat, Org: ref.Org.String(), Run: ref.Run.String(), Entries: len(lost), Cause: cause.Error(),
	}); err != nil {
		return err
	}
	for _, e := range lost {
		if err := enc.Encode(unreadableEntry{e.Pos.Epoch, e.Pos.Number, e.Kind, e.At.UTC(), e.Body}); err != nil {
			return err
		}
	}
	return out.Flush()
}
