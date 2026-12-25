package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/session"
)

// testKey holds characters that JSON writes in another form, so it has two forms that must not get out.
const testKey = `test-key-"7f3a"-value`

// bubble runs a test with the key in the environment, in a bubble of synctest: a second of waiting takes no time.
func bubble(t *testing.T, name string, test func(t *testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Setenv("FINGERS_TEST_KEY", testKey)
		synctest.Test(t, func(t *testing.T) {
			settle(t)
			test(t)
		})
	})
}

// told is what a run of the command line wrote.
type told struct {
	out, errs string
	err       error
}

// task runs the command run with these settings.
func task(t *testing.T, cfg *config, p *provider, w *workshop, text string) told {
	t.Helper()
	cfg.rest = []string{text}
	out, errs := &syncText{}, &syncText{}
	err := partsOf(p, w).runTask(t.Context(), cfg, newTerminal(cfg, strings.NewReader(""), out, errs))
	return told{out.String(), errs.String(), err}
}

func linesOf(t *testing.T, text string) (out []object) {
	t.Helper()
	for line := range strings.Lines(text) {
		var o object
		if err := json.Unmarshal([]byte(line), &o); err != nil {
			t.Fatalf("%q is no JSON: %v", line, err)
		}
		out = append(out, o)
	}
	return out
}

// loopScenario is what the test reads of a scenario of conformance/loop.
type loopScenario struct {
	Tools []struct {
		Name, Effect string
		Schema       json.RawMessage
	}
	Model []struct {
		Events []struct {
			T, V, ID, Name, Reason string
			Args                   json.RawMessage
		}
	}
	ToolResults map[string]struct {
		Text    string
		AfterMs int
	}
	Inputs []struct{ Prompt string }
	Expect struct {
		Events []struct{ Type, Call string }
	}
}

// TestEventOrder: run -json writes the events of the loop corpus in their order.
func TestEventOrder(t *testing.T) {
	for _, name := range []string{"event-order-002", "changes-in-order-013", "reads-in-parallel-017", "cut-answer-runs-no-tool-008"} {
		bubble(t, name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("../../conformance/loop", name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var s loopScenario
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatal(err)
			}
			w := &workshop{folder: t.TempDir(), reads: map[string]bool{}}
			for _, tool := range s.Tools {
				w.defs = append(w.defs, port.ToolDef{Name: tool.Name, Description: "A tool.", Schema: tool.Schema})
				w.reads[tool.Name] = tool.Effect == "reads"
			}
			w.does = func(call, _ string, _ json.RawMessage) (string, bool) {
				result := s.ToolResults[call]
				time.Sleep(time.Duration(result.AfterMs) * time.Millisecond)
				return result.Text, false
			}
			p := &provider{}
			for _, turn := range s.Model {
				var a said
				for _, e := range turn.Events {
					switch e.T {
					case "text":
						a.text += e.V
					case "tool_call":
						a.calls = append(a.calls, saidCall{e.ID, e.Name, string(e.Args)})
					case "stop":
						a.stop = map[string]string{"end": "end_turn", "tool_use": "tool_use", "length": "max_tokens"}[e.Reason]
					}
				}
				p.answers = append(p.answers, a)
			}
			var want []string
			for _, e := range s.Expect.Events {
				switch e.Type {
				case "message_update", "tool_execution_update":
				case "run_idle":
					want = append(want, "agent_settled")
				default:
					want = append(want, strings.TrimSpace(e.Type+" "+e.Call))
				}
			}

			cfg := settingsOf(w.folder)
			cfg.json, cfg.unattended = true, true
			ran := task(t, cfg, p, w, s.Inputs[0].Prompt)
			if ran.err != nil {
				t.Fatalf("%v\n%s", ran.err, ran.errs)
			}
			var got []string
			for _, o := range linesOf(t, ran.out) {
				kind, _ := o["type"].(string)
				if kind == "message_update" || kind == "tool_execution_update" {
					continue
				}
				call, _ := o["toolCallId"].(string)
				got = append(got, strings.TrimSpace(kind+" "+call))
			}
			if !slices.Equal(got, want) {
				t.Errorf("the events are\n%v\nwant\n%v", got, want)
			}
		})
	}
}

// TestKeyStaysInside: the key of the provider goes to the provider and nowhere else, also when a command finds it.
func TestKeyStaysInside(t *testing.T) {
	bubble(t, "run", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		w.does = func(string, string, json.RawMessage) (string, bool) {
			return "KEY=" + testKey + "\nJSON=" + jsonOf(t, testKey), false
		}
		p := &provider{answers: []said{
			{calls: []saidCall{{"toolu_1", "bash", `{"command":"env"}`}}},
			{text: "There is a variable."},
		}}
		cfg := settingsOf(w.folder)
		cfg.json, cfg.unattended, cfg.session = true, true, filepath.Join(w.folder, "session.jsonl")
		ran := task(t, cfg, p, w, "Show the environment.")
		if ran.err != nil {
			t.Fatal(ran.err)
		}
		if len(p.sent) != 2 {
			t.Fatalf("%d model calls, want 2", len(p.sent))
		}
		for i, h := range p.headers {
			if h.Get("X-Api-Key") != testKey {
				t.Errorf("request %d has no key", i+1)
			}
		}
		file, err := os.ReadFile(cfg.session)
		if err != nil {
			t.Fatal(err)
		}
		quoted := strings.Trim(jsonOf(t, testKey), `"`)
		for name, text := range map[string]string{
			"the events": ran.out, "the messages": ran.errs, "the session file": string(file), "the requests": strings.Join(p.sent, ""),
		} {
			if strings.Contains(text, "7f3a") || strings.Contains(text, quoted) {
				t.Errorf("%s have the key:\n%s", name, text)
			}
		}
		if !strings.Contains(p.sent[1], hiddenKey) || !strings.Contains(string(file), hiddenKey) {
			t.Error("the result does not say that something was taken out")
		}
		if info, err := os.Stat(cfg.session); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("the session file has the mode %v, %v", info.Mode(), err)
		}
	})

	// A failure of the provider that repeats the key reaches nobody either.
	bubble(t, "failure", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{status: 401, fault: `{"error":{"message":` + jsonOf(t, "bad key "+testKey) + `}}`}}}
		ran := task(t, settingsOf(w.folder), p, w, "Hello.")
		if ran.err == nil {
			t.Fatal("a run without an answer ended well")
		}
		if text := ran.out + ran.errs + ran.err.Error(); strings.Contains(text, "7f3a") {
			t.Errorf("the key got out:\n%s", text)
		}
	})
}

// TestCarryOn: a session file is carried on with everything that was said, and gets the new entries behind the old ones.
func TestCarryOn(t *testing.T) {
	bubble(t, "session", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		cfg := settingsOf(w.folder)
		cfg.session = filepath.Join(w.folder, "session.jsonl")
		for i, prompt := range []string{"First question.", "Second question."} {
			p := &provider{answers: []said{{text: "Answer to: " + prompt}}}
			ran := task(t, cfg, p, w, prompt)
			if ran.err != nil || ran.out != "Answer to: "+prompt+"\n" {
				t.Fatalf("run %d wrote %q, %v", i+1, ran.out, ran.err)
			}
			if i == 1 && (!strings.Contains(p.sent[0], "First question.") || !strings.Contains(p.sent[0], "Answer to: First")) {
				t.Errorf("the second run does not know the first one: %s", p.sent[0])
			}
		}
		_, es, err := readSession(cfg.session)
		if err != nil || len(es) != 4 {
			t.Fatalf("the file has %d entries, %v, want 4", len(es), err)
		}
		for i := range es[1:] {
			if es[i+1].ParentID != es[i].ID {
				t.Errorf("entry %d does not follow the one before it", i+2)
			}
		}
	})
}

// TestCompaction: a conversation that is too long for the model goes on with a summary, and the session file says from where.
func TestCompaction(t *testing.T) {
	const road = "The old road leads past the mill. "
	for name, before := range map[string][]string{
		"one long message": {strings.Repeat(road, 2000)},
		"several messages": {strings.Repeat(road, 700), strings.Repeat(road, 700), strings.Repeat(road, 700)},
	} {
		bubble(t, name, func(t *testing.T) {
			w := newWorkshop(t.TempDir())
			cfg := settingsOf(w.folder)
			cfg.json, cfg.session = true, filepath.Join(w.folder, "session.jsonl")
			for _, prompt := range before {
				if ran := task(t, cfg, &provider{answers: []said{{text: "I know the road."}}}, w, prompt); ran.err != nil {
					t.Fatal(ran.err)
				}
			}
			cfg.Models[0].CompactAt = 8000
			p := &provider{answers: []said{{text: "SUMMARY: a road past a mill."}, {text: "Left."}}}
			ran := task(t, cfg, p, w, "Where do I turn?")
			if ran.err != nil {
				t.Fatal(ran.err)
			}
			if len(p.sent) != 2 {
				t.Fatalf("%d model calls, want the summary and the answer\n%s", len(p.sent), ran.out)
			}
			if strings.Contains(p.sent[1], road) || !strings.Contains(p.sent[1], "SUMMARY: a road past a mill.") ||
				!strings.Contains(p.sent[1], "Where do I turn?") {
				t.Errorf("the model reads %.3000s", p.sent[1])
			}
			if !strings.Contains(ran.out, `"type":"compaction_end"`) {
				t.Error("nobody was told of the compaction")
			}

			// The next run reads the summary from the file, and what came after it.
			p = &provider{answers: []said{{text: "Yes."}}}
			if ran := task(t, cfg, p, w, "Sure?"); ran.err != nil {
				t.Fatal(ran.err)
			}
			if strings.Contains(p.sent[0], road) || !strings.Contains(p.sent[0], "SUMMARY: a road past a mill.") ||
				!strings.Contains(p.sent[0], "Left.") {
				t.Errorf("the next run reads %.3000s", p.sent[0])
			}

			// The summary of a session is read by the summary after it.
			p = &provider{answers: []said{{text: "I know the road."}}}
			cfg.Models[0].CompactAt = 0
			if ran := task(t, cfg, p, w, strings.Repeat(road, 2000)); ran.err != nil {
				t.Fatal(ran.err)
			}
			cfg.Models[0].CompactAt = 8000
			p = &provider{answers: []said{{text: "SECOND SUMMARY."}, {text: "Right."}}}
			if ran := task(t, cfg, p, w, "And then?"); ran.err != nil {
				t.Fatal(ran.err)
			}
			if len(p.sent) != 2 || !strings.Contains(p.sent[0], "SUMMARY: a road past a mill.") {
				t.Errorf("the second summary does not know the first: %d calls", len(p.sent))
			}
		})
	}
}

// otherDoor is a door with a memory and with a person who can change a call.
type otherDoor struct {
	*terminal
	key    string
	decide func(call rpc.ToolCall) rpc.Decision
}

func (d otherDoor) MemoryKey() string { return d.key }

func (d otherDoor) Check(ctx context.Context, call rpc.ToolCall) rpc.Decision {
	if d.decide == nil {
		return d.terminal.Check(ctx, call)
	}
	return d.decide(call)
}

func (d otherDoor) Recall(context.Context, string, int) ([]rpc.MemoryItem, error) {
	return []rpc.MemoryItem{{Ref: "m1", Kind: "fact", Text: "Use make {{kind}}."}}, nil
}

func (d otherDoor) Remember(context.Context, string, string) (id, mergedInto string, err error) {
	return "", "", errors.New("away")
}

// openTest opens a conversation behind a door, with these entries in it.
func openTest(t *testing.T, d otherDoor, conf rpc.Configure, p *provider, w *workshop, es []session.Entry) *talk {
	t.Helper()
	d.terminal = &terminal{out: &syncText{}, errs: &syncText{}, unattended: true, hide: func(b []byte) []byte { return b }}
	conf.Workspace = w.folder
	set := settingsOf(w.folder)
	talk, err := partsOf(p, w).openTalk(d, conf, set, set.Models[0], false)
	if err != nil {
		t.Fatal(err)
	}
	header, err := talk.freshHeader(w.folder)
	if err == nil {
		err = talk.Replace(t.Context(), header, es)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := talk.Close(); err != nil {
			t.Error(err)
		}
	})
	return talk
}

func send(t *testing.T, talk *talk, text string, memory *rpc.Memory) {
	t.Helper()
	err := talk.Send(t.Context(), rpc.Message{
		Mode: rpc.Prompt, Text: text, Accepted: func(rpc.Disposition, *rpc.Memory) *rpc.Memory { return memory },
	})
	if err != nil {
		t.Fatal(err)
	}
	<-talk.settled()
}

func entriesOf(t *testing.T, lines ...string) []session.Entry {
	t.Helper()
	head := `{"type":"session","version":3,"id":"s","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/"}` + "\n"
	_, es, err := session.Read(strings.NewReader(head + strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return es
}

const foreignEntry = `{"type":"custom","id":"m","parentId":null,"timestamp":"2026-01-01T00:00:00.000Z",` +
	`"customType":"veyra.memory.context","data":{"key":"hands-run:other","text":"Secret of another one.","tokens":5}}`

// TestMemory: the model reads the memory that was accepted for this message and no other, and every result says whose it is.
func TestMemory(t *testing.T) {
	bubble(t, "accepted", func(t *testing.T) {
		p := &provider{answers: []said{{text: "Yes."}}}
		talk := openTest(t, otherDoor{key: "own"}, rpc.Configure{}, p, newWorkshop(t.TempDir()), nil)
		send(t, talk, "Hello.", &rpc.Memory{Key: "own", Text: "Use make."})
		if !strings.Contains(p.sent[0], "Use make.") || !strings.Contains(p.sent[0], "What the memory remembers") {
			t.Errorf("the model does not read the memory: %s", p.sent[0])
		}
	})
	bubble(t, "of another run", func(t *testing.T) {
		p := &provider{answers: []said{{text: "Yes."}}}
		talk := openTest(t, otherDoor{key: "own"}, rpc.Configure{}, p, newWorkshop(t.TempDir()), entriesOf(t, foreignEntry))
		send(t, talk, "Hello.", nil)
		if strings.Contains(p.sent[0], "Secret of another one.") {
			t.Error("the model reads the memory of another run")
		}
	})
	bubble(t, "in a session file", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		cfg := settingsOf(w.folder)
		cfg.session = filepath.Join(w.folder, "session.jsonl")
		stamp := `"timestamp":"2026-01-01T00:00:00.000Z"`
		es := entriesOf(t, foreignEntry,
			`{"type":"message","id":"u","parentId":"m",`+stamp+`,"message":{"role":"user","content":"Look it up.","timestamp":1}}`,
			`{"type":"message","id":"a","parentId":"u",`+stamp+`,"message":{"role":"assistant","content":[{"type":"toolCall",`+
				`"id":"toolu_1","name":"memory_recall","arguments":{"query":"x"}}],"api":"anthropic-messages","provider":"anthropic",`+
				`"model":"claude-sonnet-4-5","stopReason":"toolUse","timestamp":2}}`,
			`{"type":"message","id":"r","parentId":"a",`+stamp+`,"message":{"role":"toolResult","toolCallId":"toolu_1",`+
				`"toolName":"memory_recall","content":[{"type":"text","text":"Secret of another one."}],`+
				`"details":{"owner":"hands-run:other"},"isError":false,"timestamp":3}}`)
		f, err := os.Create(cfg.session)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(session.Write(f, session.Header{Version: 3, ID: "s", Cwd: "/"}, es), f.Close()); err != nil {
			t.Fatal(err)
		}
		p := &provider{answers: []said{{text: "Yes."}}}
		if ran := task(t, cfg, p, w, "Go on."); ran.err != nil {
			t.Fatal(ran.err)
		}
		if strings.Contains(p.sent[0], "Secret of another one.") || !strings.Contains(p.sent[0], "Look it up.") ||
			!strings.Contains(p.sent[0], texts.Get("tools/memory/foreign_result.txt")) {
			t.Errorf("the model reads %s", p.sent[0])
		}
	})
	bubble(t, "tools", func(t *testing.T) {
		p := &provider{answers: []said{
			{calls: []saidCall{{"toolu_1", toolRecall, `{"query":"build"}`}, {"toolu_2", toolRemember, `{"text":"x"}`}}}, {text: "Yes."},
		}}
		talk := openTest(t, otherDoor{key: "own"}, rpc.Configure{MemoryRelay: true, Tools: []string{"read"}}, p, newWorkshop(t.TempDir()), nil)
		send(t, talk, "Hello.", nil)
		results := 0
		for _, raw := range talk.Messages() {
			var message object
			if err := json.Unmarshal(raw, &message); err != nil {
				t.Fatal(err)
			}
			if message["role"] == "toolResult" {
				results++
				if at(message, "details.owner") != "own" {
					t.Errorf("a result does not say whose memory it is: %s", raw)
				}
			}
		}
		if results != 2 {
			t.Errorf("%d results, want 2", results)
		}
		if !strings.Contains(p.sent[1], "Use make {{kind}}.") || !strings.Contains(p.sent[1], texts.Get("tools/memory/remember_unavailable.txt")) {
			t.Errorf("the model reads %s", p.sent[1])
		}
		if strings.Contains(p.sent[0], `"name":"bash"`) {
			t.Error("the model has a tool that the caller did not name")
		}
	})
}

// TestNamedTools: a tool that the caller did not name is not shown to the model, and does not run when the model calls it all the same.
func TestNamedTools(t *testing.T) {
	bubble(t, "bash is not named", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{calls: []saidCall{{"toolu_1", "bash", `{"command":"make"}`}}}, {text: "Done."}}}
		send(t, openTest(t, otherDoor{}, rpc.Configure{Tools: []string{"read"}}, p, w, nil), "Build it.", nil)
		if strings.Contains(p.sent[0], `"name":"bash"`) || !strings.Contains(p.sent[0], `"name":"read"`) {
			t.Errorf("the model has the wrong tools: %s", p.sent[0])
		}
		if ran := w.calls(); len(ran) > 0 {
			t.Errorf("these calls ran: %q", ran)
		}
	})
}

// TestDecisions: a call runs with the arguments that the person left it, and a refused one does not run.
func TestDecisions(t *testing.T) {
	for _, c := range []struct {
		name   string
		decide rpc.Decision
		ran    []string
		reads  string
	}{
		{"as it is", rpc.Decision{Args: json.RawMessage(`{"command":"rm -r build"}`)}, []string{`bash {"command":"rm -r build"}`}, "Tests: 12 passed"},
		{"changed", rpc.Decision{Args: json.RawMessage(`{"command":"make test"}`)}, []string{`bash {"command":"make test"}`}, "Tests: 12 passed"},
		{"refused", rpc.Decision{Refused: "Denied: no."}, nil, "Denied: no."},
	} {
		bubble(t, c.name, func(t *testing.T) {
			w := newWorkshop(t.TempDir())
			p := &provider{answers: []said{{calls: []saidCall{{"toolu_1", "bash", `{"command":"rm -r build"}`}}}, {text: "Done."}}}
			talk := openTest(t, otherDoor{decide: func(rpc.ToolCall) rpc.Decision { return c.decide }}, rpc.Configure{}, p, w, nil)
			send(t, talk, "Clean up.", nil)
			if ran := w.calls(); !slices.Equal(ran, c.ran) {
				t.Errorf("these calls ran: %q, want %q", ran, c.ran)
			}
			if len(p.sent) != 2 || !strings.Contains(p.sent[1], c.reads) {
				t.Errorf("the model does not read %q: %q", c.reads, p.sent)
			}
		})
	}
}

// TestQuestion: what only reads runs, everything else waits for a yes that was typed after the question.
func TestQuestion(t *testing.T) {
	refused := func(reason string) string {
		return strings.Replace(texts.Get("loop/denied.txt"), "{{reason}}", texts.Get("loop/"+reason+".txt"), 1)
	}
	bash := rpc.ToolCall{Name: "bash", Args: json.RawMessage(`{"command":"make"}`)}
	for _, c := range []struct {
		name   string
		call   rpc.ToolCall
		before string // typed before the question
		typed  string // typed after it; empty: nothing
		nobody bool
		alone  bool // -unattended
		stop   bool
		want   string // the refusal; empty: it runs
	}{
		{name: "a tool that reads", call: rpc.ToolCall{Name: "read", Args: json.RawMessage(`{"path":"a"}`)}, nobody: true},
		{name: "nobody there", call: bash, nobody: true, want: refused("denied_not_approved")},
		{name: "unattended", call: bash, nobody: true, alone: true},
		{name: "yes", call: bash, typed: "y"},
		{name: "no", call: bash, typed: "n", want: refused("denied_not_approved")},
		{name: "an empty line", call: bash, typed: " ", want: refused("denied_not_approved")},
		{name: "a yes too early", call: bash, before: "y", typed: "n", want: refused("denied_not_approved")},
		{name: "a tool nobody knows", call: rpc.ToolCall{Name: "fly", Args: json.RawMessage(`{}`)}, typed: "n", want: refused("denied_not_approved")},
		{name: "the run is stopped", call: bash, stop: true, want: refused("denied_stopped")},
	} {
		bubble(t, c.name, func(t *testing.T) {
			errs := &syncText{}
			link := &terminal{out: &syncText{}, errs: errs, unattended: c.alone, hide: func(b []byte) []byte { return b }}
			if !c.nobody {
				link.person = &typed{lines: make(chan string, 4)}
				if c.before != "" {
					link.person.lines <- c.before
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			answer := make(chan rpc.Decision, 1)
			go func() { answer <- link.Check(ctx, c.call) }()
			synctest.Wait()
			if !c.nobody {
				if len(answer) > 0 || !strings.Contains(errs.String(), "wants to run "+c.call.Name) {
					t.Fatalf("nobody was asked: %q", errs)
				}
				if c.stop {
					cancel()
				} else {
					link.person.lines <- c.typed
				}
			}
			d := <-answer
			if d.Refused != c.want || c.want == "" && string(d.Args) != string(c.call.Args) {
				t.Errorf("the answer is %q with %s, want %q", d.Refused, d.Args, c.want)
			}
		})
	}
	if got := visible("a\x1b[2Kb\u202ec\u200bd\n"); got != "a<U+001B>[2Kb<U+202E>c<U+200B>d<U+000A>" {
		t.Errorf("the question shows %q", got)
	}
	if got := plain("a\x1b[2K\r\u202eb\tc\n"); got != "a[2Kb\tc\n" {
		t.Errorf("an answer shows %q", got)
	}
	if watched(strings.NewReader(""), &syncText{}) {
		t.Error("a pipe counts as a person")
	}
}

// TestChat: every line is a message, and the next one knows the ones before.
func TestChat(t *testing.T) {
	bubble(t, "two lines", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "One."}, {text: "Two."}}}
		cfg, out := settingsOf(w.folder), &syncText{}
		in := strings.NewReader("first\n\nsecond\n")
		if err := partsOf(p, w).chat(t.Context(), cfg, newTerminal(cfg, in, out, &syncText{}), readTyped(in)); err != nil {
			t.Fatal(err)
		}
		if out.String() != "One.\nTwo.\n" {
			t.Errorf("the chat wrote %q", out)
		}
		if len(p.sent) != 2 || !strings.Contains(p.sent[1], "first") || !strings.Contains(p.sent[1], "One.") {
			t.Errorf("the second message does not know the first: %q", p.sent)
		}
	})
}

// TestCancel: the end of the context stops a run whose tool still works, and says so.
func TestCancel(t *testing.T) {
	bubble(t, "in a tool", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		w.does = func(string, string, json.RawMessage) (string, bool) { time.Sleep(time.Second); return "late", false }
		p := &provider{answers: []said{{calls: []saidCall{{"toolu_1", "bash", `{"command":"x"}`}}}, {text: "Done."}}}
		cfg, out, errs := settingsOf(w.folder), &syncText{}, &syncText{}
		cfg.unattended, cfg.rest = true, []string{"Go."}
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		err := partsOf(p, w).runTask(ctx, cfg, newTerminal(cfg, strings.NewReader(""), out, errs))
		if err == nil || !strings.Contains(err.Error(), "stopped") {
			t.Errorf("the run ended with %v", err)
		}
		if len(p.sent) != 1 {
			t.Errorf("%d model calls, want 1", len(p.sent))
		}
	})
}

// TestUsageOfASummary: what a summary used is counted once, with the next answer.
func TestUsageOfASummary(t *testing.T) {
	p := &modelPath{last: dialect.Usage{Input: 3, Output: 1}, more: dialect.Usage{Input: 10, Output: 2}}
	if u := p.used(); u.Input != 13 || u.Output != 3 {
		t.Errorf("used %+v", u)
	}
	if u := p.used(); u != (dialect.Usage{}) {
		t.Errorf("counted twice: %+v", u)
	}
}
