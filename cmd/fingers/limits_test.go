package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/local"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
)

// acting asks for two tool calls, one that acts and one that only reads.
func acting(use dialect.Usage) said {
	return said{usage: use, calls: []saidCall{{"toolu_1", "bash", `{"command":"x"}`}, {"toolu_2", "read", `{"path":"a"}`}}}
}

// stoppedAtLimit checks that err is the stop by a limit, with the exit code for that and these words.
func stoppedAtLimit(t *testing.T, err error, words ...string) {
	t.Helper()
	if _, ok := errors.AsType[limitReached](err); !ok {
		t.Fatalf("the program ended with %v, want a limit", err)
	}
	if got := exitCode(err); got != exitLimit || got == exitOK {
		t.Errorf("the exit code is %d", got)
	}
	for _, w := range words {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%q does not say %q", err, w)
		}
	}
}

// TestNoCallAfterALimit: after a limit no tool runs, also not one that only reads and also with -unattended, and the model is not
// asked again. The session file can be carried on.
func TestNoCallAfterALimit(t *testing.T) {
	for _, c := range []struct {
		name   string
		limits rpc.Limits
		use    dialect.Usage
		words  []string
	}{
		{"model calls", rpc.Limits{Turns: 1}, dialect.Usage{}, []string{"limit of model calls", "-max-calls", "max_model_calls", "1 of 1"}},
		{"cost", rpc.Limits{CostUSD: 1}, dialect.Usage{Output: 100_000}, []string{"limit of cost", "-max-cost", "max_cost_usd", "$1.5 of $1"}},
	} {
		bubble(t, c.name, func(t *testing.T) {
			w := newWorkshop(t.TempDir())
			p := &provider{answers: []said{acting(c.use), {text: "Done."}}}
			cfg := settingsOf(w.folder)
			cfg.unattended, cfg.limits, cfg.session = true, c.limits, filepath.Join(t.TempDir(), "s.jsonl")
			got := task(t, cfg, p, w, "Go.")
			stoppedAtLimit(t, got.err, append(c.words, "-session "+cfg.session)...)
			if len(w.calls()) != 0 || len(p.requests()) != 1 {
				t.Errorf("after the limit the tools ran %q and the model was asked %d times", w.calls(), len(p.requests()))
			}

			next := &provider{answers: []said{{text: "Done."}}}
			cfg.limits = rpc.Limits{}
			if got := task(t, cfg, next, w, "Again."); got.err != nil || got.out != "Done.\n" {
				t.Fatalf("carried on: %q, %v", got.out, got.err)
			}
			if r := next.requests()[0]; !strings.Contains(r, "Go.") || !strings.Contains(r, "toolu_1") {
				t.Errorf("the session was not kept: %s", r)
			}
		})
	}
}

// TestATryThatIsMadeAgainCounts: a try that failed is a model call. It counts, it costs what the provider told, and after a
// limit no further try goes out.
func TestATryThatIsMadeAgainCounts(t *testing.T) {
	for _, c := range []struct {
		name   string
		limits rpc.Limits
		failed said
		words  string
		kept   bool // the session has the use of the try in an entry of its own
	}{
		{"model calls", rpc.Limits{Turns: 1}, said{status: 529, fault: `{"type":"error","error":{"type":"overloaded_error"}}`},
			"limit of model calls", false},
		{"cost", rpc.Limits{CostUSD: 1}, said{usage: dialect.Usage{Input: 1_000_000}, broken: true}, "limit of cost", true},
	} {
		bubble(t, c.name, func(t *testing.T) {
			w := newWorkshop(t.TempDir())
			p := &provider{answers: []said{c.failed, {text: "Done."}}}
			cfg := settingsOf(w.folder)
			cfg.limits, cfg.session = c.limits, filepath.Join(t.TempDir(), "s.jsonl")
			got := task(t, cfg, p, w, "Go.")
			stoppedAtLimit(t, got.err, c.words)
			if len(p.requests()) != 1 {
				t.Errorf("the model was asked %d times", len(p.requests()))
			}
			if strings.Contains(got.errs, "did not end in order") {
				t.Errorf("the run did not end in order: %q", got.errs)
			}
			raw, err := os.ReadFile(cfg.session)
			if err != nil {
				t.Fatal(err)
			}
			if kept := strings.Contains(string(raw), `"kind":"answer"`); kept != c.kept {
				t.Errorf("an entry of the use is kept: %v, in %s", kept, raw)
			}
		})
	}
}

// TestASummaryTriedThreeTimes: every try for a summary is a model call, also one that told no use, and after the limit
// no further try goes out.
func TestASummaryTriedThreeTimes(t *testing.T) {
	var sent []port.StepRequest
	cfg := settingsOf(t.TempDir())
	cfg.limits = rpc.Limits{Turns: 3}
	path := newModelPath(cfg, rpc.Network{}, false, func(map[string]local.Connection) port.ModelStepper {
		return stepper(func(r port.StepRequest) (port.StepStream, error) {
			sent = append(sent, r)
			return nil, errors.New("busy")
		})
	})
	link := newTerminal(cfg, strings.NewReader(""), &syncText{}, &syncText{})
	newTalk(link, rpc.Configure{}, cfg, cfg.Models[0], path)
	path.setLevel("high") // an answer gets the level, a summary does not
	summary := path.around(path, true)
	for range 4 {
		_, err := summary.Step(t.Context(), port.StepRequest{Conn: port.ConnectionRef{Model: cfg.Models[0].alias()}})
		if err == nil {
			t.Fatal("a try did not fail")
		}
	}
	if len(sent) != 3 {
		t.Fatalf("%d tries of the summary went out, want 3", len(sent))
	}
	for i, r := range sent {
		if r.Options.Reasoning != "" {
			t.Errorf("request %d is not one for a summary: it has the level %q", i+1, r.Options.Reasoning)
		}
	}
}

// stepper is a port.ModelStepper of one function.
type stepper func(port.StepRequest) (port.StepStream, error)

func (s stepper) Step(_ context.Context, r port.StepRequest) (port.StepStream, error) { return s(r) }

// TestATryOfASummaryCountsWithThoseOfTheAnswer: a summary that fails is a model call, and the tries of the answer after
// it count on top of it.
func TestATryOfASummaryCountsWithThoseOfTheAnswer(t *testing.T) {
	busy := said{status: 529, fault: `{"type":"error","error":{"type":"overloaded_error"}}`}
	bubble(t, "one of the summary, two of the answer", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "I know the road.", usage: firstUse}}}
		cfg := settingsOf(w.folder)
		cfg.session = filepath.Join(t.TempDir(), "s.jsonl")
		if got := task(t, cfg, p, w, strings.Repeat("The old road leads past the mill. ", 2000)); got.err != nil {
			t.Fatal(got.err)
		}
		cfg.Models[0].CompactAt, cfg.limits = 8000, rpc.Limits{Turns: 3}
		next := &provider{answers: []said{busy, busy, busy, busy, {text: "Done."}}}
		got := task(t, cfg, next, w, "Where do I turn?")
		stoppedAtLimit(t, got.err, "3 of 3")
		if n := len(next.requests()); n != 3 {
			t.Errorf("the model was asked %d times, want one try of the summary and two of the answer", n)
		}
	})
}

// TestLongestTime: the time ends a run that works, and also a chat that waits.
func TestLongestTime(t *testing.T) {
	bubble(t, "run", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		w.does = func(string, string, json.RawMessage) (string, bool) {
			time.Sleep(10 * time.Second)
			return "late", false
		}
		p := &provider{answers: []said{{calls: []saidCall{{"toolu_1", "bash", `{"command":"x"}`}}}, {text: "Done."}}}
		cfg := settingsOf(w.folder)
		cfg.unattended, cfg.limits = true, rpc.Limits{Duration: 5 * time.Second}
		got := task(t, cfg, p, w, "Go.")
		stoppedAtLimit(t, got.err, "limit of time", "-max-time", "max_time", "5s", "-session")
		if len(p.requests()) != 1 {
			t.Errorf("the model was asked %d times", len(p.requests()))
		}
	})
	bubble(t, "chat that waits", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "One."}}}
		cfg := settingsOf(w.folder)
		cfg.limits = rpc.Limits{Duration: 5 * time.Second}
		in, keyboard := io.Pipe()
		defer keyboard.Close()
		go func() { _, _ = io.WriteString(keyboard, "Go.\n") }()
		began := time.Now()
		err := partsOf(p, w).chat(t.Context(), cfg, newTerminal(cfg, in, &syncText{}, &syncText{}), readTyped(in))
		stoppedAtLimit(t, err, "limit of time")
		if took := time.Since(began); took != 5*time.Second {
			t.Errorf("the chat ended after %s", took)
		}
	})
}

// TestChatCountsTheSession: the limit of chat is one for all its messages, and a line behind it is told, not dropped.
func TestChatCountsTheSession(t *testing.T) {
	bubble(t, "two calls", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		p := &provider{answers: []said{{text: "One."}, {text: "Two."}, {text: "Three."}}}
		cfg, out, errs := settingsOf(w.folder), &syncText{}, &syncText{}
		cfg.limits = rpc.Limits{Turns: 2}
		in := strings.NewReader("first\nsecond\nthird\n")
		lines := readTyped(in)
		synctest.Wait() // the input is read
		err := partsOf(p, w).chat(t.Context(), cfg, newTerminal(cfg, in, out, errs), lines)
		stoppedAtLimit(t, err, "2 of 2")
		if out.String() != "One.\nTwo.\n" || len(p.requests()) != 2 {
			t.Errorf("the chat wrote %q after %d calls", out, len(p.requests()))
		}
		if !strings.Contains(errs.String(), "not sent: third") {
			t.Errorf("the third line was lost: %q", errs)
		}
	})
}

// atKeyboard runs a chat with a person at the keyboard. typeLine types a line and waits until all has come to rest; end ends the
// input and returns how the chat ended.
func atKeyboard(t *testing.T, cfg *config, p *provider, w *workshop, errs *syncText) (typeLine func(string), end func() error) {
	t.Helper()
	in, keyboard := io.Pipe()
	link := newTerminal(cfg, strings.NewReader(""), &syncText{}, errs)
	link.person = readTyped(in)
	ended := make(chan error, 1)
	go func() { ended <- partsOf(p, w).chat(t.Context(), cfg, link, link.person) }()
	typeLine = func(line string) {
		go func() { _, _ = io.WriteString(keyboard, line+"\n") }()
		synctest.Wait()
	}
	return typeLine, func() error {
		_ = keyboard.Close()
		return <-ended
	}
}

// TestSteering: a line typed during a run goes into it before its next model call, and it does not answer a question.
func TestSteering(t *testing.T) {
	bubble(t, "before the next model call", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		w.does = func(string, string, json.RawMessage) (string, bool) {
			time.Sleep(10 * time.Second)
			return "text", false
		}
		p := &provider{answers: []said{
			{calls: []saidCall{{"toolu_1", "read", `{"path":"a"}`}}},
			{calls: []saidCall{{"toolu_2", "bash", `{"command":"x"}`}}},
			{text: "Done."},
		}}
		errs := &syncText{}
		typeLine, end := atKeyboard(t, settingsOf(w.folder), p, w, errs)
		typeLine("Go.")
		typeLine("y") // no question is open: it steers
		if !strings.Contains(errs.String(), "[taken") {
			t.Errorf("the person does not see that the line was taken: %q", errs)
		}
		time.Sleep(20 * time.Second)
		if r := p.requests(); len(r) != 2 || !strings.Contains(r[1], `"text":"y"`) {
			t.Fatalf("the line is not in the next model call: %q", r)
		}
		if !strings.Contains(errs.String(), "wants to run bash") || len(w.calls()) != 1 {
			t.Fatalf("the early line answered the question: ran %q, %q", w.calls(), errs)
		}
		typeLine("n")
		if err := end(); err != nil {
			t.Fatal(err)
		}
		if len(w.calls()) != 1 || len(p.requests()) != 3 || strings.Contains(errs.String(), "not sent") {
			t.Errorf("ran %q in %d model calls: %q", w.calls(), len(p.requests()), errs)
		}
	})
	bubble(t, "a run that ends first", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		w.does = func(string, string, json.RawMessage) (string, bool) {
			time.Sleep(10 * time.Second)
			return "text", false
		}
		p := &provider{answers: []said{{calls: []saidCall{{"toolu_1", "read", `{"path":"a"}`}}}, {text: "Done."}}}
		cfg, errs := settingsOf(w.folder), &syncText{}
		cfg.limits = rpc.Limits{Duration: 5 * time.Second}
		typeLine, end := atKeyboard(t, cfg, p, w, errs)
		typeLine("Go.")
		typeLine("more words")
		time.Sleep(20 * time.Second)
		stoppedAtLimit(t, end(), "limit of time")
		if !strings.Contains(errs.String(), "not sent: more words") {
			t.Errorf("the line was lost in silence: %q", errs)
		}
	})
}

// TestAnswerComesAfterTheQuestion: a line that was read before the question was shown is no answer to it.
func TestAnswerComesAfterTheQuestion(t *testing.T) {
	bubble(t, "numbers", func(t *testing.T) {
		link := &terminal{errs: &syncText{}, person: &typed{}, routed: true}
		link.person.read.Store(1)
		yes := make(chan bool, 1)
		go func() {
			v, _ := link.askRouted(t.Context(), "Run it?")
			yes <- v
		}()
		synctest.Wait()
		if link.answer("y", 1) {
			t.Error("a line from before the question answered it")
		}
		if !link.answer("y", 2) || !<-yes {
			t.Error("the answer was not taken")
		}
		link.noAnswer()
		if v, err := link.askRouted(t.Context(), "Run it?"); v || err != nil {
			t.Errorf("after the end of the input: %v, %v", v, err)
		}
	})
}

// TestLimitSettings: a cost limit without a price is refused, never counted as zero, and the managed mode takes no limit here.
func TestLimitSettings(t *testing.T) {
	settings := func(extra, cost string) string {
		path := filepath.Join(t.TempDir(), "settings.json")
		text := `{"tool_host":"unused",` + extra + `"models":[{"provider":"p","id":"m","family":"` + dialect.AnthropicMessages +
			`","base_url":"https://models.example.com","window":200000,"max_output":8192` + cost + `}]}`
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	priced := `,"cost":{"input":3,"output":15}`
	for _, c := range []struct {
		name, command, extra, cost string
		flags                      []string
		refused                    string // empty: taken
		want                       rpc.Limits
	}{
		{name: "none", command: "run", cost: priced},
		{name: "all", command: "chat", cost: priced, flags: []string{"-max-time", "2m", "-max-cost", "0.5", "-max-calls", "3"},
			want: rpc.Limits{Duration: 2 * time.Minute, CostUSD: 0.5, Turns: 3}},
		{name: "from the file", command: "run", cost: priced, extra: `"max_model_calls":4,`, want: rpc.Limits{Turns: 4}},
		{name: "a flag wins", command: "run", cost: priced, extra: `"max_model_calls":4,`, flags: []string{"-max-calls", "0"}},
		{name: "no price", command: "run", flags: []string{"-max-cost", "1"}, refused: "no price for p/m"},
		{name: "half a price", command: "chat", cost: `,"cost":{"input":3}`, flags: []string{"-max-cost", "1"}, refused: "no price"},
		{name: "no time", command: "run", flags: []string{"-max-time", "soon"}, refused: "is not a time"},
		{name: "not an amount", command: "run", cost: priced, flags: []string{"-max-cost", "NaN"}, refused: "0 or more"},
		{name: "below zero", command: "run", flags: []string{"-max-calls", "-1"}, refused: "0 or more"},
		{name: "managed", command: "rpc", extra: `"max_model_calls":4,`, flags: []string{"-managed"}, refused: "configure sets them"},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"-config", settings(c.extra, c.cost)}, c.flags...)
			if c.command == "run" {
				args = append(args, "task")
			}
			cfg, err := readConfig(c.command, args, io.Discard)
			switch {
			case c.refused != "":
				if err == nil || !strings.Contains(err.Error(), c.refused) || exitCode(err) != exitUsage {
					t.Errorf("the error is %v, want one with %q", err, c.refused)
				}
			case err != nil || cfg.limits != c.want:
				t.Errorf("the limits are %+v, %v", cfg.limits, err)
			}
		})
	}
}
