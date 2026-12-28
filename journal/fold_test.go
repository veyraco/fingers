package journal_test

import (
	"errors"
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/veyraco/fingers/core"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/journal/mem"
)

const (
	start    = journalv1.OpenReason_OPEN_REASON_START
	resume   = journalv1.OpenReason_OPEN_REASON_RESUME
	takeover = journalv1.OpenReason_OPEN_REASON_TAKEOVER
)

// holder is one copy that believes it holds the run, with what it believes the journal is.
type holder struct {
	epoch   core.Epoch
	chain   []journal.Entry
	pending *journal.Entry // sent to the store, not confirmed
	opened  bool           // its open entry is stored
}

func (h *holder) last() journal.Pos {
	if len(h.chain) == 0 {
		return journal.Pos{}
	}
	return h.chain[len(h.chain)-1].Pos
}

// TestFoldGivesOneChain plays random schedules: copies take the run over, old copies go on
// writing because they do not know it yet, and any write may arrive much later or never.
// After every step the journal must give exactly the chain of the newest holder whose open
// entry is stored: what it read when it took over, and what it wrote since.
func TestFoldGivesOneChain(t *testing.T) {
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 7))
		st, sealer := mem.New(core.NewRuntime()), newSealer()
		var holders []*holder
		content := 0

		check := func(step int) []journal.Entry {
			var want []journal.Entry
			for _, h := range holders {
				if h.opened {
					want = h.chain
				}
			}
			got, last, err := journal.Load(t.Context(), st, sealer, refA)
			if err != nil {
				t.Fatalf("seed %d, step %d: %v", seed, step, err)
			}
			if diff := same(got, want); diff != "" {
				t.Fatalf("seed %d, step %d: %s", seed, step, diff)
			}
			if len(got) > 0 && last != got[len(got)-1].Pos {
				t.Fatalf("seed %d, step %d: last is %s", seed, step, last)
			}
			return got
		}
		issue := func(h *holder, kind journal.Kind, plain []byte) {
			content++
			h.pending = &journal.Entry{
				Pos:  journal.Pos{Epoch: h.epoch, Number: h.last().Number + 1},
				Kind: kind, At: day, Body: plain,
			}
		}

		for step := range 40 {
			switch n := rng.IntN(10); {
			case len(holders) == 0 || n == 0: // a new copy reads the journal and takes the run
				h := &holder{epoch: core.Epoch(len(holders) + 1), chain: append([]journal.Entry(nil), check(step)...)}
				issue(h, journal.KindOpen, encode(t, journal.KindOpen, openBody(h.last(), takeover)))
				holders = append(holders, h)
			case n < 6: // a write arrives, for some of them for the second time
				h := holders[rng.IntN(len(holders))]
				if h.pending == nil {
					continue
				}
				e := *h.pending
				sealed, err := sealer.Seal(refA.Org, refA, e.Pos, e.Kind, e.Body)
				if err != nil {
					t.Fatal(err)
				}
				e.Body = sealed
				for range 1 + rng.IntN(2) {
					if err := st.Append(t.Context(), refA, e); err != nil {
						t.Fatal(err)
					}
				}
				h.chain, h.opened, h.pending = append(h.chain, *h.pending), true, nil
			default: // a copy, old or new, writes the next entry
				h := holders[rng.IntN(len(holders))]
				if h.pending != nil {
					continue
				}
				if rng.IntN(6) == 0 { // the run was parked and goes on with the same copy
					issue(h, journal.KindOpen, encode(t, journal.KindOpen, openBody(h.last(), resume)))
				} else {
					issue(h, journal.KindFlags, encode(t, journal.KindFlags, &journalv1.Flags{Hosts: []string{strconv.Itoa(content)}}))
				}
			}
			check(step)
		}
	}
}

// The open entry of a holder in between arrives after a newer holder has read the journal
// without it. Number 2 then stands under two epochs, and only the open entry of the newest
// holder says which of them counts.
func TestFoldFollowsTheNewestHolder(t *testing.T) {
	flags := func(epoch core.Epoch, number core.Number) journal.Entry {
		return journal.Entry{Pos: journal.Pos{Epoch: epoch, Number: number}, Kind: journal.KindFlags}
	}
	open := func(epoch core.Epoch, number core.Number, last journal.Pos) journal.Entry {
		return journal.Entry{
			Pos: journal.Pos{Epoch: epoch, Number: number}, Kind: journal.KindOpen,
			Body: encode(t, journal.KindOpen, openBody(last, takeover)),
		}
	}
	got, last, err := foldList(
		open(1, 1, journal.Pos{}),
		flags(1, 2),
		flags(1, 3), // too late: holder 3 did not see it
		open(2, 2, journal.Pos{Epoch: 1, Number: 1}), // too late: holder 3 did not see it
		open(3, 3, journal.Pos{Epoch: 1, Number: 2}),
		flags(3, 4),
	)
	if err != nil {
		t.Fatal(err)
	}
	var at []journal.Pos
	for _, e := range got {
		at = append(at, e.Pos)
	}
	want := []journal.Pos{{Epoch: 1, Number: 1}, {Epoch: 1, Number: 2}, {Epoch: 3, Number: 3}, {Epoch: 3, Number: 4}}
	if len(at) != len(want) || last != want[3] {
		t.Fatalf("chain %v, last %s", at, last)
	}
	for i := range want {
		if at[i] != want[i] {
			t.Fatalf("chain %v, want %v", at, want)
		}
	}
}

func foldList(entries ...journal.Entry) ([]journal.Entry, journal.Pos, error) {
	return journal.Fold(func(yield func(journal.Entry) error) error {
		for _, e := range entries {
			if err := yield(e); err != nil {
				return err
			}
		}
		return nil
	})
}

func TestFoldRefusesABrokenChain(t *testing.T) {
	pos := func(epoch core.Epoch, number core.Number) journal.Pos {
		return journal.Pos{Epoch: epoch, Number: number}
	}
	entry := func(p journal.Pos) journal.Entry { return journal.Entry{Pos: p, Kind: journal.KindFlags} }
	open := func(p, last journal.Pos) journal.Entry {
		return journal.Entry{Pos: p, Kind: journal.KindOpen, Body: encode(t, journal.KindOpen, openBody(last, start))}
	}
	first := open(pos(1, 1), journal.Pos{})
	for name, entries := range map[string][]journal.Entry{
		"an entry is missing":                   {first, entry(pos(1, 2)), entry(pos(1, 4))},
		"the first entry is missing":            {entry(pos(1, 2))},
		"it begins without an open entry":       {entry(pos(1, 1))},
		"a new epoch without an open entry":     {first, entry(pos(2, 2))},
		"the named entry is missing":            {first, open(pos(2, 3), pos(1, 2))},
		"the named entry is not the one before": {first, entry(pos(1, 2)), open(pos(2, 3), pos(1, 1))},
		"an open entry names a later epoch":     {first, open(pos(2, 2), pos(3, 1))},
		"entries out of order":                  {first, entry(pos(1, 3)), entry(pos(1, 2))},
		"an entry comes twice":                  {first, first},
	} {
		if got, _, err := foldList(entries...); !errors.Is(err, journal.ErrChain) || got != nil {
			t.Errorf("%s: %d entries, %v", name, len(got), err)
		}
	}

	// The body of an open entry must be plain. A sealed one is noticed, never misread.
	sealed, err := newSealer().Seal(refA.Org, refA, first.Pos, first.Kind, first.Body)
	if err != nil {
		t.Fatal(err)
	}
	first.Body = sealed
	if _, _, err := foldList(first); !errors.Is(err, journal.ErrBody) {
		t.Errorf("a sealed open entry gave %v", err)
	}

	stop := errors.New("the store went away")
	if _, _, err := journal.Fold(func(func(journal.Entry) error) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("an error of the store gave %v", err)
	}
	if got, last, err := foldList(); got != nil || last != (journal.Pos{}) || err != nil {
		t.Errorf("no entries gave %v, %s, %v", got, last, err)
	}
}

// The mark of a lost part counts from the open entry that carries it until a close entry
// follows. An open entry without the mark does not take it back.
func TestLostPart(t *testing.T) {
	open := func(lost bool) journal.Entry {
		body := openBody(journal.Pos{}, takeover)
		body.LostPart = lost
		return journal.Entry{Kind: journal.KindOpen, Body: encode(t, journal.KindOpen, body)}
	}
	closing := journal.Entry{Kind: journal.KindClose}
	for name, c := range map[string]struct {
		entries []journal.Entry
		want    bool
	}{
		"no entries":                                     {nil, false},
		"an open entry without the mark":                 {[]journal.Entry{open(false)}, false},
		"a marked open entry":                            {[]journal.Entry{open(true)}, true},
		"a marked open entry, then one without the mark": {[]journal.Entry{open(true), open(false)}, true},
		"a marked open entry, then a close entry":        {[]journal.Entry{open(true), closing}, false},
	} {
		if got, err := journal.LostPart(c.entries); got != c.want || err != nil {
			t.Errorf("%s: %t, %v, want %t", name, got, err, c.want)
		}
	}
}

func TestSignalIsListedUntilASteerEntryNamesIt(t *testing.T) {
	b := newBook(t, refA)
	b.open(1, start)
	signals := []journal.Signal{
		{ID: [16]byte{3}, Kind: journal.SignalStop},
		{ID: [16]byte{1}, Kind: journal.SignalSteer, Body: []byte("first")},
		{ID: [16]byte{2}, Kind: journal.SignalSteer, Body: []byte("second")},
	}
	for _, s := range signals {
		if err := b.st.Put(t.Context(), refA, s); err != nil {
			t.Fatal(err)
		}
	}
	unapplied := func() string {
		t.Helper()
		listed, err := b.st.List(t.Context(), refA)
		if err != nil {
			t.Fatal(err)
		}
		accepted, _, err := journal.Load(t.Context(), b.st, b.sealer, refA)
		if err != nil {
			t.Fatal(err)
		}
		left, err := journal.Unapplied(listed, accepted)
		if err != nil {
			t.Fatal(err)
		}
		ids := ""
		for _, s := range left {
			ids += strconv.Itoa(int(s.ID[0]))
		}
		return ids
	}
	if got := unapplied(); got != "123" {
		t.Errorf("before any steer entry: %q", got)
	}
	named := func(ids ...byte) *journalv1.Steer {
		m := &journalv1.Steer{}
		for _, id := range ids {
			full := [16]byte{id}
			m.Signals = append(m.Signals, &journalv1.AppliedSignal{SignalId: full[:]})
		}
		return m
	}
	b.add(1, journal.KindSteer, named(1, 2))
	if got := unapplied(); got != "3" {
		t.Errorf("after two were applied: %q", got)
	}
	b.add(1, journal.KindSteer, named(3))
	if got := unapplied(); got != "" {
		t.Errorf("after all were applied: %q", got)
	}

	broken := encode(t, journal.KindSteer, &journalv1.Steer{Signals: []*journalv1.AppliedSignal{{SignalId: []byte{1}}}})
	if _, err := journal.Unapplied(nil, []journal.Entry{{Kind: journal.KindSteer, Body: broken}}); !errors.Is(err, journal.ErrBody) {
		t.Errorf("a signal id of one byte gave %v", err)
	}
}
