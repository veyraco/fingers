package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/dialect"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
	"github.com/veyraco/fingers/rpc"
	"github.com/veyraco/fingers/session"
)

// What the calls of these tests use: the first answer costs $0.00315, a summary $0.0315 and the answer after it $0.0063.
var (
	firstUse   = dialect.Usage{Input: 1000, Output: 10}
	summaryUse = dialect.Usage{Input: 10_000, Output: 100}
	afterUse   = dialect.Usage{Input: 2000, Output: 20}
)

// summarized leads the managed mode through a long conversation to a message that needs a summary first. answers are what the
// provider says from the summary on.
func summarized(t *testing.T, limits object, answers ...said) (*caller, *provider) {
	t.Helper()
	return second(t, "short-window", limits, answers...)
}

// second leads the managed mode through a long conversation to a second message, which model answers.
func second(t *testing.T, model string, limits object, answers ...said) (*caller, *provider) {
	t.Helper()
	p := &provider{answers: append([]said{{text: "I know the road.", usage: firstUse}}, answers...)}
	c := lead(t, func(c *caller) *host {
		set := settingsOf(c.workspace())
		for name, at := range map[string]uint32{"short-window": 8000, "middle-window": 30_000} { // the conversation has about 16,000
			m := set.Models[0]
			m.ID, m.CompactAt = name, at
			set.Models = append(set.Models, m)
		}
		free := set.Models[0]
		free.ID, free.Cost = "no-price", rpc.Cost{}
		set.Models = append(set.Models, free)
		return &host{set: set, parts: partsOf(p, newWorkshop(c.workspace()))}
	})
	c.until("hello", 1)
	for _, record := range []object{
		{
			"id": "conf", "type": "configure", "run_id": "run_1", "workspace": object{"root": c.workspace()},
			"model": object{"provider": "anthropic", "model_id": "claude-sonnet-4-5", "thinking_level": "medium"},
			"tools": object{"approval": "never"}, "memory": object{"mode": "off"}, "telemetry": object{"mode": "off"},
			"checkpoints": object{"dir": c.checkpoints()}, "limits": limits,
		},
		{
			"id": "key", "type": "credentials", "provider": "anthropic", "base_url": "https://models.example.com",
			"credential_kind": "api_key", "credential": "test-credential-1",
		},
		{"id": "long", "type": "prompt", "message": strings.Repeat("The old road leads past the mill. ", 2000)},
		{"id": "model", "type": "set_model", "provider": "anthropic", "modelId": model},
		{"id": "next", "type": "prompt", "message": "Where do I turn?"},
	} {
		c.send(record)
		if r := c.until("response "+record["id"].(string), 1); r["success"] != true {
			t.Fatalf("%v was refused: %v", record["id"], r)
		}
		if record["id"] == "long" {
			c.until("result", 1)
		}
	}
	return c, p
}

// counted holds the three places against each other that say what was used: the usage records, the result and the session. Every
// call is in each of them once.
func (c *caller) counted(want ...dialect.Usage) {
	c.t.Helper()
	records := c.records("usage")
	if len(records) != len(want) { // and the result and the session are looked at all the same
		c.t.Errorf("there are %d records usage, want %d: %s", len(records), len(want), jsonOf(c.t, records))
	}
	var sum dialect.Usage
	tokens, cost := 0.0, 0.0
	for i, u := range want {
		one := price(u, rpc.Cost{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75})
		tokens += float64(one["totalTokens"].(uint64))
		cost += one["cost"].(object)["total"].(float64)
		sum.Input, sum.Output = sum.Input+u.Input, sum.Output+u.Output
		if i >= len(records) {
			continue
		}
		if at(records[i], "turn.tokens.input_tokens") != float64(u.Input) || at(records[i], "turn.tokens.output_tokens") != float64(u.Output) {
			c.t.Errorf("record %d tells %v, want %+v", i+1, records[i]["turn"], u)
		}
		if !same(at(records[i], "cumulative.cost_usd.total"), cost) {
			c.t.Errorf("record %d has the sum %v, want %v", i+1, records[i]["cumulative"], cost)
		}
	}
	results := c.records("result")
	last := results[len(results)-1]
	if !same(at(last, "usage.cost_usd.total"), cost) || at(last, "usage.tokens.input_tokens") != float64(sum.Input) ||
		at(last, "usage.tokens.output_tokens") != float64(sum.Output) {
		c.t.Errorf("the result has %v, want %+v for %v", last["usage"], sum, cost)
	}
	if len(records) > 0 && !same(last["usage"], records[len(records)-1]["cumulative"]) {
		c.t.Errorf("the result has %v, the last record %v", last["usage"], records[len(records)-1]["cumulative"])
	}
	c.send(object{"id": "stats", "type": "get_session_stats"})
	stats := c.until("response stats", 1)
	if !same(at(stats, "data.cost"), cost) || !same(at(stats, "data.tokens.total"), tokens) {
		c.t.Errorf("the session has %v, want %v tokens for %v", stats["data"], tokens, cost)
	}
}

// entriesWithUse names the entries of the session that hold a use: the type, the kind of an entry usage, and the model.
func (c *caller) entriesWithUse() (out []string) {
	c.t.Helper()
	path := filepath.Join(c.checkpoints(), "uses.jsonl")
	c.send(object{"id": "save", "type": "checkpoint_export", "path": path})
	if r := c.until("response save", 1); r["success"] != true {
		c.t.Fatalf("the session cannot be read: %v", r)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, entry := range linesOf(c.t, string(text)) {
		switch {
		case entry["type"] == "usage":
			out = append(out, fmt.Sprintf("usage %v %v", entry["kind"], entry["model"]))
		case entry["type"] == "compaction" && entry["usage"] != nil:
			out = append(out, "compaction")
		case at(entry, "message.role") == "assistant":
			out = append(out, fmt.Sprintf("message %v", at(entry, "message.model")))
		}
	}
	return out
}

// setModel chooses another model while a run is active.
func (c *caller) setModel(id string) {
	c.t.Helper()
	c.send(object{"id": "other", "type": "set_model", "provider": "anthropic", "modelId": id})
	if r := c.until("response other", 1); r["success"] != true {
		c.t.Fatalf("the model was refused: %v", r)
	}
}

// TestSummaryIsCounted: a summary has a record of its own when it ends, is no turn, and nothing is counted twice.
func TestSummaryIsCounted(t *testing.T) {
	bubble(t, "and the run goes on", func(t *testing.T) {
		c, p := summarized(t, object{}, said{text: "SUMMARY.", usage: summaryUse}, said{text: "Left.", usage: afterUse})
		r := c.until("result", 2)
		if r["status"] != "completed" || r["turns"] != 1.0 || len(p.requests()) != 3 {
			t.Errorf("after %d model calls the result is %s", len(p.requests()), jsonOf(t, r))
		}
		c.counted(firstUse, summaryUse, afterUse)
		if end := c.until("compaction_end", 1); at(end, "result.usage.input") != float64(summaryUse.Input) ||
			at(end, "result.model") != "short-window" || at(end, "result.provider") != "anthropic" {
			t.Errorf("the entry of the compaction is %s", jsonOf(t, end))
		}
		c.end()
	})
	bubble(t, "and the run is stopped before the next answer", func(t *testing.T) {
		c, p := summarized(t, object{}, said{text: "SUMMARY.", usage: summaryUse}, said{silent: true})
		c.until("compaction_end", 1)
		for i := 0; len(p.requests()) < 3 && i < 100; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		c.send(object{"id": "stop", "type": "abort"})
		if r := c.until("result", 2); r["status"] != "cancelled" {
			t.Errorf("the result is %s", jsonOf(t, r))
		}
		c.counted(firstUse, summaryUse)
		c.end()
	})
}

// TestLimitBySummary: when the summary alone passes the limit of the cost, no model is asked after it, in this run and later.
func TestLimitBySummary(t *testing.T) {
	bubble(t, "cost", func(t *testing.T) {
		c, p := summarized(t, object{"max_cost_usd": 0.02}, said{text: "SUMMARY.", usage: summaryUse}, said{text: "Left.", usage: afterUse})
		r := c.until("result", 2)
		if r["status"] != "stopped" || r["stop_reason"] != "max_cost_reached" || r["turns"] != 0.0 {
			t.Errorf("the result is %s", jsonOf(t, r))
		}
		if n := len(p.requests()); n != 2 {
			t.Errorf("%d model calls went out, want the first answer and the summary", n)
		}
		notices := c.records("notice")
		if len(notices) != 1 || notices[0]["code"] != "limit_reached" {
			t.Errorf("the notices are %s", jsonOf(t, notices))
		}
		var order []string
		for _, record := range c.records("usage", "notice", "agent_end", "agent_settled", "result") {
			order = append(order, record["type"].(string))
		}
		want := []string{
			"usage", "agent_end", "agent_settled", "result",
			"usage", "notice", "agent_end", "agent_settled", "result",
		}
		if !slices.Equal(order, want) {
			t.Errorf("the records come in the order %v, want %v", order, want)
		}
		c.counted(firstUse, summaryUse)
		c.send(object{"id": "read", "type": "get_messages"})
		if text := jsonOf(t, c.until("response read", 1)); !strings.Contains(text, "Where do I turn?") {
			t.Error("the message that led to the summary is lost")
		}
		c.send(object{"id": "again", "type": "prompt", "message": "Go on."})
		c.until("result", 3)
		if n := len(p.requests()); n != 2 {
			t.Errorf("%d model calls went out after the limit", n-2)
		}
		c.end()
	})
}

// TestLimitAfterRefusedAnswer: a provider that finds the conversation too long only in its answer has used something too, and
// the summary that follows can reach the limit.
func TestLimitAfterRefusedAnswer(t *testing.T) {
	for _, test := range []struct {
		name, text string
		turns      float64
		order      []string
	}{
		// The answer that came up ends, before its turn and the run do.
		{"with a text", "Well", 1, []string{"message_start", "message_end", "turn_end", "agent_end"}},
		{"without a text", "", 0, []string{"turn_end", "agent_end"}},
	} {
		bubble(t, test.name, func(t *testing.T) {
			c, p := second(t, "middle-window", object{"max_cost_usd": 0.02},
				said{text: test.text, usage: afterUse, stop: "model_context_window_exceeded"},
				said{text: "SUMMARY.", usage: summaryUse}, said{text: "Left.", usage: afterUse})
			if r := c.until("result", 2); r["stop_reason"] != "max_cost_reached" || r["turns"] != test.turns {
				t.Errorf("the result is %s, want %v turns", jsonOf(t, r), test.turns)
			}
			if n := len(p.requests()); n != 3 {
				t.Errorf("%d model calls went out, want 3", n)
			}
			var order []string
			for _, record := range c.records("agent_start", "message_start", "message_end", "turn_end", "agent_end") {
				kind := record["type"].(string)
				switch {
				case kind == "agent_start":
					order = nil // of the last run only
				case !strings.HasPrefix(kind, "message_") || at(record, "message.role") == "assistant":
					order = append(order, kind)
				}
			}
			if !slices.Equal(order, test.order) {
				t.Errorf("the records come in the order %v, want %v", order, test.order)
			}
			c.counted(firstUse, summaryUse, afterUse) // the answer ends when it is clear that it is asked for anew
			c.end()
		})
	}
}

// TestAbortedAnswerIsCounted: an answer that the caller stops costs what the provider told before, at the price of its own model.
func TestAbortedAnswerIsCounted(t *testing.T) {
	told := dialect.Usage{Input: afterUse.Input, Output: 1}
	for name, other := range map[string]string{"with its model": "", "after another model was chosen": "no-price"} {
		bubble(t, name, func(t *testing.T) {
			c, p := second(t, "middle-window", object{}, said{usage: afterUse, stuck: true})
			for i := 0; len(p.requests()) < 2 && i < 100; i++ {
				time.Sleep(100 * time.Millisecond)
			}
			if other != "" {
				c.setModel(other)
			}
			c.send(object{"id": "stop", "type": "abort"})
			if r := c.until("result", 2); r["status"] != "cancelled" {
				t.Errorf("the result is %s", jsonOf(t, r))
			}
			c.counted(firstUse, told)
			want := []string{"message claude-sonnet-4-5", "message middle-window"} // the stopped answer is an entry, and has its use
			if got := c.entriesWithUse(); !slices.Equal(got, want) {
				t.Errorf("the session has the entries %q, want %q", got, want)
			}
			c.end()
		})
	}
}

// TestUseHasThePriceOfItsJob: a model that is chosen during a run is that of the next job. What the calls of this one used keeps
// its price, also when no answer came up, or a model without a price would hide the use from the limit of the cost.
func TestUseHasThePriceOfItsJob(t *testing.T) {
	broken := said{usage: afterUse, broken: true} // without a word, so the engine asks again
	told := dialect.Usage{Input: afterUse.Input, Output: 1}
	bubble(t, "in the message of a failure", func(t *testing.T) {
		c, p := second(t, "middle-window", object{}, broken)
		c.until("auto_retry_start", 1)
		c.setModel("no-price")
		if r := c.until("result", 2); r["status"] != "failed" {
			t.Errorf("the result is %s", jsonOf(t, r))
		}
		n := uint64(len(p.requests()) - 1)
		c.counted(firstUse, dialect.Usage{Input: n * told.Input, Output: n * told.Output})
		want := []string{"message claude-sonnet-4-5", "message middle-window"}
		if got := c.entriesWithUse(); !slices.Equal(got, want) {
			t.Errorf("the session has the entries %q, want %q", got, want)
		}
		c.end()
	})
	bubble(t, "of a call whose answer never came up", func(t *testing.T) {
		c, _ := second(t, "middle-window", object{"max_cost_usd": 0.02}, broken,
			said{usage: afterUse, stop: "model_context_window_exceeded"}, said{text: "SUMMARY.", usage: summaryUse})
		c.until("auto_retry_start", 1)
		c.setModel("no-price")
		if r := c.until("result", 2); r["stop_reason"] != "max_cost_reached" {
			t.Errorf("the result is %s", jsonOf(t, r))
		}
		c.counted(firstUse, summaryUse, dialect.Usage{Input: told.Input + afterUse.Input, Output: told.Output + afterUse.Output})
		want := []string{"message claude-sonnet-4-5", "compaction", "usage answer middle-window"}
		if got := c.entriesWithUse(); !slices.Equal(got, want) {
			t.Errorf("the session has the entries %q, want %q", got, want)
		}
		c.end()
	})
}

// TestBrokenSummaryIsCounted: a call for a summary that broke off costs what the provider told before.
func TestBrokenSummaryIsCounted(t *testing.T) {
	broken := said{text: "SUMM", usage: dialect.Usage{Input: 10_000}, broken: true}
	told := dialect.Usage{Input: 10_000, Output: 1} // the provider begins to count the output at 1
	bubble(t, "and the limit is reached", func(t *testing.T) {
		c, p := summarized(t, object{"max_cost_usd": 0.02}, broken, said{text: "Left.", usage: afterUse})
		if r := c.until("result", 2); r["stop_reason"] != "max_cost_reached" {
			t.Errorf("the result is %s", jsonOf(t, r))
		}
		if n := len(p.requests()); n != 2 {
			t.Errorf("%d model calls went out, want 2", n)
		}
		c.counted(firstUse, told)
		c.end()
	})
	bubble(t, "and the run goes on", func(t *testing.T) {
		c, p := summarized(t, object{}, broken, said{text: "SUMMARY.", usage: afterUse})
		c.until("result", 2)
		want := []dialect.Usage{firstUse, told}
		for len(want) < len(p.requests()) { // the control may ask for the summary again
			want = append(want, afterUse)
		}
		c.counted(want...)
		c.end()
	})
}

// TestHeaderLine: run -json begins with the header of the session, so a reader knows its id and the version of the form.
func TestHeaderLine(t *testing.T) {
	bubble(t, "new and carried on", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		cfg := settingsOf(w.folder)
		cfg.json, cfg.session = true, filepath.Join(w.folder, "session.jsonl")
		for i := range 2 {
			ran := task(t, cfg, &provider{answers: []said{{text: "Yes."}}}, w, "Sure?")
			if ran.err != nil {
				t.Fatal(ran.err)
			}
			h, _, err := readSession(cfg.session)
			if err != nil {
				t.Fatal(err)
			}
			lines := linesOf(t, ran.out)
			if first := lines[0]; first["type"] != "session" || first["version"] != float64(session.Version) || first["id"] != h.ID || h.ID == "" {
				t.Errorf("run %d begins with %v, and the file has the id %q", i+1, first, h.ID)
			}
			if lines[1]["type"] != "agent_start" {
				t.Errorf("the second line of run %d is %v", i+1, lines[1])
			}
		}
	})
	bubble(t, "of a file from elsewhere", func(t *testing.T) {
		w := newWorkshop(t.TempDir())
		cfg := settingsOf(w.folder)
		cfg.json, cfg.session = true, filepath.Join(w.folder, "session.jsonl")
		text := "a damaged line\n" + `{"type":"session","version":3,"id":"s1","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/","note":` +
			jsonOf(t, testKey) + "}\n"
		if err := os.WriteFile(cfg.session, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		ran := task(t, cfg, &provider{answers: []said{{text: "Yes."}}}, w, "Sure?")
		if ran.err != nil {
			t.Fatal(ran.err)
		}
		first, _, _ := strings.Cut(ran.out, "\n")
		if !strings.HasPrefix(first, `{"type":"session"`) || !strings.Contains(first, `"id":"s1"`) ||
			strings.Contains(first, "7f3a") || !strings.Contains(first, hiddenKey) {
			t.Errorf("the first line is %q", first)
		}
	})
}

// TestCompactIsUnsupported: a compaction on request never works here, and the caller reads just that.
func TestCompactIsUnsupported(t *testing.T) {
	bubble(t, "managed", func(t *testing.T) {
		c, _ := summarized(t, object{}, said{text: "SUMMARY."}, said{text: "Left."})
		c.until("result", 2)
		c.send(object{"id": "shorter", "type": "compact"})
		if r := c.until("response shorter", 1); r["success"] != false || r["code"] != "unsupported" {
			t.Errorf("the answer is %s", jsonOf(t, r))
		}
		if strings.Contains(c.log.String(), "command failed unexpectedly") {
			t.Error("the log calls it a fault")
		}
		c.end()
	})
}

// TestTheWriterOfASummaryIsNamed: a summary can be written by another model than the one of the run. The entry of the
// compaction has the use of that model only; what another one used before stands under its own name.
func TestTheWriterOfASummaryIsNamed(t *testing.T) {
	first := model{Provider: "anthropic", ID: "claude-sonnet-4-5"}
	second := model{Provider: "openai", ID: "small"}
	writer, others := byWriter([]use{{first, firstUse}, {second, summaryUse}, {second, afterUse}})
	if len(writer) != 2 || writer[0].model.ID != "small" || len(others) != 1 || others[0].model.ID != first.ID {
		t.Errorf("the writer has %v, the others %v", writer, others)
	}
	if writer, others := byWriter(nil); writer != nil || others != nil {
		t.Error("no calls have a writer")
	}
}

// TestTheEntryOfACompaction: the entry names the model that wrote the summary, also when that is not the one of the run.
// What an earlier model used stands in an entry of its own before it, and with no message to keep the compaction names
// itself.
func TestTheEntryOfACompaction(t *testing.T) {
	cfg := settingsOf(t.TempDir())
	ran := cfg.Models[0]
	earlier := model{Provider: "anthropic", ID: "claude-haiku-4-5", Cost: rpc.Cost{Input: 1, Output: 5}}
	writer := model{Provider: "openai", ID: "small", Cost: rpc.Cost{Input: 2, Output: 4}}
	link := newTerminal(cfg, strings.NewReader(""), &syncText{}, &syncText{})
	talked := newTalk(link, rpc.Configure{}, cfg, ran, newModelPath(cfg, rpc.Network{}, true, nil))
	talked.conv = &conversation{prefix: "t"}
	talked.summed(earlier, firstUse)
	talked.summed(writer, summaryUse)
	talked.compacted(&activeRun{model: ran}, &journalv1.Compacted{})

	var entries []object
	for _, e := range talked.conv.entries {
		var entry object
		if err := json.Unmarshal(e.Raw, &entry); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	if len(entries) != 2 {
		t.Fatalf("the entries are %s, want the use of the earlier model and the compaction", jsonOf(t, entries))
	}
	other, made := entries[0], entries[1]
	if other["type"] != "usage" || other["kind"] != "compaction" || other["provider"] != earlier.Provider ||
		other["model"] != earlier.ID || at(other, "usage.input") != float64(firstUse.Input) {
		t.Errorf("the entry of the earlier model is %s", jsonOf(t, other))
	}
	if made["type"] != "compaction" || made["provider"] != writer.Provider || made["model"] != writer.ID ||
		at(made, "usage.input") != float64(summaryUse.Input) || at(made, "usage.output") != float64(summaryUse.Output) ||
		!same(at(made, "usage.cost.total"), price(summaryUse, writer.Cost)["cost"].(object)["total"]) {
		t.Errorf("the entry of the compaction is %s", jsonOf(t, made))
	}
	if made["firstKeptEntryId"] != made["id"] {
		t.Errorf("the first kept entry is %v, want the compaction %v itself", made["firstKeptEntryId"], made["id"])
	}
}
