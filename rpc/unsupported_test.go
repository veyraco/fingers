package rpc

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// What a session never does is told as unsupported, with its reason, and is no fault in the log.
func TestCompactThatNeverWorks(t *testing.T) {
	bubble(t, "compact", func(t *testing.T) {
		c := begin(t, &script{compact: func(context.Context) error { return ErrUnsupported{"it cannot be asked for"} }})
		c.configure(nil)
		c.send(object{"type": "compact", "id": "1"})
		if text := c.refused("1", codeUnsupported); !strings.Contains(text, "it cannot be asked for") {
			t.Errorf("the error is %q", text)
		}
		if _, ok := c.logged("command failed unexpectedly"); ok {
			t.Error("the log calls it a fault")
		}
		c.end()
	})
}

// A Host that did not announce tool servers is never opened with one, also when it would take everything.
func TestServersThatNobodyAnnounced(t *testing.T) {
	bubble(t, "configure", func(t *testing.T) {
		c := begin(t, &script{})
		conf := object{
			"type": "configure", "id": "1", "workspace": object{"root": c.workspace()},
			"model":       object{"provider": "anthropic", "model_id": "claude-sonnet-4-5"},
			"mcp_servers": []any{object{"name": "one", "url": "https://one.example.com"}},
		}
		c.send(conf)
		if text := c.refused("1", codeUnsupported); !strings.Contains(text, "mcp_servers") {
			t.Errorf("the error is %q", text)
		}
		if c.host.session != nil {
			t.Error("the Host was opened")
		}
		conf["id"], conf["mcp_servers"] = "2", []any{}
		c.send(conf)
		if at(c.response("2"), "success") != true {
			t.Errorf("an empty list was refused: %s", toJSON(t, c.response("2")))
		}
		c.end()
	})
}

// A call without an answer counts for the limits and is no turn. When it reaches one, the caller hears it before the end.
func TestUseWithoutAnAnswer(t *testing.T) {
	use := ModelUse{"anthropic", "claude-sonnet-4-5", json.RawMessage(
		`{"input":100,"output":10,"cacheRead":0,"cacheWrite":0,"totalTokens":110,"cost":{"input":0.004,"output":0.006,"total":0.01}}`)}
	bubble(t, "limit", func(t *testing.T) {
		c := begin(t, &script{used: []ModelUse{use}, answers: []object{say("Done.")}})
		c.configure(object{"limits": object{"max_cost_usd": 0.005}})
		before := len(c.order())
		c.send(c.prompt("1", "Go."))
		r := c.result("stopped", "max_cost_reached")
		if r["turns"] != 0.0 || at(r, "usage.cost_usd.total") != 0.01 || len(c.host.session.calls) != 0 {
			t.Errorf("after %d model calls the result is %s", len(c.host.session.calls), toJSON(t, r))
		}
		want := []string{"agent_start", "usage", "notice", "agent_end", "agent_settled", "result"}
		if got := c.order()[before:]; !slices.Equal(got, want) {
			t.Errorf("the records are %v, want %v", got, want)
		}
		c.end()
	})
	bubble(t, "no limit", func(t *testing.T) {
		c := begin(t, &script{used: []ModelUse{use, use}, answers: []object{say("Done.")}})
		c.configure(object{"limits": object{"max_turns": 2}})
		c.send(c.prompt("1", "Go."))
		if r := c.result("completed", "completed"); r["turns"] != 1.0 || len(c.records("usage")) != 3 ||
			!same(at(r, "usage.cost_usd.total"), 0.03) {
			t.Errorf("the result is %s", toJSON(t, r))
		}
		c.end()
	})
}
