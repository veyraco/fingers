package journal

import (
	"context"
	"fmt"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

// Before reports whether p comes before q in the order of a journal: by epoch, then by number.
func (p Pos) Before(q Pos) bool {
	return p.Epoch < q.Epoch || p.Epoch == q.Epoch && p.Number < q.Number
}

// String returns the position as epoch/number, for logs and errors.
func (p Pos) String() string { return fmt.Sprintf("%d/%d", p.Epoch, p.Number) }

// Fold applies the epoch rule: from the entries of a journal, in the order Store.Read yields
// them, it returns the one chain that counts and the position of its last entry. A journal
// without entries gives no chain and the zero position.
//
// The bodies of the open entries must be plain, because the last accepted position stands
// in them; Fold looks at no other body and returns every entry as it came. Load does the
// opening.
//
// The newest open entry decides. The position it names is the end of what its holder had
// accepted, whatever is stored beyond it: a copy that lost the shard may write late, and even
// the open entry of a holder in between may arrive after a newer holder has read the
// journal. So the chain is followed backwards, from the last entry to the entry before it
// and from an open entry to the position it names. Everything that is not met on the way
// is no part of the run.
//
// A gap on the way is an ErrChain. A writer starts an entry only after the one before it is
// confirmed, so a gap means that confirmed entries are gone, and the run must not go on.
func Fold(yield func(func(Entry) error) error) (accepted []Entry, last Pos, err error) {
	var all []Entry
	err = yield(func(e Entry) error {
		if n := len(all); n > 0 && !all[n-1].Pos.Before(e.Pos) {
			return fmt.Errorf("%w: %s after %s", ErrChain, e.Pos, all[n-1].Pos)
		}
		all = append(all, e)
		return nil
	})
	if err != nil {
		return nil, Pos{}, err
	}
	if len(all) == 0 {
		return nil, Pos{}, nil
	}

	// The chain is gathered at the end of all, over entries already looked at.
	last = all[len(all)-1].Pos
	want, first := last, len(all)
	for i := len(all) - 1; ; i-- {
		for i >= 0 && want.Before(all[i].Pos) {
			i--
		}
		if i < 0 || all[i].Pos != want {
			return nil, Pos{}, fmt.Errorf("%w: entry %s is missing", ErrChain, want)
		}
		e := all[i]
		first--
		all[first] = e
		if want, err = before(e); err != nil {
			return nil, Pos{}, err
		}
		if want == (Pos{}) {
			return all[first:], last, nil
		}
	}
}

// before returns the position that e follows, or the zero position for the first entry.
func before(e Entry) (Pos, error) {
	if e.Kind != KindOpen {
		if e.Pos.Number <= 1 {
			return Pos{}, fmt.Errorf("%w: %s at %s has no open entry before it", ErrChain, e.Kind, e.Pos)
		}
		return Pos{Epoch: e.Pos.Epoch, Number: e.Pos.Number - 1}, nil
	}
	body, err := DecodeBody(KindOpen, e.Body)
	if err != nil {
		return Pos{}, fmt.Errorf("%w at %s", err, e.Pos)
	}
	named := body.(*journalv1.Open).GetLastAccepted()
	at := Pos{Epoch: core.Epoch(named.GetEpoch()), Number: core.Number(named.GetNumber())}
	if at.Number == 0 {
		at = Pos{}
	}
	if at.Number+1 != e.Pos.Number || !at.Before(e.Pos) {
		return Pos{}, fmt.Errorf("%w: the open entry %s names %s as the entry before it", ErrChain, e.Pos, at)
	}
	return at, nil
}

// Load reads a journal and returns its one chain with every body plain, and the position of
// its last entry: what a holder rebuilds a run from (FG27). A journal with an accepted entry of the reserved kind 12 is
// refused as a whole, before a body is opened: no part of it is run.
func Load(ctx context.Context, st Store, s Sealer, ref Ref) ([]Entry, Pos, error) {
	accepted, last, err := loadSealed(ctx, st, s, ref)
	if err != nil {
		return nil, Pos{}, err
	}
	for _, e := range accepted {
		if e.Kind == kindReserved {
			return nil, Pos{}, fmt.Errorf("%w at %s", errReserved, e.Pos)
		}
	}
	for i := range accepted {
		if accepted[i].Body, err = openBody(s, ref, accepted[i]); err != nil {
			return nil, Pos{}, err
		}
	}
	return accepted, last, nil
}

// LostPart reports whether a holder found that confirmed entries of the journal are gone, and the end of the attempt that
// this calls for is not written yet: an accepted open entry carries the mark, and no close entry is there. accepted are the
// entries of Load. Such a run must not go on, although what is left may read as a chain and end with an entry that is newer
// than the one that the row of the run names: that newer entry is the open entry of the cut off end, and no proof that
// nothing is missing.
func LostPart(accepted []Entry) (bool, error) {
	marked := false
	for _, e := range accepted {
		switch e.Kind {
		case KindClose:
			return false, nil
		case KindOpen:
			body, err := DecodeBody(e.Kind, e.Body)
			if err != nil {
				return false, fmt.Errorf("%w at %s", err, e.Pos)
			}
			marked = marked || body.(*journalv1.Open).GetLostPart()
		}
	}
	return marked, nil
}

// loadSealed is Load, but only the bodies of the open entries are plain.
func loadSealed(ctx context.Context, st Store, s Sealer, ref Ref) ([]Entry, Pos, error) {
	return Fold(func(yield func(Entry) error) error {
		return st.Read(ctx, ref, Pos{}, func(e Entry) error {
			if e.Kind == KindOpen {
				var err error
				if e.Body, err = s.Open(ref.Org, ref, e.Pos, e.Kind, e.Body); err != nil {
					return err
				}
			}
			return yield(e)
		})
	})
}

// openBody returns the plain body of an entry of loadSealed.
func openBody(s Sealer, ref Ref, e Entry) ([]byte, error) {
	if e.Kind == KindOpen {
		return e.Body, nil
	}
	return s.Open(ref.Org, ref, e.Pos, e.Kind, e.Body)
}

// Unapplied returns the signals that no steer entry of the journal names yet, in their order
// (S-072). The bodies of the steer entries must be plain, as Load returns them.
func Unapplied(signals []Signal, accepted []Entry) ([]Signal, error) {
	applied := map[[16]byte]bool{}
	for _, e := range accepted {
		if e.Kind != KindSteer {
			continue
		}
		body, err := DecodeBody(KindSteer, e.Body)
		if err != nil {
			return nil, fmt.Errorf("%w at %s", err, e.Pos)
		}
		for _, s := range body.(*journalv1.Steer).GetSignals() {
			if len(s.GetSignalId()) != 16 {
				return nil, fmt.Errorf("%w: signal id of %d bytes at %s", ErrBody, len(s.GetSignalId()), e.Pos)
			}
			applied[[16]byte(s.GetSignalId())] = true
		}
	}
	var open []Signal
	for _, s := range signals {
		if !applied[s.ID] {
			open = append(open, s)
		}
	}
	return open, nil
}
