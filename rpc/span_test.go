package rpc

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTraces(t *testing.T) {
	at, ok := continueTrace("00-" + traceID + "-" + callerID + "-00")
	if !ok || at.id != traceID || at.parent != callerID || at.span == callerID || len(at.span) != 16 {
		t.Errorf("the trace is %v, %v", at, ok)
	}
	// What a run does stands right below the span of the caller, because nobody hears of the span of a command.
	if child := at.above().child(); child.parent != callerID || child.header() != "00-"+traceID+"-"+child.span+"-00" {
		t.Errorf("the child is %v", child)
	}
	for _, text := range []string{"", "00-" + strings.Repeat("0", 32) + "-" + callerID + "-01", "00-" + traceID + "-" + strings.Repeat("0", 16) + "-01"} {
		at, ok := continueTrace(text)
		if ok || len(at.id) != 32 || at.parent != "" || at.id == traceID {
			t.Errorf("%q gives %v, %v", text, at, ok)
		}
		if child := at.above().child(); child.parent != at.span {
			t.Errorf("the child of a new trace is %v", child)
		}
	}
}

func TestMask(t *testing.T) {
	tr := &tracer{secrets: &secrets{}}
	tr.secrets.add(testKey)
	long := strings.Repeat("Ab1", 12)
	for text, want := range map[string]string{
		"key " + testKey:                       "key " + redacted,
		"sk-" + "ant-" + long:                  redacted,
		"x github" + "_pat_" + long:            "x " + redacted,
		"AKIA" + strings.Repeat("Z", 16) + ".": redacted + ".",
		"eyJ" + long + "." + long + "." + long: redacted,
		"Authorization: Bearer " + long + "==": "Authorization: Bearer " + redacted,
		"-----BEGIN" + " PRIVATE KEY-----\n" + long + "\n-----END" + " PRIVATE KEY-----": redacted,
		"a task-force and a bearer of news":                                              "a task-force and a bearer of news",
	} {
		if got := tr.mask(text); got != want {
			t.Errorf("%q becomes %q, want %q", text, got, want)
		}
	}
	// A credential at the place of the cut is masked before the cut.
	text := strings.Repeat("é", 60) + " sk-" + "ant-" + long + strings.Repeat(" é", 30)
	if got := tr.bounded(text, 95); strings.Contains(got, "sk-") || !strings.HasSuffix(got, "… [truncated]") {
		t.Errorf("the text becomes %q", got)
	}
}

// The newest messages are the ones that explain a call, so the oldest are left out.
func TestMessagesOfASpan(t *testing.T) {
	tr := &tracer{secrets: &secrets{}}
	big := strings.Repeat("a", maxPayload/2)
	messages := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"` + big + `"}`), json.RawMessage(`{"role":"user","content":"` + big + `"}`),
		json.RawMessage(`{"role":"custom","content":"x"}`),
		json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"hm"},{"type":"thinking","redacted":true},
			{"type":"image","data":"aGk=","mimeType":"image/png"},{"type":"toolCall","id":"t","name":"read","arguments":{"path":"a"}}]}`),
		json.RawMessage(`{"role":"toolResult","toolCallId":"t","content":[{"type":"text","text":"b"}]}`),
	}
	var got []payload
	if err := json.Unmarshal([]byte(tr.messages(messages)), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || len(got[0].Parts[0]["content"].(string)) != len(big) {
		t.Fatalf("there are %d messages", len(got))
	}
	want := `[{"role":"assistant","parts":[{"content":"hm","type":"reasoning"},{"mime_type":"image/png","modality":"image","type":"blob"},` +
		`{"arguments":{"path":"a"},"id":"t","name":"read","type":"tool_call"}]},` +
		`{"role":"tool","parts":[{"id":"t","result":"b","type":"tool_call_response"}]}]`
	if text := toJSON(t, got[1:]); text != want {
		t.Errorf("the messages are\n%s\nwant\n%s", text, want)
	}
}

func TestErrorTypes(t *testing.T) {
	for text, want := range map[string]string{
		"429 Too Many Requests": "rate_limited", "529 overloaded_error": "overloaded", "socket hang up": "timeout",
		"401 Unauthorized": "credentials", "invalid x-api-key": "credentials", "prompt is too long": "context_overflow",
		"what?": "provider_error",
	} {
		if got := errorType(text); got != want {
			t.Errorf("%q is %s, want %s", text, got, want)
		}
	}
}
