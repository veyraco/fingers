package rpc

import (
	"slices"
	"strings"
	"testing"
)

// update is an event of a stream about one part of an answer.
func update(kind string, part int, more object) object {
	event := object{"type": kind, "contentIndex": part}
	for name, value := range more {
		event[name] = value
	}
	return object{"usage": object{"output": 1}, "assistantMessageEvent": event}
}

// A stream cuts a text wherever it wants. No piece of a secret leaves, and nothing of the other text is lost.
func TestSecretsInPieces(t *testing.T) {
	bubble(t, "of an answer", func(t *testing.T) {
		text := func(piece string) object { return update("text_delta", 0, object{"delta": piece}) }
		args := func(piece string) object { return update("toolcall_delta", 1, object{"delta": piece}) }
		c := begin(t, &script{updates: []object{
			update("text_start", 0, nil),
			text("The key is " + testKey[:9]),
			update("toolcall_start", 1, object{"id": "t1", "toolName": "bash"}),
			args(`{"k":"` + testKey[:4]),
			text(testKey[9:12]),
			text(testKey[12:] + ", a key"), // the last word may be the beginning of another one
			update("text_end", 0, object{"content": "The key is " + testKey + ", a key"}),
			args(testKey[4:] + `","of":"key-`),
		}})
		c.configure(nil)
		c.send(c.prompt("1", "Go."))
		c.result("completed", "completed")
		c.end()

		var got []string
		parts := map[any]string{}
		for _, record := range c.records("message_update", "message_end") {
			event, _ := record["assistantMessageEvent"].(object)
			if event == nil {
				if at(record, "message.role") == roleAssistant {
					got = append(got, "end")
				}
				continue
			}
			if at(record, "usage.output") != 1.0 {
				t.Errorf("the record lost a member: %s", toJSON(t, record))
			}
			delta, _ := event["delta"].(string)
			parts[event["contentIndex"]] += delta
			got = append(got, strings.TrimSpace(event["type"].(string)+" "+delta))
		}
		want := []string{
			"text_start", "text_delta The key is", "toolcall_start", `toolcall_delta {"k":"`, "text_delta",
			"text_delta " + redacted + ", a", "text_delta key", "text_end",
			"toolcall_delta " + redacted + `","of":"`, "toolcall_delta key-", "end",
		}
		if !slices.Equal(got, want) {
			t.Errorf("the records are\n%q\nwant\n%q", got, want)
		}
		if parts[0.0] != "The key is "+redacted+", a key" || parts[1.0] != `{"k":"`+redacted+`","of":"key-` {
			t.Errorf("the caller reads %q", parts)
		}
		if _, ok := c.logged(removedSecret); !ok {
			t.Error("the log does not say that a secret was in the answer")
		}
	})
	bubble(t, "of a tool", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(nil)
		image := object{"type": "image", "data": "AAAA", "mimeType": "image/png"}
		for _, text := range []string{"a " + testKey[:20], "a " + testKey + " b", "a plain text"} {
			c.host.session.emit("tool_execution_update", object{
				"toolCallId": "t1", "toolName": "bash", "args": object{},
				"partialResult": object{"content": []any{image, object{"type": "text", "text": text}}, "details": object{"n": 1}},
			})
		}
		c.end()
		var got []string
		for _, record := range c.records("tool_execution_update") {
			if at(record, "partialResult.content.0.data") != "AAAA" || at(record, "partialResult.details.n") != 1.0 {
				t.Errorf("the record lost a member: %s", toJSON(t, record))
			}
			text, _ := at(record, "partialResult.content.1.text").(string)
			got = append(got, text)
		}
		if want := []string{"a ", "a " + redacted + " b", "a plain text"}; !slices.Equal(got, want) {
			t.Errorf("the caller reads %q, want %q", got, want)
		}
	})
}

// An update that this package cannot look into could hold anything.
func TestUpdatesOfAnotherForm(t *testing.T) {
	bubble(t, "of an answer", func(t *testing.T) {
		c := begin(t, &script{})
		c.configure(nil)
		before := len(c.order())
		c.host.session.emit("message_update", object{"assistantMessageEvent": object{"contentIndex": "first", "delta": "a"}})
		if got := c.order()[before:]; len(got) != 0 {
			t.Errorf("the records are %v", got)
		}
		c.end()
	})
}
