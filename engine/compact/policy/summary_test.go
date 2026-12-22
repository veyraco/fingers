package policy

import (
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// The requests of a summary, word for word, and what is stored. The vectors of the kind
// "branch" are the summary of a branch that a person left: nothing writes those any more
// (docs/port/MAP.md, section 6), and neither does this package. The same holds for branches.json.
func TestSummariesOfTheCorpus(t *testing.T) {
	type vector struct {
		ID, Kind     string
		Entries      []corpusEntry
		Settings     struct{ KeepRecentTokens int }
		Instructions string
		Replies      []struct {
			Text       string
			StopReason string `json:"stop_reason"`
			ToolCall   string `json:"tool_call"`
			Error      string
		}
		Expect struct {
			Requests []struct {
				Messages []struct {
					Role string
					Text corpusText
				}
			}
			Result *struct{ Summary string }
			Error  string
		}
	}
	stops := map[string]dialect.StopReason{
		"": dialect.StopEnd, "length": dialect.StopMaxOutput, "toolUse": dialect.StopToolCalls, "error": dialect.StopFailed,
	}
	ran := 0
	for _, v := range loadVectors[vector](t, "summaries.json") {
		if v.Kind == "branch" {
			continue
		}
		ran++
		t.Run(v.ID, func(t *testing.T) {
			tr := projected(t, v.Entries)
			cut := PlanCut(tr.pieces, v.Settings.KeepRecentTokens)
			in := SummaryInput{
				History:  tr.blocks[cut.Start:cut.Turn],
				Turn:     tr.blocks[cut.Turn:cut.Kept],
				Previous: tr.previous,
				Focus:    v.Instructions,
			}
			// The calls are made one after the other, as the caller makes them.
			answers := make(map[SummaryPart]string)
			failure := ""
			asked := 0
			for _, call := range SummaryRequest(in) {
				if asked == len(v.Expect.Requests) {
					t.Fatalf("a request too many: %.200q", call.Prompt)
				}
				want := v.Expect.Requests[asked].Messages
				if len(want) != 2 || want[0].Role != "system" || want[1].Role != "user" {
					t.Fatalf("the vector asks for %d messages", len(want))
				}
				if call.System != string(want[0].Text) {
					t.Errorf("request %d: system text %q", asked, call.System)
				}
				if call.Prompt != string(want[1].Text) {
					t.Errorf("request %d:\n%q\nwant\n%q", asked, call.Prompt, want[1].Text)
				}
				if asked == len(v.Replies) {
					asked++
					failure = "the vector has no reply left"
					break
				}
				reply := v.Replies[asked]
				asked++
				stop, ok := stops[reply.StopReason]
				if !ok {
					t.Fatalf("unknown stop reason %q", reply.StopReason)
				}
				a := SummaryAnswer{Stop: stop, Problem: reply.Error}
				if reply.Text != "" {
					a.Parts = append(a.Parts, dialect.AnswerPart{Kind: dialect.AnswerText, Text: []byte(reply.Text)})
				}
				if reply.ToolCall != "" {
					a.Parts = append(a.Parts, dialect.AnswerPart{Kind: dialect.AnswerToolCall, Tool: reply.ToolCall})
				}
				text, err := call.Part.Text(a)
				if err != nil {
					failure = err.Error()
					break
				}
				answers[call.Part] = text
			}
			if asked != len(v.Expect.Requests) {
				t.Errorf("%d requests, want %d", asked, len(v.Expect.Requests))
			}
			if failure != v.Expect.Error {
				t.Fatalf("error %q, want %q", failure, v.Expect.Error)
			}
			if v.Expect.Result == nil {
				return
			}
			got := MergeSummary(in, answers[SummaryHistory], answers[SummaryTurn], TouchedFiles(tr.files, in.History, in.Turn))
			if got != v.Expect.Result.Summary {
				t.Errorf("summary\n%q\nwant\n%q", got, v.Expect.Result.Summary)
			}
		})
	}
	if ran != 13 {
		t.Errorf("%d vectors of a compaction ran, want 13", ran)
	}
}

func TestNothingToSummarizeAsksNothing(t *testing.T) {
	fixed := []dialect.Block{{Kind: dialect.BlockMemory, Text: []byte("m")}, {Kind: dialect.BlockSystem, Text: []byte("s")}}
	if calls := SummaryRequest(SummaryInput{History: fixed, Previous: "old"}); len(calls) != 0 {
		t.Errorf("%d calls", len(calls))
	}
}

// Only a whole text answer may replace what it summarizes.
func TestAnAnswerThatIsNoSummaryIsRefused(t *testing.T) {
	text := []dialect.AnswerPart{{Kind: dialect.AnswerText, Text: []byte("one")}, {Kind: dialect.AnswerText, Text: []byte("two")}}
	if got, err := SummaryHistory.Text(SummaryAnswer{Stop: dialect.StopEnd, Parts: text}); err != nil || got != "one\ntwo" {
		t.Errorf("a whole answer: %q, %v", got, err)
	}
	for stop := dialect.StopReason(0); stop <= dialect.StopCancelled; stop++ {
		if stop == dialect.StopEnd {
			continue
		}
		if got, err := SummaryHistory.Text(SummaryAnswer{Stop: stop, Parts: text}); err == nil {
			t.Errorf("stop reason %d: %q is taken as a summary", stop, got)
		}
	}
	reasoning := []dialect.AnswerPart{{Kind: dialect.AnswerReasoning, Text: []byte("hm")}, {Kind: dialect.AnswerText, Text: []byte(" \n")}}
	if got, err := SummaryTurn.Text(SummaryAnswer{Stop: dialect.StopEnd, Parts: reasoning}); err == nil {
		t.Errorf("an answer without text: %q is taken as a summary", got)
	}
}

// A placeholder inside the conversation is text like any other.
func TestTextsInTheConversationAreNotFilled(t *testing.T) {
	in := SummaryInput{
		History:  []dialect.Block{{Kind: dialect.BlockUser, Text: []byte("{{conversation}} {{previous_summary}} {{prompt}}")}},
		Previous: "{{focus}}",
		Focus:    "{{prompt}}",
	}
	prompt := SummaryRequest(in)[0].Prompt
	for _, want := range []string{
		"[User]: {{conversation}} {{previous_summary}} {{prompt}}\n</conversation>",
		"<previous-summary>\n{{focus}}\n</previous-summary>",
		"Additional focus: {{prompt}}",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("%q is missing in\n%s", want, prompt)
		}
	}
}

func TestLongResultsAreCutBetweenCharacters(t *testing.T) {
	marker := func(n string) string { return "\n\n[... " + n + " more characters truncated]" }
	for _, c := range []struct{ name, text, want string }{
		{"fits", strings.Repeat("é", 2000), strings.Repeat("é", 2000)},
		{"one too many", strings.Repeat("é", 2001), strings.Repeat("é", 2000) + marker("1")},
		{"a pair fits", strings.Repeat("a", 1998) + "😀b", strings.Repeat("a", 1998) + "😀" + marker("1")},
		{"a pair is not split", strings.Repeat("a", 1999) + "😀", strings.Repeat("a", 1999) + marker("1")},
	} {
		if got := cutResult(c.text); got != c.want {
			t.Errorf("%s: %d bytes that end in %q", c.name, len(got), got[max(0, len(got)-60):])
		}
	}
}

// Arguments are written as JSON.stringify writes what JSON.parse read.
func TestCallTextWritesArgumentsAsJavaScript(t *testing.T) {
	for _, c := range []struct{ arguments, want string }{
		{`{}`, `t()`},
		{` { "b" : 1 , "a" : [ 1.50, -0, 1E3, 1e21, 1e-7, true, null ] } `, `t(b=1, a=[1.5,0,1000,1e+21,1e-7,true,null])`},
		{`{"x":{"b":1,"2":2,"1":1,"01":0,"4294967295":5,"4294967294":4}}`, `t(x={"1":1,"2":2,"4294967294":4,"b":1,"01":0,"4294967295":5})`},
		{`{"a":1,"b":2,"a":{"c":3,"c":4}}`, `t(a={"c":4}, b=2)`},
		{`{"a":"<&>\u2028\/\u00e9\n\u001f\ud83d\ude00"}`, "t(a=\"<&>\u2028/é\\n\\u001f😀\")"},
		{`{"a":"\ud83d x \ude00"}`, `t(a="\ud83d x \ude00")`},
		{`{"a":1e999,"b":"}\"]"}`, `t(a=null, b="}\"]")`},
		{`{"a":{},"b":[],"c":[{}]}`, `t(a={}, b=[], c=[{}])`},
		{`[1]`, `t()`},
		{`{"cut`, `t()`},
		{``, `t()`},
	} {
		p := dialect.AnswerPart{Kind: dialect.AnswerToolCall, Tool: "t", Arguments: []byte(c.arguments)}
		if got := callText(&p); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.arguments, got, c.want)
		}
	}
}

func TestTouchedFiles(t *testing.T) {
	call := func(tool, arguments string) dialect.AnswerPart {
		return dialect.AnswerPart{Kind: dialect.AnswerToolCall, Tool: tool, Arguments: []byte(arguments)}
	}
	blocks := []dialect.Block{{Kind: dialect.BlockAnswer, Parts: []dialect.AnswerPart{
		call("read", `{"path":"b"}`), call("read", `{"path":"a"}`), call("read", `{"path":"b"}`),
		call("edit", `{"path":"a"}`), call("write", `{"path":"old"}`), call("bash", `{"path":"no"}`),
		call("read", `{"path":""}`), call("read", `{"path":7}`), call("read", `["path"]`), call("write", `{"pa`),
	}}}
	before := Files{Read: []string{"old", "z"}, Modified: []string{"m"}}
	got := TouchedFiles(before, blocks, nil)
	if r, m := strings.Join(got.Read, " "), strings.Join(got.Modified, " "); r != "b z" || m != "a m old" {
		t.Errorf("read %q, modified %q", r, m)
	}
	if before.Read[0] != "old" || len(before.Read) != 2 {
		t.Errorf("the files of the compaction before became %+v", before)
	}
}
