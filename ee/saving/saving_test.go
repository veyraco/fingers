// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

package saving

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/compact"
	"github.com/veyraco/fingers/port"
)

// loadVectors reads the vectors of one file of conformance/context.
func loadVectors[T any](t *testing.T, name string) []T {
	t.Helper()
	data, err := os.ReadFile("../../conformance/context/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Vectors []T }
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(file.Vectors) == 0 {
		t.Fatalf("%s holds no vector", name)
	}
	return file.Vectors
}

// corpusText is a text of the corpus, written out or as {"$text": [...]}.
type corpusText string

func (t *corpusText) UnmarshalJSON(data []byte) error {
	if data[0] != '{' {
		return json.Unmarshal(data, (*string)(t))
	}
	var long struct {
		Parts []json.RawMessage `json:"$text"`
	}
	if err := json.Unmarshal(data, &long); err != nil {
		return err
	}
	var b strings.Builder
	for _, raw := range long.Parts {
		if raw[0] == '"' {
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return err
			}
			b.WriteString(s)
			continue
		}
		var part struct {
			Count    string
			From, To int
		}
		if err := json.Unmarshal(raw, &part); err != nil {
			return err
		}
		if part.Count == "" {
			return fmt.Errorf("unknown part of a text: %s", raw)
		}
		for n := part.From; n <= part.To; n++ {
			b.WriteString(strings.ReplaceAll(part.Count, "{n}", strconv.Itoa(n)))
		}
	}
	*t = corpusText(b.String())
	return nil
}

// corpusPart is one part of a tool result.
type corpusPart struct {
	Type string
	Text corpusText
}

// utf16Counter counts as the old code did, a token for every four UTF-16 code units (GR608).
type utf16Counter struct{}

func (utf16Counter) Count(_ string, text []byte) int {
	return (len(utf16.Encode([]rune(string(text)))) + 3) / 4
}

// newSaver returns a Saver that counts as the corpus does.
func newSaver(cfg Config) *Saver {
	cfg.Counter = utf16Counter{}
	return New(cfg).(*Saver)
}

func TestPruningOfTheCorpus(t *testing.T) {
	type vector struct {
		ID   string
		View struct {
			Entries []struct {
				ID, Role, ToolName, Path string
				Tokens                   int
				Edited, IsError          bool
				Content                  *[]corpusPart
				Input                    struct{ Command, Pattern string }
			}
			Tokens     int
			Compaction struct{ KeepRecentTokens int }
			CWD        string
		}
		Expect struct {
			Limit  int
			Pruned []struct {
				TargetID    string `json:"target_id"`
				Note        string
				SavedTokens int `json:"saved_tokens"`
			}
		}
	}
	for _, v := range loadVectors[vector](t, "prune.json") {
		t.Run(v.ID, func(t *testing.T) {
			var items []pruneItem
			for _, e := range v.View.Entries {
				item := pruneItem{
					ResultInfo: compact.ResultInfo{
						Tool: e.ToolName, Path: e.Path, Command: e.Input.Command, Pattern: e.Input.Pattern,
						Tokens: e.Tokens, Failed: e.IsError, Keep: e.Role != "toolResult" || e.Edited || e.Content == nil,
					},
					result: e.Role == "toolResult",
				}
				if e.Content != nil {
					text, separator := "", ""
					for _, p := range *e.Content {
						if p.Type == "image" {
							item.Images++
							continue
						}
						text += separator + string(p.Text)
						separator = "\n"
					}
					if text != "" {
						item.Lines = strings.Count(text, "\n") + 1
					}
				}
				items = append(items, item)
			}
			s := newSaver(Config{WorkDir: v.View.CWD})
			b := s.planBatch(items, v.View.Tokens, v.Expect.Limit, v.View.Compaction.KeepRecentTokens)
			if len(b.notes) != len(v.Expect.Pruned) {
				t.Fatalf("%d results pruned, want %d", len(b.notes), len(v.Expect.Pruned))
			}
			freed := 0
			for i, want := range v.Expect.Pruned {
				got := b.notes[i]
				if id := v.View.Entries[got.item].ID; id != want.TargetID || got.text != want.Note || got.saved != want.SavedTokens {
					t.Errorf("pruned %s, %d tokens saved\n%s\nwant %s, %d\n%s",
						id, got.saved, got.text, want.TargetID, want.SavedTokens, want.Note)
				}
				freed += want.SavedTokens
			}
			if b.freed != freed {
				t.Errorf("%d tokens freed, want %d", b.freed, freed)
			}
		})
	}
}

// isEdit reports whether an edit replaces results of the piece at index by these references.
func isEdit(e compact.PruneEdit, index int, references ...string) bool {
	return e.Index == index && slices.Equal(e.References, references)
}

// The plan the engine gets: its edits, its price, and what it leaves alone.
func TestPlanCarriesItsPrice(t *testing.T) {
	pieces := []compact.PieceInfo{
		{Index: 10, Tokens: 30_000}, // the fixed start: large, and no result
		{Index: 11, Tokens: 1_000},
		{Index: 12, Tokens: 60_000, ToolResult: true},
		{Index: 13, Tokens: 100, ToolResult: true}, // too small
		{Index: 14, Tokens: 20_000},
		{Index: 15, Tokens: 9_000, ToolResult: true}, // the last two
		{Index: 16, Tokens: 500},
		{Index: 17, Tokens: 300, ToolResult: true},
	}
	s := newSaver(Config{})
	plan := s.Plan(pieces, 120_900, 200_000) // the threshold is 150,000: the second stage
	const note = "[pruned by token saving] This earlier tool result (about 60000 tokens) was taken out of the context to save tokens. Run the tool again if you still need it."
	if len(plan.Edits) != 1 || !isEdit(plan.Edits[0], 12, note) {
		t.Fatalf("edits %+v", plan.Edits)
	}
	cost := s.count(note)
	if plan.FreedTokens != 60_000-cost || plan.CacheWriteTokens != 100+20_000+9_000+500+300+cost {
		t.Errorf("freed %d, cached again %d", plan.FreedTokens, plan.CacheWriteTokens)
	}
	if got := s.PlanPrune(pieces, 120_900, 200_000); len(got) != 1 || !isEdit(got[0], 12, note) {
		t.Errorf("PlanPrune gives %+v", got)
	}
	// The model record moves the stages: 45,000 tokens are the second stage of a threshold of
	// 60,000, and below the first stage of the 150,000 that follow from the window.
	if got := newSaver(Config{CompactAt: 60_000}).PlanPrune(pieces, 45_000, 200_000); len(got) != 1 || got[0].Index != 12 {
		t.Errorf("with the threshold of the model record: %+v, want one edit of piece 12", got)
	}
	if got := newSaver(Config{}).PlanPrune(pieces, 45_000, 200_000); got != nil {
		t.Errorf("pruned below half of the threshold of the window: %+v", got)
	}
	if got := newSaver(Config{CompactAt: 60_000}).PlanPrune(pieces, 29_999, 200_000); got != nil {
		t.Errorf("pruned below half of the threshold: %+v", got)
	}
	for _, window := range []int{0, -1} {
		if got := s.PlanPrune(pieces, 120_900, window); got != nil {
			t.Errorf("pruned without a known window: %+v", got)
		}
	}
	if got := s.PlanPrune(nil, 120_900, 200_000); got != nil {
		t.Errorf("pruned nothing: %+v", got)
	}
}

// The results of one piece are pruned one by one: the last two are two results, not two pieces.
func TestPlanCountsEveryResult(t *testing.T) {
	pieces := []compact.PieceInfo{
		{Index: 4, Tokens: 30_000},
		{Index: 5, Tokens: 61_250, Results: []compact.ResultInfo{
			{Tool: "read", Path: "/workspace/src/a.go", Tokens: 60_000, Lines: 900},
			{Tool: "edit", Path: "/workspace/src/b.go", Tokens: 1_000, Keep: true},
			{Tool: "grep", Pattern: "seed", Tokens: 150}, // too small; 100 tokens of the piece belong to no result
		}},
		{Index: 6, Tokens: 20_000},
		{Index: 7, Tokens: 9_300, Results: []compact.ResultInfo{
			{Tool: "bash", Command: "make test", Tokens: 9_000}, {Tool: "bash", Command: "make lint", Tokens: 300},
		}},
	}
	s := newSaver(Config{WorkDir: "/workspace"})
	plan := s.Plan(pieces, 120_900, 200_000) // the second stage, which keeps 10,000 recent tokens
	const note = "[pruned by token saving] This earlier read result of src/a.go (900 lines, about 60000 tokens) was taken out of the context to save tokens. Run the tool again if you still need it."
	if len(plan.Edits) != 1 || !isEdit(plan.Edits[0], 5, note, "", "") {
		t.Fatalf("edits %+v", plan.Edits)
	}
	cost := s.count(note)
	if plan.FreedTokens != 60_000-cost || plan.CacheWriteTokens != 1_000+150+20_000+9_300+cost {
		t.Errorf("freed %d, cached again %d", plan.FreedTokens, plan.CacheWriteTokens)
	}
	// A piece whose results are known to be none has nothing to replace, whatever ToolResult says.
	pieces[1].Results, pieces[1].ToolResult = []compact.ResultInfo{}, true
	if got := s.PlanPrune(pieces, 120_900, 200_000); got != nil {
		t.Errorf("pruned a piece without results: %+v", got)
	}
}

func TestTrimmingOfTheCorpus(t *testing.T) {
	type vector struct {
		ID     string
		Result struct {
			ToolName string
			Content  []corpusPart
			Details  struct{ FullOutputPath string }
			Nested   bool
		}
		Expect *struct {
			Text        corpusText
			SavedTokens int `json:"saved_tokens"`
		}
	}
	ran := 0
	for _, v := range loadVectors[vector](t, "trim.json") {
		if v.Result.Nested || len(v.Result.Content) != 1 {
			// The caller decides these: ToolResult gets the text of a whole result that a model
			// reads, and is not called for another one (docs/built/FX-20.md).
			if v.ID != "call-of-a-script" && v.ID != "two-blocks" {
				t.Errorf("%s: not run", v.ID)
			}
			continue
		}
		ran++
		t.Run(v.ID, func(t *testing.T) {
			full := v.Result.Details.FullOutputPath
			if full == "" {
				full = "<full-output>"
			}
			body := []byte(v.Result.Content[0].Text)
			s := newSaver(Config{})
			got, changed := s.ToolResult(compact.ToolCallInfo{Tool: v.Result.ToolName}, body, full)
			if string(body) != string(v.Result.Content[0].Text) {
				t.Error("the body was changed in place")
			}
			if v.Expect == nil {
				if changed || string(got) != string(body) {
					t.Fatalf("trimmed to\n%s", got)
				}
				return
			}
			if !changed || string(got) != string(v.Expect.Text) {
				t.Fatalf("changed: %v\n%s\nwant\n%s", changed, got, v.Expect.Text)
			}
			// The old code named a longer path when it saved this number, so ours may be smaller.
			if saved := s.count(string(body)) - s.count(string(got)); saved < v.Expect.SavedTokens {
				t.Errorf("%d tokens saved, want %d at least", saved, v.Expect.SavedTokens)
			}
		})
	}
	if ran != 13 {
		t.Errorf("%d vectors ran, want 13", ran)
	}
}

func TestErrorLinesOfTheCorpus(t *testing.T) {
	type vector struct {
		ID, Line string
		Expect   bool
	}
	s := newSaver(Config{})
	for _, v := range loadVectors[vector](t, "error-lines.json") {
		if got := s.isErrorLine(v.Line); got != v.Expect {
			t.Errorf("%s: %q is an error line: %v, want %v", v.ID, v.Line, got, v.Expect)
		}
	}
}

// Long lines are cut in every tool's output, and never inside a character.
func TestTrimmingByBytes(t *testing.T) {
	s := newSaver(Config{})
	trim := func(body, full string) (string, bool) {
		out, changed := s.ToolResult(compact.ToolCallInfo{Tool: "fetch"}, []byte(body), full)
		return string(out), changed
	}
	fits := strings.Repeat("x", trimBytes)
	if _, changed := trim(fits, "ref"); changed {
		t.Error("an output of 16 KiB was cut")
	}
	long := "start " + strings.Repeat("é", 20_000) + " end"
	if _, changed := trim(long, ""); changed {
		t.Error("an output was cut although nothing says where the whole one is")
	}
	got, changed := trim(long, "ref")
	head, rest, _ := strings.Cut(got, "\n")
	if !changed || !strings.HasPrefix(rest, "start é") || !strings.HasSuffix(rest, "é end") || strings.ContainsRune(rest, '\uFFFD') {
		t.Fatalf("changed: %v, %.80q ... %q", changed, got, got[max(0, len(got)-40):])
	}
	dropped := 0
	if _, err := fmt.Sscanf(rest[strings.Index(rest, "… "):], "… %d bytes …", &dropped); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("[output trimmed to %d of %d bytes by token saving: the middle of long lines is left out. Full output: ref]",
		len(long)-dropped, len(long))
	if head != want {
		t.Errorf("first line\n%s\nwant\n%s", head, want)
	}
	if kept := len(rest) - len(gapMark(dropped, "byte")); kept != len(long)-dropped || kept > trimBytes {
		t.Errorf("%d bytes kept of %d, %d left out", kept, len(long), dropped)
	}

	// Short lines stay whole and leave their part to the long one.
	short := strings.Repeat("short line\n", 59)
	got, changed = trim(short+strings.Repeat("x", 17_000), "ref")
	_, rest, _ = strings.Cut(got, "\n")
	cut, whole := strings.CutPrefix(rest, short)
	if !changed || !whole {
		t.Fatalf("changed: %v, the short lines are whole: %v", changed, whole)
	}
	if kept, want := strings.Count(cut, "x"), trimBytes-59*len("short line"); kept != want {
		t.Errorf("%d bytes of the long line kept, want %d", kept, want)
	}

	// Both at once: error lines and tail, then their middles.
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = "error: " + strings.Repeat("y", 5_000)
	}
	got, changed = trim(strings.Join(lines, "\n"), "ref")
	if !changed || !strings.HasPrefix(got, "[output trimmed to 50 of 200 lines by token saving: 30 error lines (150 more error lines only in the file)") {
		t.Fatalf("changed: %v, %.200q", changed, got)
	}
	if most := trimBytes + 100*30; len(got) > most {
		t.Errorf("%d bytes are left, want %d at most", len(got), most)
	}
}

func TestReadCacheOfTheCorpus(t *testing.T) {
	type vector struct {
		ID    string
		Steps []struct {
			Read *struct {
				Path    string
				Input   json.RawMessage
				Text    corpusText
				Content []corpusPart
				IsError bool `json:"is_error"`
				Nested  bool
			}
			Stat *struct {
				MtimeMS json.Number `json:"mtime_ms"`
				Size    json.Number
				IsFile  *bool `json:"is_file"`
			}
			Forget string
			Clear  bool
		}
		Expect []*struct {
			Note        string
			SavedTokens int `json:"saved_tokens"`
		}
	}
	for _, v := range loadVectors[vector](t, "read-cache.json") {
		t.Run(v.ID, func(t *testing.T) {
			s := newSaver(Config{WorkDir: "/workspace"})
			reads := 0
			for i, step := range v.Steps {
				switch {
				case step.Clear:
					s.ContextRebuilt()
					continue
				case step.Forget != "":
					s.ToolResult(compact.ToolCallInfo{Tool: "edit", Target: step.Forget}, []byte("ok"), "")
					continue
				}
				r := step.Read
				arguments, err := core.CanonicalJSON(r.Input)
				if err != nil {
					t.Fatal(err)
				}
				call := compact.ToolCallInfo{Tool: "read", Target: r.Path, Digest: core.DigestOf("read", arguments)}
				// The tool host gives a hash for a text it read from a file, and for nothing else. The
				// time and the size of the vector stand for the content of the file (DV-50).
				if f := step.Stat; f != nil && (f.IsFile == nil || *f.IsFile) && !r.IsError && !r.Nested && r.Content == nil {
					call.ContentHash = sha256.Sum256([]byte(f.MtimeMS + " " + f.Size))
				}
				got, changed := s.ToolResult(call, []byte(r.Text), "")
				want := v.Expect[reads]
				reads++
				if v.ID == "same-file-other-spelling" {
					want = nil // DV-50: another spelling is another read
				}
				if want == nil {
					if changed || string(got) != string(r.Text) {
						t.Errorf("step %d: %q", i, got)
					}
					continue
				}
				if saved := s.count(string(r.Text)) - s.count(string(got)); !changed || string(got) != want.Note || saved != want.SavedTokens {
					t.Errorf("step %d: changed %v, %d tokens saved, %q; want %d, %q", i, changed, saved, got, want.SavedTokens, want.Note)
				}
			}
			if reads != len(v.Expect) {
				t.Errorf("%d reads, %d answers", reads, len(v.Expect))
			}
		})
	}
}

// A note may point only at a text the model still has.
func TestPruningForgetsTheReads(t *testing.T) {
	s := newSaver(Config{})
	call := compact.ToolCallInfo{Tool: "read", Target: "a", ContentHash: [32]byte{1}}
	body := []byte(strings.Repeat("a line of the file\n", 100))
	s.ToolResult(call, body, "")
	pieces := []compact.PieceInfo{
		{Tokens: 80_000, ToolResult: true},
		{Index: 1, Tokens: 20_000},
		{Index: 2, Tokens: 50, ToolResult: true},
		{Index: 3, Tokens: 50, ToolResult: true},
	}
	if got := s.PlanPrune(pieces, 10, 100_000); got != nil {
		t.Fatalf("pruned below the first stage: %+v", got)
	}
	if got := s.PlanPrune(pieces, 100_100, 100_000); len(got) != 1 {
		t.Fatalf("%d edits", len(got))
	}
	if got, changed := s.ToolResult(call, body, ""); changed {
		t.Errorf("after pruning the read gives %q", got)
	}
	if got, changed := s.ToolResult(call, body, ""); !changed {
		t.Errorf("the read after that gives %.40q", got)
	}
}

func TestRoutingOfTheCorpus(t *testing.T) {
	type model struct {
		Provider, ID             string
		ContextWindow, MaxTokens int
		Reasoning                bool
		Input                    []string
		Cost                     struct{ Input, Output float64 }
	}
	type vector struct {
		ID      string
		Request *struct {
			TaskClass                         string
			Current                           model
			Candidates                        []model
			MinContextTokens, MinOutputTokens int
		}
		Outcome *struct {
			TaskClass                 string
			From, To                  struct{ ID string }
			CostUSD, WouldHaveCostUSD float64
		}
		Expect struct {
			Price  float64
			Choice *struct{ Provider, ID string }
			Saving float64
			Line   string
		}
	}
	classes := map[string]TaskClass{"summarise": ClassSummary, "search": ClassSearch, "review": ClassReview}
	convert := func(m model) Model {
		out := Model{
			Provider: m.Provider, ID: m.ID, Window: m.ContextWindow, MaxOutput: m.MaxTokens, Reasoning: m.Reasoning,
			InputPrice: m.Cost.Input, OutputPrice: m.Cost.Output,
		}
		for _, input := range m.Input {
			out.TakesText = out.TakesText || input == "text"
		}
		return out
	}
	for _, v := range loadVectors[vector](t, "routing.json") {
		t.Run(v.ID, func(t *testing.T) {
			if o := v.Outcome; o != nil {
				got := RouteOutcome{Class: classes[o.TaskClass], From: o.From.ID, To: o.To.ID, Cost: o.CostUSD, OnOwnModel: o.WouldHaveCostUSD}
				if got.Saving() != v.Expect.Saving || got.Line() != v.Expect.Line {
					t.Errorf("saving %v, %q\nwant %v, %q", got.Saving(), got.Line(), v.Expect.Saving, v.Expect.Line)
				}
				return
			}
			r := RouteRequest{
				Class: classes[v.Request.TaskClass], Current: convert(v.Request.Current),
				MinContextTokens: v.Request.MinContextTokens, MinOutputTokens: v.Request.MinOutputTokens,
			}
			if r.Class == 0 {
				t.Fatalf("unknown class %q", v.Request.TaskClass)
			}
			for _, m := range v.Request.Candidates {
				r.Candidates = append(r.Candidates, convert(m))
			}
			if got := r.Current.Price(); got != v.Expect.Price {
				t.Errorf("price %v, want %v", got, v.Expect.Price)
			}
			got, ok := Route(r)
			want := v.Expect.Choice
			if ok != (want != nil) || ok && (got.Provider != want.Provider || got.ID != want.ID) {
				t.Errorf("picked %v %q, want %+v", ok, got.ID, want)
			}
		})
	}
}

// The summary of a run goes to a cheaper model only when that one can read as much.
func TestRouteModel(t *testing.T) {
	model := func(id string, window int, price float64) Model {
		return Model{
			Provider: "p", ID: id, Ref: port.ConnectionRef{Model: id}, Window: window, MaxOutput: 32_000,
			TakesText: true, InputPrice: price, OutputPrice: price,
		}
	}
	cfg := Config{
		Current:    model("large", 200_000, 10),
		Candidates: []Model{model("tiny", 100_000, 1), model("small", 200_000, 2), model("medium", 200_000, 5)},
	}
	if ref, ok := New(cfg).RouteModel(compact.SubTaskSummary); !ok || ref.Model != "small" {
		t.Errorf("the summary runs on %q, %v", ref.Model, ok)
	}
	if ref, ok := New(cfg).RouteModel(0); ok {
		t.Errorf("an unknown sub-task runs on %q", ref.Model)
	}
	if ref, ok := New(Config{}).RouteModel(compact.SubTaskSummary); ok {
		t.Errorf("without candidates the summary runs on %q", ref.Model)
	}
	cfg.Current.Window = 0
	if ref, ok := New(cfg).RouteModel(compact.SubTaskSummary); ok {
		t.Errorf("without a known window the summary runs on %q", ref.Model)
	}
}

func TestSavingsOfTheCorpus(t *testing.T) {
	type vector struct {
		ID      string
		Preview *struct {
			TokensBefore, SummarizedTokens, PreviousSummaryTokens, FileListTokens, SummaryMaxTokens int
			SplitTurn                                                                               bool
		}
		Outcome *struct{ TokensBefore, TokensAfter int }
		Expect  struct {
			SummaryTokens int `json:"summary_tokens"`
			Saving        int
			Before, After string
		}
	}
	for _, v := range loadVectors[vector](t, "savings.json") {
		t.Run(v.ID, func(t *testing.T) {
			estimate := -1
			if p := v.Preview; p != nil {
				got := CompactionPreview{
					TokensBefore: p.TokensBefore, SummarizedTokens: p.SummarizedTokens, PreviousSummary: p.PreviousSummaryTokens,
					FileLists: p.FileListTokens, SplitsTurn: p.SplitTurn, MaxOutput: p.SummaryMaxTokens,
				}
				estimate = got.ExpectedSaving()
				if s := got.ExpectedSummary(); s != v.Expect.SummaryTokens || estimate != v.Expect.Saving || got.Line() != v.Expect.Before {
					t.Errorf("a summary of %d saves %d: %q\nwant %d, %d: %q",
						s, estimate, got.Line(), v.Expect.SummaryTokens, v.Expect.Saving, v.Expect.Before)
				}
			}
			if o := v.Outcome; o != nil {
				if got := CompactionLine(o.TokensBefore, o.TokensAfter, estimate); got != v.Expect.After {
					t.Errorf("%q\nwant\n%q", got, v.Expect.After)
				}
			}
		})
	}
}

// Two runs never see each other's reads.
func TestSaversShareNothing(t *testing.T) {
	call := compact.ToolCallInfo{Tool: "read", Target: "a", ContentHash: [32]byte{1}}
	body := []byte(strings.Repeat("a line of the file\n", 100))
	a, b := New(Config{}), New(Config{})
	a.ToolResult(call, body, "")
	if got, changed := b.ToolResult(call, body, ""); changed {
		t.Errorf("the second run gets %q for its first read", got)
	}
	if _, changed := a.ToolResult(call, body, ""); !changed {
		t.Error("the first run gets the text of its second read again")
	}
}
