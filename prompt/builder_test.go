package prompt

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

const roomy = 1 << 20

// The order of FG17, with every part by its name.
func TestOrderOfARequest(t *testing.T) {
	b, _ := newBuilder(newHost(), roomy)
	ps := NewPieces(prefixOf(t, b, 1), []byte("memory core"))
	add(t, ps, say(dialect.BlockOrder, "order"), calls("c1"), results("c1"), say(dialect.BlockSteer, "steer"))
	want := []string{
		"tool bash deferred=false", "tool write deferred=false", "tool mail deferred=true", "tool notes deferred=true",
		"rules", "persona", "job", "skill index",
		"[mark 0s]",
		"skills of A", "apps of A", "tool index", "organization A", "workspace of A", "agent of A",
		"<1>memory core", "[mark 0s]",
		"<2>order", "<3> c1", "<4> c1=done", "<5>steer", "[moving mark]",
	}
	if got := strings.Split(sent(ps.Request(0)), "\n"); !slices.Equal(got, want) {
		t.Errorf("the request is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPrefixIsEncodedOnceForAllRuns(t *testing.T) {
	b, family := newBuilder(newHost(), roomy)
	got := make([]*Prefix, 20)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() { got[i], _ = b.Prefix(context.Background(), manifest(1), port.ConnectionRef{}) })
	}
	wg.Wait()
	for _, p := range got {
		if p == nil || p != got[0] {
			t.Fatal("two runs of one manifest have different prefixes")
		}
	}
	if n, _ := family.counts(); n != 1 {
		t.Errorf("the prefix was encoded %d times", n)
	}
	if got[0].Hash != got[0].Encoded.Hash {
		t.Error("the hash of the prefix is not that of its bytes")
	}
}

// The order in which a gateway lists its tools must not reach the bytes.
func TestToolOrderIsStable(t *testing.T) {
	h := newHost()
	b, _ := newBuilder(h, roomy)
	first := prefixOf(t, b, 1)
	slices.Reverse(h.catalogue.Core)
	slices.Reverse(h.catalogue.Deferred)
	again, _ := newBuilder(h, roomy)
	if second := prefixOf(t, again, 1); second.Hash != first.Hash {
		t.Errorf("another order of the catalogue gives other bytes:\n%s\n%s", first.Encoded.Bytes, second.Encoded.Bytes)
	}
}

func TestToolForms(t *testing.T) {
	many := make([]string, 41)
	for i := range many {
		many[i] = "tool" + string(rune('A'+i))
	}
	deferred, pair := []string{"bash", "write", "mail", "notes"}, []string{"bash", "write", "run", "search"}
	for name, c := range map[string]struct {
		change func(*host)
		form   ToolForm
		names  []string // nil: not compared
		fails  bool
	}{
		"deferred":                     {func(*host) {}, Deferred, deferred, false},
		"no deferred definitions":      {func(h *host) { h.model.DeferredTools = false }, GeneralPair, pair, false},
		"40 deferred tools":            {func(h *host) { h.catalogue.Deferred = tools(many[:40]...) }, Deferred, nil, false},
		"more than 40 deferred tools":  {func(h *host) { h.catalogue.Deferred = tools(many...) }, GeneralPair, pair, false},
		"more than the record allows":  {func(h *host) { h.model.DeferredMaxTools = 1 }, GeneralPair, pair, false},
		"more bytes than 120,000":      {func(h *host) { h.catalogue.Deferred[0].Schema = make([]byte, 120_000) }, GeneralPair, pair, false},
		"as many as a request takes":   {func(h *host) { h.model.DeferredTools, h.model.ToolsPerRequest = false, 4 }, GeneralPair, pair, false},
		"more than a request takes":    {func(h *host) { h.model.DeferredTools, h.model.ToolsPerRequest = false, 3 }, 0, nil, true},
		"deferred ones do not count":   {func(h *host) { h.model.ToolsPerRequest = 2 }, Deferred, deferred, false},
		"one name twice":               {func(h *host) { h.catalogue.Deferred[0].Name = "bash" }, 0, nil, true},
		"no way to the deferred tools": {func(h *host) { h.model.DeferredTools, h.catalogue.Run.Name = false, "" }, 0, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost()
			c.change(h)
			b, _ := newBuilder(h, roomy)
			p, err := b.Prefix(context.Background(), manifest(1), port.ConnectionRef{})
			if (err != nil) != c.fails {
				t.Fatalf("the error is %v", err)
			}
			if err == nil && (p.Form != c.form || c.names != nil && !slices.Equal(p.ToolNames, c.names)) {
				t.Errorf("form %d with %v, want %d with %v", p.Form, p.ToolNames, c.form, c.names)
			}
		})
	}
}

// Two organizations have the same bytes up to the first mark, and no memory in common.
func TestOrganizationsShareNothingBehindTheFirstMark(t *testing.T) {
	b, _ := newBuilder(newHost(), roomy)
	one, two := prefixOf(t, b, 1).Encoded, prefixOf(t, b, 2).Encoded
	if string(one.Bytes[:one.Mark]) != string(two.Bytes[:two.Mark]) {
		t.Error("the shared part differs between two organizations")
	}
	if strings.Contains(string(one.Bytes[:one.Mark]), " A") || strings.Contains(string(two.Bytes), " A\n") {
		t.Error("text of organization A is where another organization has it")
	}

	other := manifest(1)
	other.Org[0] = 9 // the same manifest hash
	p, err := b.Prefix(context.Background(), other, port.ConnectionRef{})
	if err != nil {
		t.Fatal(err)
	}
	if mine := prefixOf(t, b, 1); p == mine || &p.Encoded.Bytes[0] == &mine.Encoded.Bytes[0] {
		t.Error("two organizations hold the same memory")
	}
}

func TestStablePartsOutOfOrderAreRefused(t *testing.T) {
	swapped := everyPart("A")
	swapped.Parts[1], swapped.Parts[2] = swapped.Parts[2], swapped.Parts[1]
	leaking := everyPart("A")
	leaking.Shared = 5
	outside := everyPart("A")
	outside.Shared = 10
	for name, parts := range map[string]dialect.StableParts{"swapped": swapped, "leaking": leaking, "outside": outside} {
		h := newHost()
		h.parts[[32]byte{1}] = parts
		b, _ := newBuilder(h, roomy)
		if _, err := b.Prefix(context.Background(), manifest(1), port.ConnectionRef{}); err == nil {
			t.Errorf("%s: the parts were accepted", name)
		}
	}
}

func TestAFailureIsNotKept(t *testing.T) {
	h := newHost()
	b, _ := newBuilder(h, roomy)
	h.fail = errors.New("not there")
	if _, err := b.Prefix(context.Background(), manifest(1), port.ConnectionRef{}); !errors.Is(err, h.fail) {
		t.Errorf("the error is %v", err)
	}
	h.fail = nil
	h.catalogue.Deferred[0].Name = "bash"
	if _, err := b.Prefix(context.Background(), manifest(1), port.ConnectionRef{}); err == nil {
		t.Error("two tools of one name were accepted")
	}
	h.catalogue.Deferred[0].Name = "notes"
	prefixOf(t, b, 1)
}

func TestEvictionLeavesThePrefixesOfLiveRuns(t *testing.T) {
	h := newHost()
	b, family := newBuilder(h, 0) // nothing is kept for later
	live := NewPieces(prefixOf(t, b, 1), nil)
	add(t, live, say(dialect.BlockOrder, "order"))
	before := sent(live.Request(0))
	prefixOf(t, b, 2)
	for range 3 {
		runtime.GC()
	}
	if p := prefixOf(t, b, 1); p != live.prefix {
		t.Error("a run lost its prefix, and a second copy was made")
	}
	if n, _ := family.counts(); n != 2 {
		t.Errorf("%d prefixes were encoded, want 2", n)
	}
	if sent(live.Request(0)) != before {
		t.Error("the bytes of a live run changed")
	}
	runtime.KeepAlive(live)
}

func TestTheCacheKeepsItsBound(t *testing.T) {
	h := newHost()
	h.parts[[32]byte{3}] = everyPart("C")
	sizing, _ := newBuilder(h, roomy)
	size := prefixOf(t, sizing, 1).size()
	b, _ := newBuilder(h, 2*size) // room for two
	prefixOf(t, b, 1)
	prefixOf(t, b, 2)
	prefixOf(t, b, 1) // so 2 is the one that was not used for the longest time
	prefixOf(t, b, 3)
	kept := map[byte]bool{}
	for key, s := range b.cache.slots {
		if s.kept != nil {
			kept[key.manifest[0]] = true
		}
	}
	if len(kept) != 2 || !kept[1] || !kept[3] || b.cache.held != 2*size {
		t.Errorf("the cache keeps %v with %d bytes, want 1 and 3 with %d", kept, b.cache.held, 2*size)
	}
}

func TestLongLifetime(t *testing.T) {
	marks := func(ps *Pieces, gap time.Duration) string {
		text := sent(ps.Request(gap))
		return strings.Join([]string{
			map[bool]string{true: "long"}[strings.Count(text, mark(time.Hour)) == 2],
			map[bool]string{true: "default"}[strings.Count(text, mark(0)) == 2],
		}, "")
	}
	b, family := newBuilder(newHost(), roomy)
	p := prefixOf(t, b, 1)
	for gap, want := range map[time.Duration]string{
		0: "default", 5*time.Minute - 1: "default", 5 * time.Minute: "long", time.Hour: "long", time.Hour + 1: "default",
	} {
		if got := marks(NewPieces(p, []byte("core")), gap); got != want {
			t.Errorf("after a gap of %s the marks are %q, want %q", gap, got, want)
		}
	}
	if n, _ := family.counts(); n != 2 {
		t.Errorf("the prefix was encoded %d times, want once for each lifetime", n)
	}

	// The first request decides, until a compaction.
	ps := NewPieces(p, []byte("core"))
	for i, step := range []struct {
		gap  time.Duration
		want string
	}{{0, "default"}, {10 * time.Minute, "default"}} {
		if got := marks(ps, step.gap); got != step.want {
			t.Errorf("request %d: the marks are %q, want %q", i, got, step.want)
		}
	}
	if err := ps.Reset(nil); err != nil {
		t.Fatal(err)
	}
	if got := marks(ps, 10*time.Minute); got != "long" {
		t.Errorf("after a compaction the marks are %q", got)
	}
	if got := marks(ps, 0); got != "long" {
		t.Errorf("the lifetime changed during a run to %q", got)
	}

	// A provider without a long lifetime.
	h := newHost()
	h.model.CacheLong = 0
	b, _ = newBuilder(h, roomy)
	if got := marks(NewPieces(prefixOf(t, b, 1), []byte("core")), 10*time.Minute); got != "default" {
		t.Errorf("without a long lifetime the marks are %q", got)
	}
}
