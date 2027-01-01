package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact/facts"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/journal"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/prompt"
)

// ErrBadJournal is wrapped by the errors of FromJournal, FromRunRecord and Exporter about what an
// entry holds.
var ErrBadJournal = errors.New("session: the journal cannot be written as a session")

// ErrNoObject says that the host does not have the bytes a journal names. It is the error of port.Objects, so a host can hand
// that one through.
var ErrNoObject = port.ErrNoObject

// The names this package gives to messages that have no role of their own in a session file.
const (
	customMemory = "fingers.memory" // the memory core a run started with
	customNotice = "fingers.notice" // a message that code added for the model
)

// journalProvider is the provider of an answer that comes from a journal. The journal names a
// connection of the host, which means nothing outside it.
const journalProvider = "fingers"

// The files of the texts in the place of what a journal names and does not hold (DV-46).
const (
	resultElsewhere = "engine/session_result_missing.txt"
	imageElsewhere  = "engine/session_image_missing.txt"
)

// FromJournal writes the journal of a run as a session, version 3 (FP6), so that a run opens where a
// session does. read hands over the accepted entries of the run in their order, still sealed:
// from a packed record (journal.Unpack), or from a store after the epoch rule (journal.Fold).
//
// What the model saw becomes messages: the memory core, the order, answers, results, steer
// messages, notices and changes of the system text. A compaction becomes a compaction entry
// that names the first entry it left in place. When the order is not among the entries that stay, the
// compaction holds it word for word in its member orderMessage, because no summary may stand for it.
// The facts that code added (the plan, the open points, the changes made and the files) stand behind
// its summary in the words that the run itself has (facts.Summary, GR658), and as data in the details
// of that entry.
//
// Entries of a session that the journal carries byte for byte stay byte for byte. Two of them
// are tied to the entry before them, because the conversation would lose what stands there: one
// whose parent is not in the session, and the first carried one when it is a root and the
// session has entries already. A later root begins a new tree, as it did in its file.
//
// The session is for reading and going on, not for resuming the run: positions, keys, digests,
// flags, parks and totals are not in it. It has no system
// prompt, because a journal holds the hash of its manifest only. Images and results that the
// journal only names are replaced by a text (DV-46); FromRunRecord can put them in their place. A
// carried entry has no such text: one whose picture is an object (CarryObjects) ends the export with
// ErrNoObject, because only FromRunRecord and an Exporter with an object function can give its line back.
//
// The same journal always gives the same session. The ids of its entries hold a part of the run
// id and the number of the journal entry, so that they differ from the ids of any other session.
func FromJournal(ref journal.Ref, s journal.Sealer, read func(yield func(journal.Entry) error) error) (Header, []Entry, error) {
	return convert(context.Background(), ref, s, read, nil)
}

// FromRunRecord writes a packed record of a run (runrecord.v1) as a session, by the rules of
// FromJournal. object returns the bytes of an image or of a result that the journal names by its
// locator; with a nil object, and for one that it answers with ErrNoObject, the session has the
// texts of DV-46 in their place. Any other error ends the export.
//
// An image stands in the session inline, in base64. Its bytes must have the size and the SHA-256
// that the journal states; others end the export. The locator of an image that the journal names
// by its hash alone is that hash in 64 lower-case hexadecimal digits. For a result the journal
// states no hash, so its bytes are taken as they come.
//
// A picture that CarryObjects took out of an entry goes back to its place, and the entry is the line that
// was carried, byte for byte. Its bytes are checked in the same way. Without them the line would be a
// wrong line, so here ErrNoObject and a nil object end the export too, with an error that wraps ErrNoObject.
//
// The record names its run. s seals nothing that stays: journal.Unpack gives back sealed bodies.
func FromRunRecord(ctx context.Context, rec io.Reader, s journal.Sealer, object func(ctx context.Context, locator string) ([]byte, error)) (Header, []Entry, error) {
	ref, rec, err := journal.RecordRef(rec)
	if err != nil {
		return Header{}, nil, err
	}
	return convert(ctx, ref, s, func(yield func(journal.Entry) error) error {
		return journal.Unpack(ctx, s, ref, rec, yield)
	}, object)
}

// convert is the one conversion behind FromJournal and FromRunRecord.
func convert(ctx context.Context, ref journal.Ref, s journal.Sealer, read func(yield func(journal.Entry) error) error,
	object func(ctx context.Context, locator string) ([]byte, error)) (Header, []Entry, error) {
	x := NewExporter(ref, object)
	err := read(func(e journal.Entry) error {
		plain, err := s.Open(ref.Org, ref, e.Pos, e.Kind, e.Body)
		if err != nil {
			return fmt.Errorf("session: open journal entry %d: %w", e.Pos.Number, err)
		}
		e.Body = plain
		_, err = x.Add(ctx, e)
		return err
	})
	if err != nil {
		return Header{}, nil, err
	}
	if len(x.header.Raw) == 0 {
		return Header{}, nil, fmt.Errorf("%w: it has no entry", ErrBadJournal)
	}
	return x.header, x.x.out, nil
}

// Exporter writes the journal of one run as a session while the run goes on (FP6): the entries
// that come out of Add, one after another, are those that FromJournal gives for the same journal.
// What was given out never changes later, so a file can grow with the run. It is not safe for use
// by more than one task.
type Exporter struct {
	run    string
	header Header
	x      exporter
}

// NewExporter returns the exporter of a run. object is that of FromRunRecord and may be nil.
func NewExporter(ref journal.Ref, object func(ctx context.Context, locator string) ([]byte, error)) *Exporter {
	return &Exporter{run: ref.Run.String(), x: exporter{
		prefix: hex.EncodeToString(ref.Run[12:]), // the random end of the id
		known:  make(map[string]bool),
		turn:   1,
		object: object,
	}}
}

// Add takes the next accepted entry of the journal, with its body plain as journal.Load returns
// it, and returns the session entries it becomes. Many become none. The caller does not change
// them. After an error the exporter is of no use any more.
func (w *Exporter) Add(ctx context.Context, e journal.Entry) ([]Entry, error) {
	if len(w.header.Raw) == 0 {
		h := Header{Version: Version, ID: w.run, CreatedAt: e.At}
		raw, err := encodeHeader(h)
		if err != nil {
			return nil, err
		}
		h.Raw = raw
		w.header = h
	}
	before := len(w.x.out)
	w.x.number, w.x.part, w.x.at = uint32(e.Pos.Number), 0, e.At
	if err := w.x.entry(ctx, e.Kind, e.Body); err != nil {
		var broken *objectError
		if errors.As(err, &broken) { // nothing is wrong with the journal
			return nil, fmt.Errorf("session: journal entry %d: %w", e.Pos.Number, broken.err)
		}
		return nil, fmt.Errorf("%w: entry %d: %w", ErrBadJournal, e.Pos.Number, err)
	}
	return slices.Clip(w.x.out[before:]), nil
}

// Header returns the header of the session. It is the zero Header before the first Add, because
// it holds the time of the first entry.
func (w *Exporter) Header() Header { return w.header }

// exporter writes journal entries as session entries.
type exporter struct {
	out   []Entry
	known map[string]bool // the ids in out
	leaf  string          // the last entry, the parent of the next one

	prefix string    // of the ids made here
	number uint32    // of the journal entry at hand
	part   int       // how many session entries it gave
	at     time.Time // its time

	turn  uint32                         // the turn a new entry belongs to
	turns []turnStart                    // where each turn begins, ascending
	calls map[uint32]*journalv1.ToolCall // the calls of the last answer

	order     *userMessage // the order of the run, nil without one
	orderTurn uint32       // the turn it belongs to

	carries bool // a carried entry was taken over

	object func(ctx context.Context, locator string) ([]byte, error) // nil when the host gives none
}

// turnStart is the first session entry of a turn.
type turnStart struct {
	turn uint32
	id   string
}

// entry writes one journal entry.
func (x *exporter) entry(ctx context.Context, kind journal.Kind, plain []byte) error {
	switch kind {
	case journal.KindOpen:
		var m journalv1.Open
		if err := proto.Unmarshal(plain, &m); err != nil {
			return err
		}
		return x.open(ctx, &m)
	case journal.KindAnswer:
		var m journalv1.Answer
		if err := proto.Unmarshal(plain, &m); err != nil {
			return err
		}
		return x.answer(&m)
	case journal.KindResults:
		var m journalv1.Results
		if err := proto.Unmarshal(plain, &m); err != nil {
			return err
		}
		return x.results(ctx, &m)
	case journal.KindSteer:
		var m journalv1.Steer
		if err := proto.Unmarshal(plain, &m); err != nil {
			return err
		}
		return x.steer(ctx, &m)
	case journal.KindCompacted:
		var m journalv1.Compacted
		if err := proto.Unmarshal(plain, &m); err != nil {
			return err
		}
		return x.compacted(&m)
	case journal.KindSession:
		var m journalv1.SessionEntries
		if err := proto.Unmarshal(plain, &m); err != nil {
			return err
		}
		return x.carried(ctx, &m)
	case journal.Kind(7), journal.Kind(12): // reserved: refused with the error of the journal, which says why
		_, err := journal.DecodeBody(kind, plain)
		return err
	case journal.KindMove:
		var m journalv1.Move
		if err := proto.Unmarshal(plain, &m); err != nil {
			return err
		}
		return x.move(&m)
	case journal.KindFlags, journal.KindPark, journal.KindClose, journal.KindScriptCalls, journal.KindWithdrawn:
		return nil // the model never saw them
	}
	return fmt.Errorf("unknown kind %d", kind)
}

// nextID returns the id of the next entry made here.
func (x *exporter) nextID() string { return fmt.Sprintf("%s-%d.%d", x.prefix, x.number, x.part+1) }

// add makes an entry with the members of body, which is a struct that is written as an object
// with at least one member.
func (x *exporter) add(kind string, body any) error {
	e := Entry{Type: kind, ID: x.nextID(), ParentID: x.leaf, At: x.at}
	x.part++
	base := struct {
		Type      string  `json:"type"`
		ID        string  `json:"id"`
		ParentID  *string `json:"parentId"`
		Timestamp string  `json:"timestamp"`
	}{Type: e.Type, ID: e.ID, Timestamp: formatTime(e.At)}
	if e.ParentID != "" {
		base.ParentID = &e.ParentID
	}
	head, err := encode(base)
	if err != nil {
		return err
	}
	tail, err := encode(body)
	if err != nil {
		return err
	}
	head[len(head)-1] = ',' // instead of the closing brace
	e.Raw = append(head, tail[1:]...)
	x.keep(e)
	return nil
}

// keep appends an entry, which becomes the leaf.
func (x *exporter) keep(e Entry) {
	x.out = append(x.out, e)
	x.known[e.ID] = true
	x.leaf = e.ID
	if n := len(x.turns); n == 0 || x.turns[n-1].turn < x.turn {
		x.turns = append(x.turns, turnStart{x.turn, e.ID})
	}
}

// message makes a message entry.
func (x *exporter) message(m any) error {
	return x.add(typeMessage, struct {
		Message any `json:"message"`
	}{m})
}

// custom makes an entry for a text that the model reads and that no person wrote.
func (x *exporter) custom(name string, text []byte) error {
	return x.add(typeCustomMessage, struct {
		CustomType string `json:"customType"`
		Content    string `json:"content"`
		Display    bool   `json:"display"`
	}{name, string(text), true})
}

// open writes what a run started with. A holder that takes a run over adds nothing the model
// sees.
func (x *exporter) open(ctx context.Context, m *journalv1.Open) error {
	start := m.GetStart()
	if core := start.GetMemoryCore(); len(core) > 0 {
		if err := x.custom(customMemory, core); err != nil {
			return err
		}
	}
	order, err := x.userMessage(ctx, start.GetOrderMessage(), start.GetOrderContent())
	if err != nil || order == nil {
		return err
	}
	x.order, x.orderTurn = order, x.turn
	return x.message(order)
}

// userMessage is the message of a person in a session file.
type userMessage struct {
	Role      string `json:"role"`
	Content   []any  `json:"content"`
	Timestamp int64  `json:"timestamp"`
}

// userMessage returns the message of a person; without text and parts there is none.
func (x *exporter) userMessage(ctx context.Context, text []byte, parts []*journalv1.ContentPart) (*userMessage, error) {
	if len(text) == 0 && len(parts) == 0 {
		return nil, nil
	}
	content, err := x.contentParts(ctx, text, parts)
	if err != nil {
		return nil, err
	}
	return &userMessage{"user", content, x.at.UnixMilli()}, nil
}

// notices writes the messages that code added for the model.
func (x *exporter) notices(ns []*journalv1.Notice) error {
	for _, n := range ns {
		if err := x.custom(customNotice, n.GetText()); err != nil {
			return err
		}
	}
	return nil
}

// move writes what the entry of a move of the host holds for the model: its notices and the block that the move added.
func (x *exporter) move(m *journalv1.Move) error {
	if err := x.notices(m.GetNotices()); err != nil {
		return err
	}
	var opening []port.OpeningPart
	for _, p := range m.GetOpening() {
		opening = append(opening, port.OpeningPart{
			Kind: port.OpeningKind(p.GetKind()), Role: port.OpeningRole(p.GetRole()), Label: port.TrustLabel(p.GetLabel()), Text: p.GetText(),
		})
	}
	if b, ok := prompt.Move(port.MoveKind(m.GetKind()), opening, m.GetOpeningCut(), m.GetPoints(), m.GetQuestion()); ok {
		return x.custom(customNotice, b.Text)
	}
	return nil
}

// textPart is a text in a session file.
type textPart struct {
	Type          string `json:"type"`
	Text          string `json:"text"`
	TextSignature string `json:"textSignature,omitempty"`
}

// imagePart is an image in a session file.
type imagePart struct {
	Type     string `json:"type"`
	Data     string `json:"data"` // standard base64
	MimeType string `json:"mimeType"`
}

// thinkingPart is reasoning in a session file.
type thinkingPart struct {
	Type              string `json:"type"`
	Thinking          string `json:"thinking"`
	ThinkingSignature string `json:"thinkingSignature,omitempty"`
	Redacted          bool   `json:"redacted,omitempty"`
}

// callPart is a tool call in a session file.
type callPart struct {
	Type             string          `json:"type"`
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Arguments        json.RawMessage `json:"arguments"`
	ThoughtSignature string          `json:"thoughtSignature,omitempty"`
	Namespace        string          `json:"namespace,omitempty"`
	ArgumentsError   string          `json:"argumentsError,omitempty"`
}

// usage is a token count in a session file. The format wants the member cost; a journal knows
// no money, so its numbers are zero.
type usage struct {
	Input        uint64 `json:"input"`
	Output       uint64 `json:"output"`
	CacheRead    uint64 `json:"cacheRead"`
	CacheWrite   uint64 `json:"cacheWrite"`
	CacheWrite1h uint64 `json:"cacheWrite1h,omitempty"`
	Reasoning    uint64 `json:"reasoning,omitempty"`
	TotalTokens  uint64 `json:"totalTokens"`
	Cost         struct {
		Input      int `json:"input"`
		Output     int `json:"output"`
		CacheRead  int `json:"cacheRead"`
		CacheWrite int `json:"cacheWrite"`
		Total      int `json:"total"`
	} `json:"cost"`
}

// answer writes an answer of the model, after the changes and notices its request carried.
func (x *exporter) answer(m *journalv1.Answer) error {
	x.turn = m.GetTurn()
	for _, c := range m.GetSystemChanges() {
		var state systemState
		state.apply(changeOf(c))
		if err := x.message(state.message(x.at)); err != nil {
			return err
		}
	}
	if err := x.notices(m.GetNotices()); err != nil {
		return err
	}

	x.calls = make(map[uint32]*journalv1.ToolCall)
	parts := make([]any, 0, len(m.GetParts()))
	for _, p := range m.GetParts() {
		signature := string(p.GetSignature())
		switch part := p.GetPart().(type) {
		case *journalv1.AnswerPart_Text:
			parts = append(parts, textPart{Type: "text", Text: string(part.Text), TextSignature: signature})
		case *journalv1.AnswerPart_Reasoning:
			parts = append(parts, thinkingPart{
				Type:              "thinking",
				Thinking:          string(part.Reasoning.GetText()),
				ThinkingSignature: string(part.Reasoning.GetOpaque()),
				Redacted:          part.Reasoning.GetRedacted(),
			})
		case *journalv1.AnswerPart_ToolCall:
			call := part.ToolCall
			x.calls[call.GetNumber()] = call
			out := callPart{
				Type:             "toolCall",
				ID:               callID(m.GetTurn(), call.GetNumber(), call),
				Name:             call.GetTool(),
				Arguments:        call.GetArguments(),
				ThoughtSignature: signature,
				Namespace:        call.GetNamespace(),
				ArgumentsError:   call.GetArgumentsError(),
			}
			// The format wants an object here, also for a call whose arguments were none.
			if !json.Valid(out.Arguments) || !isObject(out.Arguments) {
				out.Arguments = json.RawMessage("{}")
			}
			parts = append(parts, out)
		}
	}

	u := m.GetUsage()
	err := x.message(struct {
		Role          string `json:"role"`
		Content       []any  `json:"content"`
		API           string `json:"api"`
		Provider      string `json:"provider"`
		Model         string `json:"model"`
		ThinkingLevel string `json:"thinkingLevel,omitempty"`
		Usage         usage  `json:"usage"`
		StopReason    string `json:"stopReason"`
		Timestamp     int64  `json:"timestamp"`
	}{
		Role:          "assistant",
		Content:       parts,
		API:           apiOf(m.GetFamily()),
		Provider:      journalProvider,
		Model:         m.GetModel(),
		ThinkingLevel: m.GetThinkingLevel(),
		Usage: usage{
			Input:        u.GetInput(),
			Output:       u.GetOutput(),
			CacheRead:    u.GetCachedInput(),
			CacheWrite:   u.GetCacheWrite(),
			CacheWrite1h: u.GetCacheWriteLong(),
			Reasoning:    u.GetReasoning(),
			TotalTokens:  u.GetInput() + u.GetOutput() + u.GetCachedInput() + u.GetCacheWrite(),
		},
		StopReason: stopReasonOf(dialect.StopReason(m.GetStopReason())),
		Timestamp:  x.at.UnixMilli(),
	})
	if len(x.calls) == 0 {
		x.turn++ // no results follow
	}
	return err
}

// results writes the results of the last answer.
func (x *exporter) results(ctx context.Context, m *journalv1.Results) error {
	for _, r := range m.GetResults() {
		call := x.calls[r.GetNumber()]
		if call == nil {
			return fmt.Errorf("a result for call %d, which the answer does not have", r.GetNumber())
		}
		var text []byte
		var parts []*journalv1.ContentPart
		switch c := r.GetContent().(type) {
		case *journalv1.CallResult_Body:
			text = c.Body
		case *journalv1.CallResult_Parts:
			parts = c.Parts.GetParts()
		case *journalv1.CallResult_ObjectKey:
			var there bool
			var err error
			if text, there, err = x.fetch(ctx, c.ObjectKey); err != nil {
				return err
			}
			if !there {
				text = []byte(texts.Get(resultElsewhere))
			}
		}
		content, err := x.contentParts(ctx, text, parts)
		if err != nil {
			return err
		}
		var details json.RawMessage
		if json.Valid(r.GetDetails()) {
			details = r.GetDetails()
		}
		status := port.ToolStatus(r.GetStatus())
		err = x.message(struct {
			Role       string          `json:"role"`
			ToolCallID string          `json:"toolCallId"`
			ToolName   string          `json:"toolName"`
			Content    []any           `json:"content"`
			Details    json.RawMessage `json:"details,omitempty"`
			IsError    bool            `json:"isError"`
			Timestamp  int64           `json:"timestamp"`
		}{
			Role:       "toolResult",
			ToolCallID: callID(m.GetTurn(), r.GetNumber(), call),
			ToolName:   call.GetTool(),
			Content:    content,
			Details:    details,
			IsError:    status != port.ToolOK && status != port.ToolReplayed,
			Timestamp:  x.at.UnixMilli(),
		})
		if err != nil {
			return err
		}
	}
	x.turn = m.GetTurn() + 1
	return x.notices(m.GetNotices())
}

// steer writes the messages people sent while the run worked. A stop says nothing to the model,
// and who sent a message stays out of the session.
func (x *exporter) steer(ctx context.Context, m *journalv1.Steer) error {
	for _, s := range m.GetSignals() {
		if s.GetKind() == uint32(journal.SignalFinishSmaller) && len(s.GetText()) > 0 {
			if err := x.custom(customNotice, prompt.FinishSmaller(string(s.GetText())).Text); err != nil {
				return err
			}
		}
		if s.GetKind() != uint32(journal.SignalSteer) {
			continue
		}
		m, err := x.userMessage(ctx, s.GetText(), s.GetContent())
		if err != nil {
			return err
		}
		if m == nil {
			continue
		}
		if err := x.message(m); err != nil {
			return err
		}
	}
	return nil
}

// madeChange is a change the run made, in the details of a compaction.
type madeChange struct {
	Key    string `json:"key"`
	Tool   string `json:"tool"`
	Target string `json:"target"`
	State  uint32 `json:"state"`
}

// compactionDetails is what code added to a summary, as data. The model of a session reads the same
// facts as a text behind the summary (GR658).
type compactionDetails struct {
	Plan       string       `json:"plan,omitempty"`
	OpenPoints []string     `json:"openPoints,omitempty"`
	Changes    []madeChange `json:"changes,omitempty"`
	Files      []string     `json:"files,omitempty"`
}

// compacted writes a compaction. It names the first entry of the turns it left in place, or
// itself when there is none, and holds the system text and tools as they are here: the changes
// among the older entries do not count any more. It holds the order too when that is not among the
// turns in place, as the run itself keeps it in front of the summary; so does every later compaction.
func (x *exporter) compacted(m *journalv1.Compacted) error {
	kept := x.nextID()
	for _, t := range x.turns {
		if t.turn > m.GetThroughTurn() {
			kept = t.id
			break
		}
	}
	blocks, err := Project(x.out, "")
	if err != nil {
		return err
	}
	var state systemState
	for _, b := range blocks {
		if b.Kind == dialect.BlockSystem {
			state.apply(b)
		}
	}
	var saved any
	if !state.empty() {
		saved = state.message(x.at)
	}
	var order *userMessage
	if m.GetThroughTurn() >= x.orderTurn {
		order = x.order
	}
	details := compactionDetails{
		Plan:       string(m.GetPlan()),
		OpenPoints: m.GetOpenPoints(),
		Files:      m.GetFiles(),
	}
	for _, c := range m.GetChanges() {
		details.Changes = append(details.Changes, madeChange{c.GetKey(), c.GetTool(), c.GetTarget(), c.GetState()})
	}
	return x.add(typeCompaction, struct {
		Summary          string            `json:"summary"`
		FirstKeptEntryID string            `json:"firstKeptEntryId"`
		TokensBefore     int               `json:"tokensBefore"` // the journal does not say
		Details          compactionDetails `json:"details"`
		SystemMessage    any               `json:"systemMessage,omitempty"`
		OrderMessage     *userMessage      `json:"orderMessage,omitempty"`
	}{string(facts.Summary(m)), kept, 0, details, saved, order})
}

// carried takes over the entries of a session that the journal holds byte for byte, each with or
// without the line feed of its line. The pictures that were taken out of the lines go back first.
//
// An entry that names another one, a context_edit or a label, has an effect only when the entry it
// names is here under the same id: it was carried too, or it has an id made here. A journal that
// holds a message of an older session as an answer, a result or a steer message has lost its old
// id. So whoever carries an entry carries the message it names before it (GR658); Carry does.
func (x *exporter) carried(ctx context.Context, m *journalv1.SessionEntries) error {
	pictures := m.GetPictures()
	for i, c := range m.GetEntries() {
		n := 0
		for n < len(pictures) && int64(pictures[n].GetEntry()) == int64(i) {
			n++
		}
		raw, err := x.withPictures(ctx, c.GetRaw(), pictures[:n])
		if err != nil {
			return err
		}
		pictures = pictures[n:]
		raw = bytes.TrimSuffix(raw, []byte("\n"))
		if !json.Valid(raw) || !isObject(raw) || slices.Contains(raw, '\n') {
			return errors.New("a session entry that is not one line of JSON")
		}
		e := parseEntry(raw)
		if !e.inTree() || e.ID == "" {
			return errors.New("a session entry without an id")
		}
		if x.known[e.ID] {
			return fmt.Errorf("the session entry %q comes twice", e.ID)
		}
		lost := e.ParentID != "" && !x.known[e.ParentID]
		firstRoot := e.ParentID == "" && !x.carries && x.leaf != ""
		x.carries = true
		if lost || firstRoot {
			e.ParentID = x.leaf
			parent := []byte("null")
			if x.leaf != "" {
				if parent, err = encode(x.leaf); err != nil {
					return err
				}
			}
			e.Raw = setMember(raw, "parentId", string(parent))
		}
		x.keep(e)
	}
	if len(pictures) > 0 {
		return errors.New("a picture that is not in the order of the session entries, or of none of them")
	}
	return nil
}

// withPictures returns the line of a carried entry with the texts of its pictures, which stand in the order
// of their places. Every place is between two quotes with nothing between them. All places are checked
// before the first object is asked for.
func (x *exporter) withPictures(ctx context.Context, raw []byte, pictures []*journalv1.SessionPicture) ([]byte, error) {
	if len(pictures) == 0 {
		return raw, nil
	}
	before := uint64(0)
	for _, p := range pictures {
		at := p.GetOffset()
		if at <= before || at >= uint64(len(raw)) || raw[at-1] != '"' || raw[at] != '"' {
			return nil, fmt.Errorf("a picture at the place %d of a session entry, which has none there", at)
		}
		before = at
	}
	var out []byte
	last := uint64(0)
	for _, p := range pictures {
		data, there, err := x.stored(ctx, p.GetImage())
		if err != nil {
			return nil, err
		}
		if !there {
			return nil, &objectError{fmt.Errorf("the picture %x of a session entry: %w", p.GetImage().GetHash(), ErrNoObject)}
		}
		out = append(out, raw[last:p.GetOffset()]...)
		out = base64.StdEncoding.AppendEncode(out, data)
		last = p.GetOffset()
	}
	return append(out, raw[last:]...), nil
}

// contentParts writes the content of a message or a result: the text, or the parts when there
// are any.
func (x *exporter) contentParts(ctx context.Context, text []byte, parts []*journalv1.ContentPart) ([]any, error) {
	out := make([]any, 0, len(parts)+1)
	if len(text) > 0 {
		out = append(out, textPart{Type: "text", Text: string(text)})
	}
	for _, p := range parts {
		switch part := p.GetPart().(type) {
		case *journalv1.ContentPart_Text:
			out = append(out, textPart{Type: "text", Text: string(part.Text)})
		case *journalv1.ContentPart_Image:
			image, err := x.image(ctx, part.Image)
			if err != nil {
				return nil, err
			}
			out = append(out, image)
		}
	}
	return out, nil
}

// image writes an image inline, or the text in its place when the host does not have it.
func (x *exporter) image(ctx context.Context, ref *journalv1.ImageRef) (any, error) {
	data, there, err := x.stored(ctx, ref)
	if err != nil {
		return nil, err
	}
	if !there {
		return textPart{Type: "text", Text: texts.Get(imageElsewhere)}, nil
	}
	return imagePart{"image", base64.StdEncoding.EncodeToString(data), ref.GetMediaType()}, nil
}

// stored returns the bytes of an image, which have the size and the hash that the journal states. there is
// false when the host does not have them.
func (x *exporter) stored(ctx context.Context, ref *journalv1.ImageRef) (data []byte, there bool, err error) {
	if x.object == nil {
		return nil, false, nil
	}
	if len(ref.GetHash()) != sha256.Size {
		return nil, false, errors.New("an image without its SHA-256")
	}
	locator := ref.GetLocator()
	if locator == "" {
		locator = hex.EncodeToString(ref.GetHash())
	}
	data, there, err = x.fetch(ctx, locator)
	if err != nil || !there {
		return nil, false, err
	}
	if sum := sha256.Sum256(data); uint64(len(data)) != ref.GetSize() || !bytes.Equal(sum[:], ref.GetHash()) {
		return nil, false, &objectError{fmt.Errorf("the object %q is not the image that the journal names", locator)}
	}
	return data, true, nil
}

// fetch returns the bytes of an object of the host. there is false when a text takes their place.
func (x *exporter) fetch(ctx context.Context, locator string) (data []byte, there bool, err error) {
	if x.object == nil {
		return nil, false, nil
	}
	data, err = x.object(ctx, locator)
	switch {
	case errors.Is(err, ErrNoObject):
		return nil, false, nil
	case err != nil:
		return nil, false, &objectError{fmt.Errorf("the object %q: %w", locator, err)}
	}
	return data, true, nil
}

// objectError is an error of the host's store of objects, which says nothing about the journal.
type objectError struct{ err error }

func (e *objectError) Error() string { return e.err.Error() }

// callID returns the id that joins a call and its result: the provider's, or one made of the
// place of the call.
func callID(turn, number uint32, call *journalv1.ToolCall) string {
	if id := call.GetProviderId(); id != "" {
		return id
	}
	return fmt.Sprintf("call_%d_%d", turn, number)
}

// apiOf returns the name of a request family in a session file. It is the reverse of familyOf.
func apiOf(family string) string {
	switch family {
	case dialect.OpenAIChat:
		return apiOpenAIChat
	case dialect.AnthropicMessages:
		return apiAnthropicMessages
	}
	return family
}

// stopReasonOf returns the word a session file has for the end of an answer.
func stopReasonOf(r dialect.StopReason) string {
	switch r {
	case dialect.StopToolCalls:
		return "toolUse"
	case dialect.StopMaxOutput, dialect.StopTimeLimit, dialect.StopWindow:
		return "length"
	case dialect.StopFailed:
		return "error"
	case dialect.StopCancelled:
		return "aborted"
	}
	return "stop"
}

// changeOf reads a change of the system text or the tools.
func changeOf(c *journalv1.SystemChange) dialect.Block {
	b := dialect.Block{Kind: dialect.BlockSystem, Text: c.GetText()}
	for _, s := range c.GetSections() {
		b.System.Sections = append(b.System.Sections,
			dialect.PromptSection{Name: s.GetName(), Text: s.GetText(), Removed: s.GetRemoved()})
	}
	for _, t := range c.GetToolsAdded() {
		b.System.ToolsAdded = append(b.System.ToolsAdded, dialect.ToolDef{
			Name: t.GetName(), Description: t.GetDescription(), Schema: t.GetSchema(), Strict: t.GetStrict(),
		})
	}
	b.System.ToolsRemoved = c.GetToolsRemoved()
	return b
}

// systemState is the sum of system changes, itself a change. A section or a tool that was
// removed stays named, because the text it was removed from can lie before the first change.
type systemState struct {
	text   []byte
	change dialect.SystemChange
}

// empty reports whether there was no change.
func (s *systemState) empty() bool {
	return len(s.text) == 0 && len(s.change.Sections) == 0 && len(s.change.ToolsAdded) == 0 &&
		len(s.change.ToolsRemoved) == 0
}

// apply adds a change to the sum. Of one change, removals come before additions: a tool that is
// in both gets a new definition.
func (s *systemState) apply(b dialect.Block) {
	if len(b.Text) > 0 {
		if len(s.text) > 0 {
			s.text = append(s.text, "\n\n"...)
		}
		s.text = append(s.text, b.Text...)
	}
	for _, n := range b.System.Sections {
		same := func(o dialect.PromptSection) bool { return o.Name == n.Name }
		if i := slices.IndexFunc(s.change.Sections, same); i >= 0 {
			s.change.Sections[i] = n
		} else {
			s.change.Sections = append(s.change.Sections, n)
		}
	}
	for _, name := range b.System.ToolsRemoved {
		s.change.ToolsAdded = slices.DeleteFunc(s.change.ToolsAdded,
			func(o dialect.ToolDef) bool { return o.Name == name })
		if !slices.Contains(s.change.ToolsRemoved, name) {
			s.change.ToolsRemoved = append(s.change.ToolsRemoved, name)
		}
	}
	for _, t := range b.System.ToolsAdded {
		same := func(o dialect.ToolDef) bool { return o.Name == t.Name }
		if i := slices.IndexFunc(s.change.ToolsAdded, same); i >= 0 {
			s.change.ToolsAdded[i] = t
		} else {
			s.change.ToolsAdded = append(s.change.ToolsAdded, t)
		}
	}
}

// toolRef names a tool in a session file.
type toolRef struct {
	Name string `json:"name"`
}

// sampling asks a provider to hold the model to a tool's schema. Strict is "prefer", which means
// where the provider can, as dialect.ToolDef.Strict does. With "require" a request fails when it
// cannot.
type sampling struct {
	Type   string `json:"type"`
	Strict string `json:"strict"`
}

// toolDeclaration is a tool in a session file.
type toolDeclaration struct {
	Name                string          `json:"name"`
	Description         string          `json:"description"`
	Parameters          json.RawMessage `json:"parameters"`
	ConstrainedSampling *sampling       `json:"constrainedSampling,omitempty"`
}

// systemMessage is a system message in a session file.
type systemMessage struct {
	Role         string            `json:"role"`
	Content      string            `json:"content"`
	Sections     sections          `json:"sections,omitempty"`
	ToolsAdded   []toolDeclaration `json:"toolsAdded,omitempty"`
	ToolsRemoved []toolRef         `json:"toolsRemoved,omitempty"`
	Timestamp    int64             `json:"timestamp"`
}

// message returns the sum as a system message.
func (s *systemState) message(at time.Time) systemMessage {
	m := systemMessage{
		Role:      "system",
		Content:   string(s.text),
		Sections:  s.change.Sections,
		Timestamp: at.UnixMilli(),
	}
	for _, t := range s.change.ToolsAdded {
		d := toolDeclaration{Name: t.Name, Description: t.Description, Parameters: t.Schema}
		if !json.Valid(d.Parameters) {
			d.Parameters = json.RawMessage("{}")
		}
		if t.Strict {
			d.ConstrainedSampling = &sampling{Type: "json_schema", Strict: "prefer"}
		}
		m.ToolsAdded = append(m.ToolsAdded, d)
	}
	for _, name := range s.change.ToolsRemoved {
		m.ToolsRemoved = append(m.ToolsRemoved, toolRef{name})
	}
	return m
}

// sections are the named sections of a system text. They are an object in a session file, and
// their order means something, so a Go map cannot hold them.
type sections []dialect.PromptSection

// MarshalJSON writes the sections in their order; one that was removed is null.
func (s sections) MarshalJSON() ([]byte, error) {
	out := []byte{'{'}
	for i, section := range s {
		if i > 0 {
			out = append(out, ',')
		}
		name, err := encode(section.Name)
		if err != nil {
			return nil, err
		}
		text := []byte("null")
		if !section.Removed {
			if text, err = encode(string(section.Text)); err != nil {
				return nil, err
			}
		}
		out = append(append(append(out, name...), ':'), text...)
	}
	return append(out, '}'), nil
}
