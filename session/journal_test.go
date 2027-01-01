package session

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
)

// plainSealer binds a body to its place and hides nothing.
type plainSealer struct{}

func (plainSealer) place(org core.OrgID, ref journal.Ref, pos journal.Pos, kind journal.Kind) string {
	return fmt.Sprintf("%s/%s/%s/%d/%d/%d:", org, ref.Org, ref.Run, pos.Epoch, pos.Number, kind)
}

func (s plainSealer) Seal(org core.OrgID, ref journal.Ref, pos journal.Pos, kind journal.Kind, plain []byte) ([]byte, error) {
	return append([]byte(s.place(org, ref, pos, kind)), plain...), nil
}

func (s plainSealer) Open(org core.OrgID, ref journal.Ref, pos journal.Pos, kind journal.Kind, sealed []byte) ([]byte, error) {
	plain, ok := strings.CutPrefix(string(sealed), s.place(org, ref, pos, kind))
	if !ok {
		return nil, errors.New("sealed for another place")
	}
	return []byte(plain), nil
}

// body is the body of one journal entry.
type body struct {
	kind journal.Kind
	m    proto.Message
}

var testRef = journal.Ref{Org: core.OrgID{1}, Run: core.RunID{1, 12: 0xab, 13: 0xcd, 14: 0xef, 15: 0x01}}

// export writes a journal with these bodies as a session.
func export(t *testing.T, bodies ...body) (Header, []Entry, error) {
	t.Helper()
	return FromJournal(testRef, plainSealer{}, func(yield func(journal.Entry) error) error {
		for i, b := range bodies {
			e := journal.Entry{
				Pos:  journal.Pos{Epoch: 1, Number: core.Number(i + 1)},
				Kind: b.kind,
				At:   time.UnixMilli(1767225600000 + int64(i)),
			}
			plain, err := proto.Marshal(b.m)
			if err != nil {
				return err
			}
			if e.Body, err = (plainSealer{}).Seal(testRef.Org, testRef, e.Pos, e.Kind, plain); err != nil {
				return err
			}
			if err := yield(e); err != nil {
				return err
			}
		}
		return nil
	})
}

// exported does the same for a journal that must be readable, and proves that the session is a
// file: it reads back as the same entries.
func exported(t *testing.T, bodies ...body) []Entry {
	t.Helper()
	h, es, err := export(t, bodies...)
	if err != nil {
		t.Fatalf("FromJournal: %v", err)
	}
	h2, es2 := parse(t, written(t, h, es))
	if h2.ID != h.ID || h2.Version != Version || !h2.CreatedAt.Equal(h.CreatedAt) {
		t.Errorf("the header %+v reads back as %+v", h, h2)
	}
	if len(es2) != len(es) {
		t.Fatalf("%d entries read back as %d", len(es), len(es2))
	}
	for i, e := range es {
		got := es2[i]
		if got.ID != e.ID || got.ParentID != e.ParentID || got.Type != e.Type || !got.At.Equal(e.At) ||
			string(got.Raw) != string(e.Raw) {
			t.Errorf("entry %d %+v reads back as %+v", i, e, got)
		}
	}
	return es
}

func textAnswer(turn uint32, text string) body {
	return body{journal.KindAnswer, &journalv1.Answer{
		Turn: turn, Family: dialect.OpenAIChat, Model: "m", StopReason: uint32(dialect.StopEnd),
		Parts: []*journalv1.AnswerPart{{Part: &journalv1.AnswerPart_Text{Text: []byte(text)}}},
	}}
}

func callAnswer(turn uint32, calls ...*journalv1.ToolCall) body {
	a := &journalv1.Answer{
		Turn: turn, Family: dialect.AnthropicMessages, Model: "m", ThinkingLevel: "high",
		StopReason: uint32(dialect.StopToolCalls),
	}
	for i, c := range calls {
		c.Number = uint32(i + 1)
		a.Parts = append(a.Parts, &journalv1.AnswerPart{Part: &journalv1.AnswerPart_ToolCall{ToolCall: c}})
	}
	return body{journal.KindAnswer, a}
}

func results(turn uint32, rs ...*journalv1.CallResult) body {
	for i, r := range rs {
		r.Number = uint32(i + 1)
	}
	return body{journal.KindResults, &journalv1.Results{Turn: turn, Results: rs}}
}

func textResult(status port.ToolStatus, text string) *journalv1.CallResult {
	return &journalv1.CallResult{
		Status: uint32(status), Content: &journalv1.CallResult_Body{Body: []byte(text)},
	}
}

func steer(kind uint8, text string) body {
	return body{journal.KindSteer, &journalv1.Steer{
		Signals: []*journalv1.AppliedSignal{{Kind: uint32(kind), Text: []byte(text), SentBy: "person-7"}},
	}}
}

// start is the first entry of a run with an order.
func start(order string) body {
	return body{journal.KindOpen, &journalv1.Open{Reason: journalv1.OpenReason_OPEN_REASON_START,
		Start: &journalv1.StartContext{MemoryCore: []byte("core"), OrderMessage: []byte(order)}}}
}

// TestJournalBecomesSession: the conversation of a run, projected from its session, is what the
// model saw, in the same order.
func TestJournalBecomesSession(t *testing.T) {
	first := callAnswer(1,
		&journalv1.ToolCall{ProviderId: "c1", Tool: "read", Arguments: []byte(`{"path":"a <b>"}`)},
		&journalv1.ToolCall{Tool: "ls", Arguments: []byte(`{"pa`), ArgumentsError: "half"})
	a := first.m.(*journalv1.Answer)
	a.SystemChanges = []*journalv1.SystemChange{{
		Sections: []*journalv1.PromptSection{{Name: "z", Text: []byte("Z")}, {Name: "a", Removed: true}},
	}}
	a.Notices = []*journalv1.Notice{{Text: []byte("memory is late")}}
	a.Parts = append([]*journalv1.AnswerPart{{Part: &journalv1.AnswerPart_Reasoning{
		Reasoning: &journalv1.Reasoning{Text: []byte("hm "), Opaque: []byte(`{"s":"/+="}`)},
	}}}, a.Parts...)

	es := exported(t,
		start("do it"),
		first,
		body{journal.KindScriptCalls, &journalv1.ScriptCalls{
			Turn: 1, Parent: 1, Calls: []*journalv1.ScriptCall{{Call: &journalv1.ToolCall{Number: 32769, Tool: "never seen"}}},
		}},
		results(1, textResult(port.ToolReplayed, "text of a"), textResult(port.ToolKeyClosed, "closed")),
		body{journal.KindFlags, &journalv1.Flags{PrivateRead: true}},
		steer(journal.SignalStop, "never seen"),
		steer(journal.SignalSteer, "faster"),
		body{journal.KindPark, &journalv1.Park{}},
		body{journal.KindOpen, &journalv1.Open{Reason: journalv1.OpenReason_OPEN_REASON_RESUME}},
		textAnswer(2, "done"),
		body{journal.KindClose, &journalv1.Close{}})

	want := []string{
		"user", " text core",
		"user", " text do it",
		"system", " section a <nil>", " section z Z",
		"user", " text memory is late",
		"assistant anthropic_messages m high", ` thinking hm {"s":"/+="}`, ` call c1 read {"path":"a \u003cb\u003e"}`, " call call_1_2 ls {}",
		"result c1 read false", " text text of a",
		"result call_1_2 ls true", " text closed",
		"user", " text faster",
		"assistant openai_chat m ", " text done",
	}
	if got := sayBlocks(t, project(t, es)); !reflect.DeepEqual(got, want) {
		t.Errorf("got\n %s\nwant\n %s", strings.Join(got, "\n "), strings.Join(want, "\n "))
	}
	for _, e := range es {
		if strings.Contains(string(e.Raw), "person-7") {
			t.Errorf("the session names who sent a message: %s", e.Raw)
		}
	}
	if es[0].ID != "abcdef01-1.1" || es[1].ID != "abcdef01-1.2" || es[1].ParentID != es[0].ID {
		t.Errorf("the first entries are %q and %q after %q", es[0].ID, es[1].ID, es[1].ParentID)
	}
}

// TestWithdrawnAnswerIsNotExported: the model never saw an answer that was withdrawn, so the session of a journal with
// such an entry is the session of the same journal without it.
func TestWithdrawnAnswerIsNotExported(t *testing.T) {
	withdrawn := body{journal.KindWithdrawn, &journalv1.Withdrawn{Turn: 2, Call: &journalv1.ModelCall{
		Model: "m", Usage: &journalv1.Usage{Input: 3, Output: 1},
	}}}
	with := exported(t, start("do it"), textAnswer(1, "first"), withdrawn, textAnswer(2, "done"))
	without := exported(t, start("do it"), textAnswer(1, "first"), textAnswer(2, "done"))
	if len(with) != len(without) {
		t.Errorf("%d entries with the withdrawn answer, %d without it", len(with), len(without))
	}
	if got, want := sayBlocks(t, project(t, with)), sayBlocks(t, project(t, without)); !reflect.DeepEqual(got, want) {
		t.Errorf("got\n %s\nwant\n %s", strings.Join(got, "\n "), strings.Join(want, "\n "))
	}
}

// TestCompactedJournal: after a compaction the session gives the system text and tools as they are at
// that place, the order, the summary and the turns that stayed. An order among those comes once.
func TestCompactedJournal(t *testing.T) {
	change := func(b body, c *journalv1.SystemChange) body {
		b.m.(*journalv1.Answer).SystemChanges = []*journalv1.SystemChange{c}
		return b
	}
	tool := func(name, description string) *journalv1.ToolDefinition {
		return &journalv1.ToolDefinition{Name: name, Description: description, Schema: []byte(`{}`), Strict: true}
	}
	bodies := []body{
		start("do it"),
		change(textAnswer(1, "one"), &journalv1.SystemChange{
			Text:       []byte("first"),
			Sections:   []*journalv1.PromptSection{{Name: "s", Text: []byte("old")}},
			ToolsAdded: []*journalv1.ToolDefinition{tool("a", "1"), tool("b", "1")},
		}),
		change(textAnswer(2, "two"), &journalv1.SystemChange{
			Text:         []byte("second"),
			Sections:     []*journalv1.PromptSection{{Name: "s", Text: []byte("new")}},
			ToolsRemoved: []string{"a", "b"},
			ToolsAdded:   []*journalv1.ToolDefinition{tool("b", "2")},
		}),
		steer(journal.SignalSteer, "between"),
		textAnswer(3, "three"),
	}
	system := []string{"system", " text first\n\nsecond", " section s new", " tool b 2 {}", " no tool a", " no tool b"}
	order := []string{"user", " text do it"}
	summary := []string{"user", " text " + summaryPrefix + "Sum.\n\n<plan>\np\n</plan>" + summarySuffix}
	later := []string{"assistant openai_chat m ", " text four"}
	for through, kept := range map[uint32][]string{
		0: {"user", " text core", "user", " text do it", "assistant openai_chat m ", " text one", "assistant openai_chat m ", " text two",
			"user", " text between", "assistant openai_chat m ", " text three"},
		1: {"assistant openai_chat m ", " text two", "user", " text between", "assistant openai_chat m ", " text three"},
		2: {"user", " text between", "assistant openai_chat m ", " text three"},
		3: nil,
	} {
		all := append(bodies[:len(bodies):len(bodies)],
			body{journal.KindCompacted, &journalv1.Compacted{ThroughTurn: through, Summary: []byte("Sum."), Plan: []byte("p")}},
			textAnswer(4, "four"))
		front := order
		if through == 0 {
			front = nil // it stands among the turns that stayed
		}
		var want []string
		for _, part := range [][]string{system, front, summary, kept, later} {
			want = append(want, part...)
		}
		if got := sayBlocks(t, project(t, exported(t, all...))); !reflect.DeepEqual(got, want) {
			t.Errorf("through turn %d: got\n %s\nwant\n %s", through, strings.Join(got, "\n "), strings.Join(want, "\n "))
		}
	}
}

// TestCarriedSessionEntries: entries that a journal holds byte for byte keep their bytes and
// their tree. Only one whose parent is not in the session is tied to the entry before it.
func TestCarriedSessionEntries(t *testing.T) {
	known := `{ "type":"message","id":"u1","parentId":null,"message":{"role":"user","content":"hi"}}`
	label := `{"type":"label","id":"l1","parentId":"u1","targetId":"u1","label":"\u0061"}`
	lost := `{"type":"custom","id":"x1","parentId":"gone","customType":"x"}`
	es := exported(t,
		body{journal.KindSession, &journalv1.SessionEntries{Entries: []*journalv1.SessionEntry{{Raw: []byte(known)}, {Raw: []byte(label)}}}},
		textAnswer(1, "one"),
		body{journal.KindSession, &journalv1.SessionEntries{Entries: []*journalv1.SessionEntry{{Raw: []byte(lost)}}}},
		textAnswer(2, "two"))
	if string(es[0].Raw) != known || string(es[1].Raw) != label {
		t.Errorf("the carried entries changed: %s and %s", es[0].Raw, es[1].Raw)
	}
	if want := strings.Replace(lost, "gone", es[2].ID, 1); string(es[3].Raw) != want || es[3].ParentID != es[2].ID {
		t.Errorf("the entry without a parent is %s, want %s", es[3].Raw, want)
	}
	want := []string{"user", " text hi", "assistant openai_chat m ", " text one", "assistant openai_chat m ", " text two"}
	if got := sayBlocks(t, project(t, es)); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestCarriedRootKeepsWhatStandsBeforeIt: the first carried entry of a session is a root of its
// own file. In the export it follows what the run started with, so that the memory core stays in
// the conversation. A later root is a new conversation, as it was in the file. The line feed of a
// carried line is no part of the entry.
func TestCarriedRootKeepsWhatStandsBeforeIt(t *testing.T) {
	const (
		first  = `{"type":"message","id":"u1","parentId":null,"message":{"role":"user","content":"hi"}}`
		second = `{"type":"message","id":"u2","parentId":null,"message":{"role":"user","content":"anew"}}`
	)
	carried := func(raw string) body {
		return body{journal.KindSession, &journalv1.SessionEntries{Entries: []*journalv1.SessionEntry{{Raw: []byte(raw)}}}}
	}
	es := exported(t, start("do it"), carried(first+"\n"), textAnswer(1, "one"), carried(second))
	if want := strings.Replace(first, "null", `"`+es[1].ID+`"`, 1); string(es[2].Raw) != want || es[2].ParentID != es[1].ID {
		t.Errorf("the first carried entry is %s after %q, want %s", es[2].Raw, es[2].ParentID, want)
	}
	if string(es[4].Raw) != second || es[4].ParentID != "" {
		t.Errorf("the later root is %s after %q", es[4].Raw, es[4].ParentID)
	}
	for leaf, want := range map[string][]string{
		es[3].ID: {"user", " text core", "user", " text do it", "user", " text hi", "assistant openai_chat m ", " text one"},
		es[4].ID: {"user", " text anew"},
	} {
		blocks, err := Project(es, leaf)
		if err != nil {
			t.Fatal(err)
		}
		if got := sayBlocks(t, blocks); !reflect.DeepEqual(got, want) {
			t.Errorf("from %q: got %q, want %q", leaf, got, want)
		}
	}
}

// TestExportedMembers: what a block does not say, and a reader of the file does, is written as
// the format has it: the family, the token counts, and how strictly a tool's schema is asked for.
func TestExportedMembers(t *testing.T) {
	es := exported(t, body{journal.KindAnswer, &journalv1.Answer{
		Turn: 1, Family: dialect.AnthropicMessages, Model: "m", StopReason: uint32(dialect.StopEnd),
		SystemChanges: []*journalv1.SystemChange{{ToolsAdded: []*journalv1.ToolDefinition{
			{Name: "a", Schema: []byte(`{}`), Strict: true},
			{Name: "b", Schema: []byte(`{}`)},
		}}},
		Usage: &journalv1.Usage{Input: 1, Output: 20, CachedInput: 300, CacheWrite: 4000, CacheWriteLong: 50, Reasoning: 6},
	}})
	var strict []string
	for tool := range elements(member(member(es[0].Raw, "message"), "toolsAdded")) {
		strict = append(strict, string(member(tool, "constrainedSampling")))
	}
	if want := []string{`{"type":"json_schema","strict":"prefer"}`, ""}; !reflect.DeepEqual(strict, want) {
		t.Errorf("the tools ask for %q, want %q", strict, want)
	}
	answer := member(es[1].Raw, "message")
	for name, want := range map[string]string{
		"api": `"anthropic-messages"`,
		"usage": `{"input":1,"output":20,"cacheRead":300,"cacheWrite":4000,"cacheWrite1h":50,"reasoning":6,"totalTokens":4321,` +
			`"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}}`,
	} {
		if got := string(member(answer, name)); got != want {
			t.Errorf("%s is %s, want %s", name, got, want)
		}
	}
}

// TestStopReasons: only an answer that failed or was cancelled gets a word that takes it out of
// the conversation.
func TestStopReasons(t *testing.T) {
	for reason, want := range map[dialect.StopReason]string{
		dialect.StopEnd:       "stop",
		dialect.StopToolCalls: "toolUse",
		dialect.StopMaxOutput: "length",
		dialect.StopRefused:   "stop",
		dialect.StopWindow:    "length",
		dialect.StopOther:     "stop",
		dialect.StopTimeLimit: "length",
		dialect.StopFailed:    "error",
		dialect.StopCancelled: "aborted",
	} {
		if got := stopReasonOf(reason); got != want {
			t.Errorf("reason %d is %q, want %q", reason, got, want)
		}
	}
}

// TestJournalNamesWhatItDoesNotHold: a result that is an object of its own and an image leave a
// text, so that the model does not take the call for one without a result.
func TestJournalNamesWhatItDoesNotHold(t *testing.T) {
	es := exported(t,
		callAnswer(1, &journalv1.ToolCall{ProviderId: "a", Tool: "bash"}, &journalv1.ToolCall{ProviderId: "b", Tool: "read"}),
		results(1,
			&journalv1.CallResult{Status: uint32(port.ToolOK), Content: &journalv1.CallResult_ObjectKey{ObjectKey: "k"}},
			&journalv1.CallResult{Status: uint32(port.ToolOK), Content: &journalv1.CallResult_Parts{Parts: &journalv1.ContentParts{
				Parts: []*journalv1.ContentPart{
					{Part: &journalv1.ContentPart_Text{Text: []byte("note")}},
					{Part: &journalv1.ContentPart_Image{Image: &journalv1.ImageRef{MediaType: "image/png", Size: 5}}},
				},
			}}}))
	want := []string{
		"assistant anthropic_messages m high", " call a bash {}", " call b read {}",
		"result a bash false", " text " + texts.Get(resultElsewhere),
		"result b read false", " text note", " text " + texts.Get(imageElsewhere),
	}
	if got := sayBlocks(t, project(t, es)); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestJournalRefuses: what cannot be told as a conversation is an error, not a gap.
func TestJournalRefuses(t *testing.T) {
	carried := func(raws ...string) body {
		m := &journalv1.SessionEntries{}
		for _, raw := range raws {
			m.Entries = append(m.Entries, &journalv1.SessionEntry{Raw: []byte(raw)})
		}
		return body{journal.KindSession, m}
	}
	for name, bodies := range map[string][]body{
		"no entry":                  nil,
		"unknown kind":              {{journal.Kind(99), &journalv1.Flags{}}},
		"a result without its call": {textAnswer(1, "one"), results(1, textResult(port.ToolOK, "x"))},
		"an entry of two lines":     {carried("{\"type\":\"custom\",\n\"id\":\"a\"}")},
		"an entry and a blank line": {carried(`{"type":"custom","id":"a"}` + "\n\n")},
		"an entry without an id":    {carried(`{"type":"custom"}`)},
		"an entry that comes twice": {carried(`{"type":"custom","id":"a"}`, `{"type":"custom","id":"a"}`)},
		"an entry whose picture was taken out": {{journal.KindSession, &journalv1.SessionEntries{
			Entries: []*journalv1.SessionEntry{{Raw: []byte(`{"type":"custom","id":"a"}`)}}, Pictures: []*journalv1.SessionPicture{{Offset: 3}},
		}}},
	} {
		if _, _, err := export(t, bodies...); !errors.Is(err, ErrBadJournal) {
			t.Errorf("%s: got %v, want ErrBadJournal", name, err)
		}
	}
	lost := errors.New("the store is gone")
	_, _, err := FromJournal(testRef, plainSealer{}, func(func(journal.Entry) error) error { return lost })
	if !errors.Is(err, lost) {
		t.Errorf("a failing store gives %v", err)
	}
}

// The model read what a move of the host added, and the notices that stand in its entry: a session holds both.
func TestMoveBecomesSession(t *testing.T) {
	es := exported(t,
		start("do it"),
		textAnswer(1, "one"),
		body{journal.KindMove, &journalv1.Move{
			Number: 1, Kind: uint32(port.MovePoints), Points: []string{"the sum of the host"},
			Notices: []*journalv1.Notice{{Text: []byte("a limit is near")}},
		}},
		textAnswer(2, "two"))
	got := strings.Join(sayBlocks(t, project(t, es)), "\n")
	for _, text := range []string{"a limit is near", "the sum of the host"} {
		if strings.Count(got, text) != 1 {
			t.Errorf("%q does not stand once in the session:\n%s", text, got)
		}
	}
}
