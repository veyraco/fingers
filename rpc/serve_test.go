package rpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veyraco/fingers/session"
)

// bubble runs a test with a clock of its own (see talk).
func bubble(t *testing.T, name string, test func(t *testing.T)) {
	t.Run(name, func(t *testing.T) { synctest.Test(t, test) })
}

// refused checks that a command was refused with a code, and returns the text.
func (c *talk) refused(id, code string) string {
	c.t.Helper()
	r := c.response(id)
	if r["success"] != false || r["code"] != code {
		c.t.Errorf("the answer to %s is %s, want the code %s", id, toJSON(c.t, r), code)
	}
	text, _ := r["error"].(string)
	return text
}

func (c *talk) result(status, reason string) object {
	c.t.Helper()
	r := c.last("result")
	if r["status"] != status || r["stop_reason"] != reason {
		c.t.Errorf("the result is %s, want %s, %s", toJSON(c.t, r), status, reason)
	}
	return r
}

// What is no command gets an answer that says why, without a word of what was sent, and the talk goes on.
func TestLinesThatAreNoCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := begin(t, &script{})
		for _, line := range []string{
			`{"type":"prompt","id":"1","message":"` + testKey, ` `, `[]`, `{"type":7}`, `{"type":""}`, `{"id":"1"}`,
		} {
			if _, err := io.WriteString(c.in, line+"\n"); err != nil {
				t.Fatal(err)
			}
		}
		c.sendAll(
			object{"type": "reboot", "id": "2"},
			object{"type": "get_state", "id": "3", "verbose": true},
			object{"type": "prompt", "id": "not a reference", "message": ""},
			object{"type": "get_state", "id": "4"},
			object{"type": "get_state"},
		)
		var got []string
		for _, r := range c.records("response") {
			got = append(got, fmt.Sprint(r["id"], " ", r["command"], " ", r["code"]))
		}
		want := []string{
			"<nil> parse parse_error", "<nil> parse invalid_command", "<nil> parse invalid_command",
			"<nil> parse invalid_command", "<nil> parse invalid_command", "2 reboot unknown_command",
			"3 get_state invalid_command", "<nil> prompt invalid_command", "4 get_state not_configured",
			"<nil> get_state not_configured",
		}
		if !slices.Equal(got, want) {
			t.Errorf("the answers are\n%q\nwant\n%q", got, want)
		}
		c.end()
	})
}

// Every command gets one answer, in the order of the commands, also when they all come at once and some are wrong.
func TestAnswersComeInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := make(chan struct{})
		c := begin(t, &script{compact: waitFor(slow)})
		c.configure(nil)
		c.sendAll(object{"type": "compact", "id": "1"}, object{"type": "get_state", "id": "2"},
			object{"type": "nothing", "id": "3"}, object{"type": "fork", "id": "4"},
			object{"type": "set_thinking_level", "id": "5", "level": "high"}, object{"type": "get_state", "id": "6"})
		if n := len(c.records("response")); n != 2 {
			t.Errorf("%d answers came although the first command is not done", n-2)
		}
		close(slow)
		var ids []any
		for _, r := range c.records("response")[2:] {
			ids = append(ids, r["id"])
		}
		if want := []any{"1", "2", "3", "4", "5", "6"}; !slices.Equal(ids, want) {
			t.Errorf("the answers came in the order %v", ids)
		}
		if at(c.response("2"), "data.thinkingLevel") == "high" || at(c.response("6"), "data.thinkingLevel") != "high" {
			t.Error("a command saw what a later one did")
		}
		c.end()
	})
}

// waitFor is a compaction that ends with its context or when done is closed.
func waitFor(done <-chan struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func TestFullQueueIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := make(chan struct{})
		c := begin(t, &script{compact: waitFor(slow)})
		c.configure(nil)
		c.send(object{"type": "compact", "id": "first"})
		for i := range maxQueue + 1 {
			c.sendAll(object{"type": "get_state", "id": fmt.Sprint(i)})
		}
		c.refused(fmt.Sprint(maxQueue), codeBusy)
		close(slow)
		for i := range maxQueue {
			if at(c.response(fmt.Sprint(i)), "success") != true {
				t.Fatalf("the command %d was not done", i)
			}
		}
		c.end()
	})
}

// Nobody could stop a session whose queue is full if the abort had no place in it.
func TestAbortPassesAFullQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := begin(t, &script{compact: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }})
		c.configure(nil)
		c.send(object{"type": "compact", "id": "first"})
		for i := range maxQueue {
			c.sendAll(object{"type": "get_state", "id": fmt.Sprint(i)})
		}
		c.send(object{"type": "abort", "id": "sub", "agent_id": "sub_1"}) // it stops nothing here
		c.refused("sub", codeBusy)
		c.send(object{"type": "abort", "id": "stop"})
		c.refused("first", codeInternal)
		for _, id := range []string{"0", fmt.Sprint(maxQueue - 1), "stop"} {
			if at(c.response(id), "success") != true {
				t.Errorf("the answer to %s is %s", id, toJSON(t, c.response(id)))
			}
		}
		c.send(object{"type": "get_state", "id": "after"}) // the places are free again
		if at(c.response("after"), "success") != true {
			t.Error("the queue is still full")
		}
		c.end()
	})
}

// The commands that wait hold a bounded part of the memory, however long each of them is.
func TestQueueCountsBytes(t *testing.T) {
	var q queue
	half := job{size: maxWaiting / 2}
	for range 2 {
		if !q.enter(half) {
			t.Fatal("the queue is full too early")
		}
	}
	if q.enter(job{size: 1}) {
		t.Error("the queue took more than it may hold")
	}
	if !q.enter(job{size: 1, stops: true}) {
		t.Error("the queue has no place for an abort")
	}
	q.leave(half)
	if !q.enter(job{size: 1}) {
		t.Error("the place of a command that is done is not free")
	}
}

func TestConfigure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &script{openErr: errors.New("no model today")}
		c := begin(t, h)
		conf := func(id string, more object) object {
			all := object{
				"type": "configure", "id": id, "workspace": object{"root": c.workspace()},
				"model": object{"provider": "anthropic", "model_id": "claude-sonnet-4-5"},
			}
			for name, value := range more {
				all[name] = value
			}
			return all
		}
		c.send(conf("1", nil))
		if text := c.refused("1", codeInvalid); text != "configure failed: no model today" {
			t.Errorf("the error is %q", text)
		}
		h.openErr = nil
		c.send(conf("2", object{"subagents": object{"enabled": true}}))
		c.refused("2", codeUnsupported)
		c.send(conf("3", object{"tools": object{"builtin": []string{"browser"}}}))
		c.refused("3", codeInvalid)
		c.send(conf("4", object{"workspace": object{"root": c.root + "/nowhere"}}))
		c.refused("4", codeInvalid)
		c.send(conf("5", object{"workspace": object{"root": c.workspace(), "protected_paths": []string{c.root}}}))
		if text := c.refused("5", codeInvalid); !strings.Contains(text, "lies inside the protected path") {
			t.Errorf("the error is %q", text)
		}
		c.send(conf("6", object{"model": object{"provider": "anthropic", "model_id": "none"}}))
		if text := c.refused("6", codeInvalid); text != "configure failed: Unknown model: anthropic/none" {
			t.Errorf("the error is %q", text)
		}
		c.send(conf("7", nil)) // nothing is left of the six that failed
		if at(c.response("7"), "data.session_id") != "ses_1" {
			t.Errorf("the answer is %s", toJSON(t, c.response("7")))
		}
		c.send(conf("8", nil))
		c.refused("8", codeConfigured)
		c.send(c.prompt("9", "Go."))
		c.refused("9", codeCredentials)
		c.end()
		if !h.session.closed {
			t.Error("the session was not closed")
		}
	})
}

// Once a limit was reached no model runs, in this run and in every later one. This is what holds the cost.
func TestNoModelRunsAfterALimit(t *testing.T) {
	read := call("t1", "read", object{"path": "a.txt"})
	for _, limit := range []struct {
		name, reason, failure, notice string
		limits                        object
	}{
		{
			"cost", "max_cost_reached", "max_cost_reached", "Stopped: max cost reached ($0.02 of $0.015).",
			object{"max_cost_usd": 0.015},
		},
		{
			"output", "max_output_tokens_reached", "max_output_tokens_reached",
			"Stopped: max output tokens reached (20 of 15).", object{"max_output_tokens": 15},
		},
		{
			"turns", "max_turns_reached", "agent_error", "Stopped: max turns reached (2 of 2).", object{"max_turns": 2},
		},
	} {
		bubble(t, limit.name, func(t *testing.T) {
			c := begin(t, &script{answers: []object{read, read, read, read}})
			c.configure(object{"limits": limit.limits})
			c.send(c.prompt("1", "Go."))
			r := c.result("stopped", limit.reason)
			if at(r, "failure.code") != limit.failure || r["turns"] != 2.0 || c.last("agent_settled")["aborted"] != true {
				t.Errorf("the result is %s", toJSON(t, r))
			}
			if c.last("notice")["message"] != limit.notice || len(c.records("notice")) != 1 {
				t.Errorf("the notices are %s", toJSON(t, c.records("notice")))
			}
			before := len(c.order())
			for i, kind := range []string{"prompt", "steer", "follow_up"} {
				id := fmt.Sprint("more", i)
				c.send(object{"type": kind, "id": id, "message": "Go on."})
				if at(c.response(id), "data.disposition") != "started" {
					t.Errorf("the answer is %s", toJSON(t, c.response(id)))
				}
				r := c.result("stopped", limit.reason)
				if r["turns"] != 0.0 || !reflect.DeepEqual(r["usage"], c.records("result")[0]["usage"]) {
					t.Errorf("the result is %s", toJSON(t, r))
				}
				want := []string{"agent_start", "notice", "agent_end", "agent_settled", "result"}
				if got := c.order()[before:]; !slices.Equal(got, want) {
					t.Errorf("the records are %v", got)
				}
				before = len(c.order())
			}
			if n := len(c.host.session.calls); n != 2 {
				t.Errorf("the model was called %d times", n)
			}
			c.end()
		})
	}
}

// After a limit nobody is asked about a call, and nothing else that costs anything begins.
func TestNothingBeginsAfterALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := begin(t, &script{answers: []object{call("t1", "write", object{"path": "a.txt", "content": "a"})}})
		c.configure(object{"limits": object{"max_cost_usd": 0.005}, "tools": object{"approval": "always"}})
		c.send(c.prompt("1", "Go."))
		if len(c.records("approval_request")) != 0 || len(c.host.session.ran) != 0 {
			t.Error("somebody was asked about a call that cannot run")
		}
		if text := at(c.last("tool_execution_end"), "result.content.0.text"); text != "Denied: the run was stopped" {
			t.Errorf("the model reads %q", text)
		}
		c.result("stopped", "max_cost_reached")
		c.send(object{"type": "compact", "id": "2"})
		if text := c.refused("2", codeBusy); !strings.Contains(text, "max cost reached") {
			t.Errorf("the error is %q", text)
		}
		if len(c.records("compaction_start")) != 0 {
			t.Error("the session compacted")
		}
		c.end()
	})
}

// The time runs from the first message on, and it stops a run at any place, also one that waits for a person.
func TestDurationStopsTheRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := begin(t, &script{answers: []object{call("t1", "bash", object{"command": "make"})}})
		c.configure(object{"limits": object{"max_duration_ms": 60000}, "tools": object{"approval": "always"}})
		time.Sleep(time.Hour)
		c.send(c.prompt("1", "Go."))
		c.last("approval_request")
		time.Sleep(59 * time.Second)
		if len(c.records("result")) != 0 {
			t.Error("the run ended too early")
		}
		time.Sleep(time.Second)
		r := c.result("stopped", "max_duration_reached")
		if at(r, "failure.code") != "max_duration_reached" || r["duration_ms"] != 60000.0 {
			t.Errorf("the result is %s", toJSON(t, r))
		}
		if c.last("approval_resolved")["decision"] != cancelled || len(c.records("notice")) != 1 ||
			c.last("notice")["message"] != "Stopped: max duration reached (60000 ms)." {
			t.Errorf("the records are %s", toJSON(t, c.records("approval_resolved", "notice")))
		}
		if len(c.host.session.ran) != 0 {
			t.Error("the call ran")
		}
		c.end()
	})
}

// A model without a price costs an unknown amount. The caller hears it once, and the limit of the cost cannot hold.
func TestUnknownCost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		free := func(a object) object { a["model"] = "free"; return a }
		c := begin(t, &script{answers: []object{free(call("t1", "read", object{"path": "a"})), free(say("Done."))}})
		c.configure(object{
			"model": object{"provider": "anthropic", "model_id": "free"}, "limits": object{"max_cost_usd": 0.001},
		})
		c.send(c.prompt("1", "Go."))
		c.result("completed", "completed")
		if c.last("usage")["cost_source"] != "unknown" || len(c.records("notice")) != 1 || c.last("notice")["message"] !=
			"No list price is known for anthropic/free. max_cost_usd cannot stop this run." {
			t.Errorf("the records are %s", toJSON(t, c.records("usage", "notice")))
		}
		c.end()
	})
}

func TestModelError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := begin(t, &script{answers: []object{failing("401 expired token"), say("Back."), failing("401 expired token")}})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		c.result("failed", "model_error")
		if len(c.records("usage")) != 0 {
			t.Error("a call without tokens was counted as use")
		}
		c.send(c.prompt("2", "Again.")) // the error belongs to its run
		c.result("completed", "completed")
		c.send(object{
			"type": "credentials", "id": "3", "provider": "anthropic", "base_url": "https://models.example.com",
			"credential_kind": "proxy_token", "credential": testKey,
			"expires_at": time.Now().Add(time.Minute).Format(time.RFC3339),
		})
		time.Sleep(time.Minute)
		c.send(c.prompt("4", "Again."))
		if r := c.result("failed", "credentials_expired"); at(r, "failure.code") != "model_error" {
			t.Errorf("the result is %s", toJSON(t, r))
		}
		c.end()
	})
}

// A failed answer does not fail a run when it was thrown away and asked again in the same turn. The failure of a turn that
// ended stands, whatever a later turn of the run answers.
func TestFailedAnswerThatWasAskedAgain(t *testing.T) {
	answers := []object{failing("529 overloaded"), say("Done.")}
	bubble(t, "asked again in its turn", func(t *testing.T) {
		c := begin(t, &script{answers: answers, again: map[int]bool{1: true}})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		c.result("completed", "completed")
		c.end()
	})
	bubble(t, "alone", func(t *testing.T) {
		c := begin(t, &script{answers: answers[:1]})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		c.result("failed", "model_error")
		c.end()
	})
	bubble(t, "in a turn that ended", func(t *testing.T) {
		c := begin(t, &script{answers: answers, waits: map[int]bool{1: true}})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		m := c.prompt("2", "And?")
		m["streamingBehavior"] = "steer"
		c.send(m)
		if r := c.result("failed", "model_error"); r["turns"] != 2.0 {
			t.Errorf("the result is %s", toJSON(t, r))
		}
		c.end()
	})
}

func TestMessagesDuringARun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := begin(t, &script{answers: []object{say("One."), say("Two.")}, waits: map[int]bool{1: true}})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		c.send(c.prompt("2", "And?"))
		c.refused("2", codeBusy)
		c.send(object{"type": "fork", "id": "3", "entryId": "e_2"})
		c.refused("3", codeBusy)
		c.send(object{"type": "checkpoint_import", "id": "4", "path": c.checkpoints() + "/a.jsonl",
			"sha256": strings.Repeat("0", 64), "mode": "resume"})
		c.refused("4", codeBusy)
		c.send(object{"type": "steer", "id": "5", "message": "Hey.", "agent_id": "sub_1"})
		c.refused("5", codeNotFound)
		c.send(object{"type": "abort", "id": "6", "agent_id": "sub_1"})
		c.refused("6", codeNotFound)
		c.send(object{"type": "get_state", "id": "7"})
		if at(c.response("7"), "data.isStreaming") != true {
			t.Error("the state says that no run is active")
		}
		m := c.prompt("8", "Use the other file.")
		m["streamingBehavior"] = "steer"
		c.send(m)
		if at(c.response("8"), "data.disposition") != "queued" {
			t.Errorf("the answer is %s", toJSON(t, c.response("8")))
		}
		if r := c.result("completed", "completed"); r["text"] != "Two." || r["turns"] != 2.0 {
			t.Errorf("the result is %s", toJSON(t, r))
		}
		c.send(object{"type": "get_state", "id": "9"})
		if at(c.response("9"), "data.isStreaming") != false {
			t.Error("the state says that a run is active")
		}
		c.end()
	})
}

func TestAbort(t *testing.T) {
	bubble(t, "a question", func(t *testing.T) {
		c := begin(t, &script{answers: []object{call("t1", "bash", object{"command": "make"})}})
		c.configure(object{"tools": object{"approval": "always"}})
		c.send(c.prompt("1", "Go."))
		c.send(object{"type": "abort", "id": "2"})
		if at(c.response("2"), "success") != true || c.last("approval_resolved")["decision"] != cancelled {
			t.Error("the question is still open")
		}
		r := c.result("cancelled", "aborted")
		if at(r, "failure.code") != "cancelled_by_actor" || c.last("agent_settled")["aborted"] != true {
			t.Errorf("the result is %s", toJSON(t, r))
		}
		if text := at(c.last("tool_execution_end"), "result.content.0.text"); text != "Denied: the run was stopped" {
			t.Errorf("the model reads %q", text)
		}
		if len(c.host.session.ran) != 0 {
			t.Error("the call ran")
		}
		c.end()
	})
	bubble(t, "a command that waits", func(t *testing.T) {
		c := begin(t, &script{compact: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }})
		c.configure(nil)
		c.send(object{"type": "compact", "id": "1"})
		c.send(object{"type": "abort", "id": "2"})
		c.refused("1", codeInternal)
		if at(c.response("2"), "success") != true {
			t.Error("the abort was refused")
		}
		c.send(c.prompt("3", "Go.")) // what comes after the abort is not touched
		c.result("completed", "completed")
		c.end()
	})
	bubble(t, "the memory", func(t *testing.T) {
		c := begin(t, &script{waits: map[int]bool{1: true}})
		c.configure(object{"memory": object{"mode": "relay"}})
		c.send(c.prompt("1", "Go."))
		if len(c.host.session.memories) != 0 {
			t.Fatal("the run began without waiting for the memory")
		}
		c.send(object{"type": "abort", "id": "2"}) // the clock stands still
		if len(c.host.session.memories) != 1 {
			t.Error("the abort waits for the memory")
		}
		time.Sleep(eventsTimeout)
		c.result("cancelled", "aborted")
		c.end()
	})
}

func TestApprovalWaits(t *testing.T) {
	begun := func(t *testing.T, answers ...object) *talk {
		c := begin(t, &script{answers: answers})
		c.configure(object{"tools": object{"approval": "always"}, "approvals": object{"timeout_ms": 5000}})
		c.send(c.prompt("1", "Go."))
		return c
	}
	respond := func(c *talk, more object) {
		answer := object{"type": "approval_response", "id": c.last("approval_request")["id"]}
		for name, value := range more {
			answer[name] = value
		}
		c.send(answer)
	}
	read := func(c *talk) any { return at(c.last("tool_execution_end"), "result.content.0.text") }

	bubble(t, "no answer in time", func(t *testing.T) {
		c := begun(t, call("t1", "bash", object{"command": "make"}))
		request := c.last("approval_request")
		if request["expires_at"] != stamp(time.Now().Add(5*time.Second)) {
			t.Errorf("the question ends at %v", request["expires_at"])
		}
		time.Sleep(5 * time.Second)
		if c.last("approval_resolved")["decision"] != expired || read(c) != "Denied: the approval request expired" {
			t.Errorf("the model reads %q", read(c))
		}
		respond(c, object{"decision": "allow_once"}) // too late
		if len(c.host.session.ran) != 0 || len(c.records("approval_resolved")) != 1 {
			t.Error("the late answer had an effect")
		}
		c.end()
	})
	bubble(t, "an answer that cannot be read", func(t *testing.T) {
		c := begun(t, call("t1", "bash", object{"command": "make"}))
		respond(c, object{"decision": "allow_once", "reasons": "typo"})
		respond(c, object{"decision": "yes"})
		if len(c.records("approval_resolved")) != 0 {
			t.Fatal("the question was answered")
		}
		respond(c, object{"decision": "deny"})
		if read(c) != "Denied: not approved" {
			t.Errorf("the model reads %q", read(c))
		}
		c.end()
	})
	bubble(t, "other arguments", func(t *testing.T) {
		c := begun(t, call("t1", "write", object{"path": "a.txt", "content": "a"}),
			call("t2", "write", object{"path": "b.txt", "content": "b"}))
		respond(c, object{"decision": "allow_once", "edited_arguments": object{"path": "c.txt", "content": "c\n"}})
		if want := `write {"content":"c\n","path":"c.txt"}`; !slices.Equal(c.host.session.ran, []string{want}) {
			t.Errorf("these calls ran: %q", c.host.session.ran)
		}
		if changed := c.last("file_changed"); changed["path"] != "c.txt" || changed["change"] != "added" {
			t.Errorf("the change is %s", toJSON(t, changed))
		}
		// An approval does not reach beyond the path policy.
		respond(c, object{"decision": "allow_once", "edited_arguments": object{"path": "../d.txt", "content": "d"}})
		if read(c) != "Tool path is outside the workspace" || len(c.host.session.ran) != 1 {
			t.Errorf("the model reads %q", read(c))
		}
		c.end()
	})
	bubble(t, "the folder changes while the person thinks", func(t *testing.T) {
		c := begun(t, call("t1", "write", object{"path": "out/a.txt", "content": "a"}))
		if err := os.Symlink(c.root, filepath.Join(c.workspace(), "out")); err != nil {
			t.Fatal(err)
		}
		respond(c, object{"decision": "allow_once"})
		if read(c) != "Tool path is outside the workspace" || len(c.host.session.ran) != 0 {
			t.Errorf("the model reads %q", read(c))
		}
		c.end()
	})
	bubble(t, "allowed for good", func(t *testing.T) {
		c := begun(t, call("t1", "bash", object{"command": "pnpm test a"}), call("t2", "bash", object{"command": "pnpm test b"}),
			call("t3", "bash", object{"command": "pnpm test b; rm -r ."}))
		respond(c, object{"decision": "allow_always"})
		if n := len(c.host.session.ran); n != 2 || len(c.records("approval_request")) != 2 {
			t.Errorf("%d calls ran after %d questions", n, len(c.records("approval_request")))
		}
		c.end()
	})
	bubble(t, "before the start of the call", func(t *testing.T) {
		c := begun(t, call("t1", "bash", object{"command": "make"}))
		if len(c.records("tool_execution_start")) != 0 {
			t.Error("the call began before the answer")
		}
		c.end()
		// The end of the input ends the question and the run, and the caller still gets the result.
		order := c.order()
		want := []string{"approval_request", "approval_resolved", "tool_execution_start", "tool_execution_end"}
		if i := slices.Index(order, want[0]); !slices.Equal(order[i:i+4], want) {
			t.Errorf("the records are %v", order)
		}
		c.result("cancelled", "aborted")
	})
}

func TestMemory(t *testing.T) {
	relay := object{"memory": object{"mode": "relay"}, "telemetry": object{"mode": "off"}}
	bubble(t, "no answer", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(relay)
		before := time.Now()
		c.send(c.prompt("1", "Go."))
		if len(c.order()) != 2 || at(c.response("1"), "data.disposition") != "started" {
			t.Errorf("the records are %v", c.order())
		}
		time.Sleep(contextTimeout + eventsTimeout)
		if r := c.result("completed", "completed"); time.Since(before) > contextTimeout+eventsTimeout {
			t.Errorf("the result is %s", toJSON(t, r))
		}
		if c.host.session.memories[0] != nil || len(c.records("notice")) != 1 {
			t.Error("the caller did not hear once that there is no memory")
		}
		c.send(object{"type": "memory_response", "id": "memreq_1", "ok": true, "data": object{"context": "late"}})
		if _, ok := c.logged("memory_response for no waiting request ignored"); !ok {
			t.Error("the late answer is not in the log")
		}
		c.end()
	})
	bubble(t, "asked for once", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(relay)
		c.send(c.prompt("1", "Go."))
		c.send(object{"type": "memory_response", "id": "memreq_1", "ok": true, "data": object{"context": "Use make.", "tokens": 3}})
		c.send(object{"type": "memory_response", "id": "memreq_2", "ok": true, "data": object{"accepted": 1}})
		c.send(c.prompt("2", "Again."))
		c.send(object{"type": "memory_response", "id": "memreq_3", "ok": true, "data": object{}})
		var ops []any
		for _, r := range c.records("memory_request") {
			ops = append(ops, r["op"])
		}
		if !slices.Equal(ops, []any{"context", "events", "events"}) {
			t.Errorf("the questions are %v", ops)
		}
		got := c.host.session.memories
		if len(got) != 2 || got[0] == nil || got[1] == nil || got[0].Text != "Use make." || got[1].Text != "Use make." {
			t.Errorf("the memories are %v", got)
		}
		if len(c.records("entry_appended", "notice")) != 0 {
			t.Error("the caller was told of the entry with the memory")
		}
		c.end()
	})
	// The memory of one run must never reach another one: they can belong to different organizations.
	bubble(t, "of another run", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(relay)
		s := c.host.session
		s.entries = []session.Entry{{Type: entryCustom, ID: "e_1", Raw: []byte(`{"type":"custom","id":"e_1","parentId":null,` +
			`"customType":"` + MemoryEntry + `","data":{"key":"hands-run:run_2","text":"foreign","tokens":1}}`)}}
		c.send(c.prompt("1", "Go."))
		c.send(object{"type": "memory_response", "id": "memreq_1", "ok": true, "data": object{"context": "own"}})
		if got := s.memories[0]; got == nil || got.Text != "own" {
			t.Errorf("the memory is %v", got)
		}
		c.end()
	})
	bubble(t, "the tools", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(relay)
		link := c.host.session.link
		var items []MemoryItem
		var id string
		var err error
		go func() { items, err = link.Recall(t.Context(), "tests", 0) }()
		c.records()
		if body := c.last("memory_request")["body"]; !reflect.DeepEqual(body, object{"query": "tests", "limit": 8.0}) {
			t.Errorf("the question is %v", body)
		}
		c.send(object{"type": "memory_response", "id": "memreq_1", "ok": true, "data": object{"data": []any{
			object{"ref": "m1", "text": "Use make.", "score": 0.5}, object{"ref": "m2"},
		}}})
		if want := []MemoryItem{{"m1", "fact", "Use make.", 0.5}}; err != nil || !slices.Equal(items, want) {
			t.Errorf("got %v, %v", items, err)
		}
		go func() { id, _, err = link.Remember(t.Context(), "fact", "The tests need make.") }()
		c.records()
		c.send(object{"type": "memory_response", "id": "memreq_2", "ok": true, "data": object{"id": "m3"}})
		if err != nil || id != "m3" {
			t.Errorf("got %q, %v", id, err)
		}
		go func() { _, err = link.Recall(t.Context(), "tests", 0) }()
		time.Sleep(memoryTimeout)
		if synctest.Wait(); !errors.Is(err, ErrNoMemory) {
			t.Errorf("got %v", err)
		}
		c.end()
	})
}

// What a tool or a provider gives back can hold a credential. It gets into no record, no log line and no checkpoint.
func TestSecretsStayInside(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const header, cookie = "token \"with\"\nquotes/and more", "session=0123456789"
		c := begin(t, &script{about: About{Servers: true}, answers: []object{
			call("t1", "bash", object{"command": "echo " + testKey, testKey: header}),
			failing("401: the key " + testKey + " and " + header),
		}})
		c.configure(object{
			"tools": object{"approval": "always"}, "telemetry": object{"mode": "relay", "capture_content": true},
			"mcp_servers": []any{object{"name": "one", "url": "https://one.example.com",
				"headers": object{"X-Api-Key": header, "Cookie": cookie, "X-Version": "2024-01-01"}}},
		})
		c.send(c.prompt("1", "The key is "+testKey+", the cookie "+cookie+", the version 2024-01-01."))
		c.send(object{"type": "approval_response", "id": c.last("approval_request")["id"], "decision": "deny", "reason": testKey})
		c.result("failed", "model_error")
		c.send(object{"type": "get_messages", "id": "2"})
		c.send(object{"type": "checkpoint_export", "id": "3", "path": filepath.Join(c.checkpoints(), "cp_1.jsonl")})
		c.host.session.link.Log("info", "from the session: "+testKey, object{"note": header, "deep": object{"Password": "x"}})
		c.end()

		checkpoint, err := os.ReadFile(filepath.Join(c.checkpoints(), "cp_1.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for place, text := range map[string]string{
			"the records": toJSON(t, c.records()), "the log": c.log.String(), "the checkpoint": string(checkpoint),
		} {
			for _, secret := range []string{testKey, "quotes/and more", cookie} {
				if strings.Contains(text, secret) {
					t.Errorf("%s hold %q", place, secret)
				}
			}
			if place != "the log" && !strings.Contains(text, "the version 2024-01-01") {
				t.Errorf("%s lost a text that is no secret", place)
			}
		}
		if fields, ok := c.logged("from the session: " + redacted); !ok || at(fields, "deep.Password") != redacted {
			t.Errorf("the log line is %v", fields)
		}
		// The log says nothing of the message or the system prompt.
		if strings.Contains(c.log.String(), "the version 2024-01-01") {
			t.Error("the log holds the message")
		}
	})
}

func TestTelemetryWithContent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		token := "ghp_" + strings.Repeat("a1", 15) // looks like a credential, and nobody named it one
		c := begin(t, &script{answers: []object{failing("529 overloaded"), call("t1", "bash", object{"command": "echo " + token})}})
		c.configure(object{"telemetry": object{"mode": "relay", "capture_content": true}, "system_prompt": "Be short."})
		c.send(c.prompt("1", "First."))
		c.send(c.prompt("2", "Second."))
		c.send(object{"type": "compact", "id": "3"})
		c.end()
		var names []any
		for _, record := range c.records("telemetry_span") {
			names = append(names, at(record, "span.name"))
			if at(record, "span.trace_id") != traceID || at(record, "span.parent_span_id") != callerID {
				t.Errorf("the span is %s", toJSON(t, record))
			}
		}
		if want := []any{
			"chat claude-sonnet-4-5", "chat claude-sonnet-4-5", "execute_tool bash", "chat claude-sonnet-4-5", "veyra.compaction",
		}; !slices.Equal(names, want) {
			t.Fatalf("the spans are %v", names)
		}
		failed, called, ran := c.records("telemetry_span")[0], c.records("telemetry_span")[1], c.records("telemetry_span")[2]
		attributes := func(record object) object { return at(record, "span.attributes").(object) }
		if a := attributes(failed); a["error.type"] != "overloaded" || at(failed, "span.status.code") != "error" ||
			a["gen_ai.system_instructions"] != "Be short." ||
			a["gen_ai.input.messages"] != `[{"role":"user","parts":[{"content":"First.","type":"text"}]}]` {
			t.Errorf("the first span is %s", toJSON(t, failed))
		}
		if a := attributes(called); a["veyra.retry.attempt"] != nil { // another run, so no retry
			t.Errorf("the second span is %s", toJSON(t, called))
		}
		if a := attributes(ran); a["gen_ai.tool.call.arguments"] != `{"command":"echo `+redacted+`"}` ||
			a["gen_ai.tool.call.result"] != "Tests: 12 passed" {
			t.Errorf("the third span is %s", toJSON(t, ran))
		}
	})
}

func TestEndOfTheTalk(t *testing.T) {
	waiting := func(t *testing.T) *talk {
		c := begin(t, &script{waits: map[int]bool{1: true}})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		return c
	}
	bubble(t, "the input ends", func(t *testing.T) {
		c := waiting(t)
		c.end()
		c.result("cancelled", "aborted")
		if !c.host.session.closed {
			t.Error("the session was not closed")
		}
	})
	bubble(t, "the context ends", func(t *testing.T) {
		c := waiting(t)
		c.stop()
		synctest.Wait()
		c.result("cancelled", "aborted")
		if err := c.finish(); !errors.Is(err, context.Canceled) {
			t.Errorf("Serve returned %v", err)
		}
	})
	bubble(t, "the output breaks", func(t *testing.T) {
		h := &script{about: About{Version: "0.1.0", Servers: true}}
		in, caller := io.Pipe()
		done := make(chan error, 1)
		broken := errors.New("nobody reads")
		go func() { done <- Serve(t.Context(), in, writer(func([]byte) (int, error) { return 0, broken }), h) }()
		if err := <-done; !errors.Is(err, broken) {
			t.Errorf("Serve returned %v", err)
		}
		_ = caller.Close()
	})
}

type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

// A session that breaks its promises does not leave the caller without an answer or a result.
func TestSessionThatFails(t *testing.T) {
	bubble(t, "no run follows", func(t *testing.T) {
		c := begin(t, &script{sendErr: errors.New("no room")})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		if at(c.response("1"), "data.disposition") != "started" {
			t.Errorf("the answer is %s", toJSON(t, c.response("1")))
		}
		if r := c.result("failed", "agent_error"); at(r, "failure.message") != "The run could not start: no room" {
			t.Errorf("the result is %s", toJSON(t, r))
		}
		c.end()
	})
	bubble(t, "no word about the message", func(t *testing.T) {
		c := begin(t, &script{silent: true})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		c.refused("1", codeInternal)
		c.end()
	})
	bubble(t, "events that only this package sends", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(nil)
		link, before := c.host.session.link, len(c.order())
		link.Emit(Event{Type: "result", Fields: []byte(`{}`)})
		link.Emit(Event{Type: "turn_start", Fields: []byte(`{"seq":9}`)})
		link.Emit(Event{Type: "turn_start", Fields: []byte(`[]`)})
		link.Emit(Event{Type: "turn_start"})
		if got := c.order()[before:]; !slices.Equal(got, []string{"turn_start"}) {
			t.Errorf("the records are %v", got)
		}
		c.end()
	})
}

func TestCommandsOnTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := begin(t, &script{answers: []object{say(" First answer. "), say("Second answer.")}})
		c.configure(nil)
		data := func(record object) any {
			c.send(record)
			return c.response(record["id"].(string))["data"]
		}
		c.send(object{"type": "clone", "id": "0"})
		c.refused("0", codeNotFound)
		if got := data(object{"type": "get_last_assistant_text", "id": "1"}); !reflect.DeepEqual(got, object{}) {
			t.Errorf("the last text is %v", got)
		}
		c.send(c.prompt("2", "First."))
		c.send(c.prompt("3", "Second."))
		if got := data(object{"type": "get_last_assistant_text", "id": "4"}); at(got, "text") != "Second answer." {
			t.Errorf("the last text is %v", got)
		}
		c.send(object{"type": "fork", "id": "5", "entryId": "e_3"}) // an answer of the model
		c.refused("5", codeNotFound)
		got := data(object{"type": "fork", "id": "6", "entryId": "e_4"}) // the second message
		if !reflect.DeepEqual(got, object{"text": "Second.", "cancelled": false}) {
			t.Errorf("the fork is %v", got)
		}
		if messages, _ := at(data(object{"type": "get_messages", "id": "7"}), "messages").([]any); len(messages) != 3 {
			t.Errorf("the fork has %d messages, want 3", len(messages))
		}
		forked := at(data(object{"type": "get_state", "id": "8"}), "sessionId")
		if got := data(object{"type": "clone", "id": "9"}); !reflect.DeepEqual(got, object{"cancelled": false}) {
			t.Errorf("the clone is %v", got)
		}
		if id := at(data(object{"type": "get_state", "id": "10"}), "sessionId"); id == forked || forked == "ses_1" {
			t.Error("a new conversation has the id of the old one")
		}

		set := func(id, provider, model string) object {
			return object{"type": "set_model", "id": id, "provider": provider, "modelId": model}
		}
		c.send(set("11", "anthropic", "none"))
		c.refused("11", codeNotFound)
		c.send(set("12", "openai", "free"))
		c.refused("12", codeCredentials)
		if got := data(set("13", "anthropic", "free")); at(got, "id") != "free" {
			t.Errorf("the model is %v", got)
		}
		want := object{"steering": []any{}, "followUp": []any{}}
		if got := data(object{"type": "clear_queue", "id": "14"}); !reflect.DeepEqual(got, want) {
			t.Errorf("the queue is %v", got)
		}
		c.end()
	})
}
