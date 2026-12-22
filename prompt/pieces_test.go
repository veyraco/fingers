package prompt

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
)

func newRun(t *testing.T) (*Pieces, *toy) {
	b, family := newBuilder(newHost(), roomy)
	return NewPieces(prefixOf(t, b, 1), []byte("memory core")), family
}

// A later request has every byte of the one before it, up to its moving mark, whatever was added.
func TestRequestsOnlyGrowAtTheEnd(t *testing.T) {
	ps, family := newRun(t)
	add(t, ps, say(dialect.BlockOrder, "order"))
	before := strings.TrimSuffix(sent(ps.Request(0)), "[moving mark]")
	for i, blocks := range [][]dialect.Block{
		{calls("c1", "c2"), results("c1", "c2")},
		{say(dialect.BlockSteer, "steer")},
		{LimitNotice(TurnLimit, 80)},
		{calls("c3"), say(dialect.BlockSteer, "while the tool runs"), results("c3")},
		{{Kind: dialect.BlockSystem, System: dialect.SystemChange{Sections: []dialect.PromptSection{{Name: "cwd", Removed: true}}}}},
		{calls("c4"), results("c4")},
	} {
		add(t, ps, blocks...)
		now := strings.TrimSuffix(sent(ps.Request(0)), "[moving mark]")
		if !strings.HasPrefix(now, before) || now == before {
			t.Fatalf("request %d does not continue the one before it:\n%s\n---\n%s", i+2, before, now)
		}
		if ps.Bytes() != len(now) {
			t.Errorf("Bytes is %d, and the request has %d", ps.Bytes(), len(now))
		}
		before = now
	}
	if !strings.Contains(before, "<3> c3\n<4> c3=done\n<5>while the tool runs\n") {
		t.Errorf("the steer does not stand behind the results:\n%s", before)
	}
	if _, n := family.counts(); n != 12 { // the memory core and eleven blocks
		t.Errorf("%d pieces were encoded, want each block once", n)
	}
}

func TestARequestCopiesNoText(t *testing.T) {
	ps, _ := newRun(t)
	add(t, ps, say(dialect.BlockOrder, "order"), calls("c1"), results("c1"))
	data := ps.Request(0).Sections[0].Data
	if &data[0][0] != &ps.prefix.Encoded.Bytes[0] {
		t.Error("the prefix was copied")
	}
	for i, piece := range ps.log.pieces {
		if &data[i+1][0] != &piece[0] {
			t.Errorf("piece %d was copied", i)
		}
	}
}

// GR607: while a tool runs, nobody may write that its call has no result.
func TestAnAnswerWaitsForItsResults(t *testing.T) {
	ps, _ := newRun(t)
	add(t, ps, say(dialect.BlockOrder, "order"), calls("c1", "c2"), results("c2"), say(dialect.BlockSteer, "steer"))
	if got := ps.Waiting(); !slices.Equal(got, []string{"c1"}) {
		t.Errorf("the run waits for %v", got)
	}
	if c := ps.Request(0); len(c.Sections) != 0 {
		t.Errorf("there is a request before the results: %s", sent(c))
	}
	if err := ps.Add(results("c2")); err == nil {
		t.Error("a second result for one call was accepted")
	}
	add(t, ps, results("c1"))
	text := sent(ps.Request(0))
	if len(ps.Waiting()) != 0 || strings.Contains(text, texts.Get("dialect/no_result.txt")) || !strings.Contains(text, "c1=done") {
		t.Errorf("the request after the results is\n%s", text)
	}
	if err := ps.Add(dialect.Block{Kind: dialect.BlockResults}); err == nil {
		t.Error("a results block without a result was accepted")
	}
}

// A provider refuses a message between a call and its result. What came while the tools ran stands behind all results.
func TestResultsStandRightBehindTheirAnswer(t *testing.T) {
	steer, notice := say(dialect.BlockSteer, "steer"), say(dialect.BlockNotice, "notice")
	system := say(dialect.BlockSystem, "system")
	for name, c := range map[string]struct {
		blocks []dialect.Block
		want   string // the pieces behind the memory core
	}{
		"one steer": {
			[]dialect.Block{calls("c1"), steer, results("c1")},
			"<3> c1\n<4> c1=done\n<5>steer\n",
		},
		"results in two blocks": {
			[]dialect.Block{calls("c1", "c2"), results("c2"), steer, results("c1"), notice},
			"<3> c1 c2\n<4> c2=done\n<4> c1=done\n<5>steer\n<6>notice\n",
		},
		"several blocks keep their order": {
			[]dialect.Block{calls("c1", "c2"), notice, results("c1"), system, steer, results("c2")},
			"<3> c1 c2\n<4> c1=done\n<4> c2=done\n<6>notice\n<8>system\n<5>steer\n",
		},
		"an earlier turn stays": {
			[]dialect.Block{calls("c1"), results("c1"), steer, calls("c2"), notice, results("c2")},
			"<3> c1\n<4> c1=done\n<5>steer\n<3> c2\n<4> c2=done\n<6>notice\n",
		},
	} {
		h := newHost()
		h.model.Switches.SystemInMessages = true
		b, _ := newBuilder(h, roomy)
		added, reset := NewPieces(prefixOf(t, b, 1), nil), NewPieces(prefixOf(t, b, 1), nil)
		add(t, added, c.blocks...)
		if err := reset.Reset(c.blocks); err != nil {
			t.Fatal(err)
		}
		if got := string(bytes.Join(added.log.pieces, nil)); got != c.want {
			t.Errorf("%s: the pieces are\n%s\nwant\n%s", name, got, c.want)
		}
		if got := string(bytes.Join(reset.log.pieces, nil)); got != c.want {
			t.Errorf("%s: after Reset the pieces are\n%s\nwant\n%s", name, got, c.want)
		}
	}
}

// An old call that a later answer left behind gets the recorded text.
func TestACallThatNobodyAnswersIsRepaired(t *testing.T) {
	ps, _ := newRun(t)
	add(t, ps, calls("c1"), calls("c2"), results("c2"))
	if text := sent(ps.Request(0)); !strings.Contains(text, "c1="+texts.Get("dialect/no_result.txt")) {
		t.Errorf("the request is\n%s", text)
	}
}

func TestResetKeepsPrefixAndMemory(t *testing.T) {
	ps, _ := newRun(t)
	add(t, ps, say(dialect.BlockOrder, "old"))
	old := sent(ps.Request(0))
	stable, _, _ := strings.Cut(old, "<2>")
	if err := ps.Reset([]dialect.Block{say(dialect.BlockSummary, "summary"), say(dialect.BlockSummary, "refuse")}); !errors.Is(err, errToy) {
		t.Fatalf("the error is %v", err)
	}
	if sent(ps.Request(0)) != old {
		t.Error("a failed Reset changed the request")
	}
	if err := ps.Reset([]dialect.Block{say(dialect.BlockSummary, "summary")}); err != nil {
		t.Fatal(err)
	}
	if got, want := sent(ps.Request(0)), stable+"<7>summary\n[moving mark]"; got != want {
		t.Errorf("the request is\n%s\nwant\n%s", got, want)
	}
}

func TestErrorsLeaveThePiecesAsTheyWere(t *testing.T) {
	ps, _ := newRun(t)
	add(t, ps, say(dialect.BlockOrder, "order"))
	before := sent(ps.Request(0))
	if err := ps.Add(say(dialect.BlockSteer, "refuse")); !errors.Is(err, errToy) {
		t.Errorf("the error is %v", err)
	}
	if err := ps.Add(say(dialect.BlockMemory, "another core")); !errors.Is(err, ErrMemoryBlock) {
		t.Errorf("a second memory core gives %v", err)
	}
	if sent(ps.Request(0)) != before {
		t.Error("a refused block changed the request")
	}

	// The results would go in front of the refused steer.
	add(t, ps, calls("c1"), say(dialect.BlockSteer, "refuse"))
	if err := ps.Add(results("c1")); !errors.Is(err, errToy) {
		t.Errorf("the error is %v", err)
	}
	last := ps.log.blocks[len(ps.log.blocks)-1]
	if !slices.Equal(ps.Waiting(), []string{"c1"}) || last.Kind != dialect.BlockSteer {
		t.Errorf("after refused results the run waits for %v, and its last block has kind %d", ps.Waiting(), last.Kind)
	}

	b, _ := newBuilder(newHost(), roomy)
	broken := NewPieces(prefixOf(t, b, 1), []byte("refuse"))
	if err := broken.Add(say(dialect.BlockOrder, "order")); !errors.Is(err, errToy) {
		t.Errorf("the error of the memory core is %v", err)
	}
	if len(broken.Request(0).Sections) != 0 {
		t.Error("there is a request without the memory core that the run recorded")
	}
}

// FG25: a run whose memory was late starts without it, and then there is nothing to mark.
func TestWithoutMemoryThereIsOneStableMark(t *testing.T) {
	b, _ := newBuilder(newHost(), roomy)
	ps := NewPieces(prefixOf(t, b, 1), nil)
	add(t, ps, say(dialect.BlockOrder, "order"))
	if text := sent(ps.Request(0)); strings.Count(text, mark(0)) != 1 || strings.Contains(text, "<1>") {
		t.Errorf("the request is\n%s", text)
	}
}

// A resumed run rebuilds its request from the blocks: the same bytes.
func TestResumedRunHasTheSameBytes(t *testing.T) {
	blocks := []dialect.Block{
		say(dialect.BlockOrder, "order"), calls("c1"), say(dialect.BlockSteer, "steer"), results("c1"), calls("c2"), results("c2"),
	}
	first, _ := newRun(t)
	add(t, first, blocks...)
	second, _ := newRun(t)
	if err := second.Reset(blocks); err != nil {
		t.Fatal(err)
	}
	if a, b := sent(first.Request(0)), sent(second.Request(0)); a != b {
		t.Errorf("a resumed run sends\n%s\nand the first one sent\n%s", b, a)
	}
}

// A provider gets a system change in the form it takes, and the prefix stays as it is.
func TestSystemChanges(t *testing.T) {
	change := dialect.Block{Kind: dialect.BlockSystem, System: dialect.SystemChange{
		Sections: []dialect.PromptSection{{Name: "cwd", Removed: true}}, ToolsAdded: tools("grep"),
	}}
	onlyTools := dialect.Block{Kind: dialect.BlockSystem, System: dialect.SystemChange{ToolsAdded: tools("grep")}}
	text := `Removed system prompt section "cwd".`
	for name, c := range map[string]struct {
		switches dialect.Switches
		want     string // the pieces behind the memory core
	}{
		"takes neither": {dialect.Switches{}, "<6>" + text + "\n"},
		"takes tools":   {dialect.Switches{ToolsInMessages: true}, "<6>" + text + "\n"},
		"takes text":    {dialect.Switches{SystemInMessages: true}, "<8>" + text + "\n"},
		"takes both":    {dialect.Switches{SystemInMessages: true, ToolsInMessages: true}, "<8>" + text + "\n<8>\n"},
	} {
		h := newHost()
		h.model.Switches = c.switches
		b, _ := newBuilder(h, roomy)
		ps := NewPieces(prefixOf(t, b, 1), nil)
		add(t, ps, change, onlyTools)
		if got := string(bytes.Join(ps.log.pieces, nil)); got != c.want {
			t.Errorf("%s: the pieces are %q, want %q", name, got, c.want)
		}
	}
}

// A model gets words for images it cannot see, and never the reasoning of another model.
func TestAModelGetsWhatItCanRead(t *testing.T) {
	image := []dialect.ContentPart{{Kind: dialect.ContentImage, Image: dialect.ImageRef{Data: []byte("pixels")}}}
	screenshot := dialect.Block{Kind: dialect.BlockResults, Results: []dialect.CallResult{{CallID: "c1", Content: image}}}
	for name, c := range map[string]struct {
		blocks []dialect.Block
		want   string // the last piece
	}{
		"order":       {[]dialect.Block{{Kind: dialect.BlockOrder, Content: image}}, "<2> " + texts.Get("dialect/image_omitted_user.txt") + "\n"},
		"tool result": {[]dialect.Block{calls("c1"), screenshot}, "<4> c1=" + texts.Get("dialect/image_omitted_tool.txt") + "\n"},
	} {
		ps, _ := newRun(t) // its model takes no images
		add(t, ps, c.blocks...)
		if got := string(ps.log.pieces[len(ps.log.pieces)-1]); got != c.want {
			t.Errorf("%s: the piece is %q, want %q", name, got, c.want)
		}
	}

	answer := calls("c1")
	answer.Parts = append([]dialect.AnswerPart{
		{Kind: dialect.AnswerReasoning, Text: []byte("thought")}, {Kind: dialect.AnswerText, Text: []byte("text")},
	}, answer.Parts...)
	blocks := []dialect.Block{say(dialect.BlockOrder, "order"), answer, results("c1")}
	first, _ := newRun(t)
	add(t, first, blocks...)
	if text := sent(first.Request(0)); !strings.Contains(text, "<3> thought text c1\n") {
		t.Errorf("the model that wrote the reasoning gets\n%s", text)
	}
	h := newHost()
	h.model.Model = "small"
	b, _ := newBuilder(h, roomy)
	second := NewPieces(prefixOf(t, b, 1), []byte("memory core"))
	if err := second.Reset(blocks); err != nil {
		t.Fatal(err)
	}
	if text := sent(second.Request(0)); strings.Contains(text, "thought") || !strings.Contains(text, "<3> text c1\n") {
		t.Errorf("another model gets\n%s", text)
	}
}

func TestImageBytesAreNotKept(t *testing.T) {
	h := newHost()
	h.model.Images = true
	b, _ := newBuilder(h, roomy)
	ps := NewPieces(prefixOf(t, b, 1), nil)
	order := dialect.Block{Kind: dialect.BlockOrder, Content: []dialect.ContentPart{
		{Kind: dialect.ContentImage, Image: dialect.ImageRef{Data: []byte("pixels")}},
	}}
	add(t, ps, order)
	if !strings.Contains(sent(ps.Request(0)), "pixels") {
		t.Error("the image is not in the request")
	}
	if ps.log.blocks[0].Content[0].Image.Data != nil {
		t.Error("the bytes of the image are kept a second time")
	}
	if !bytes.Equal(order.Content[0].Image.Data, []byte("pixels")) {
		t.Error("the block of the caller was changed")
	}
}
