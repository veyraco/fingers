package hostresult

import (
	"encoding/json"
	"testing"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// The result of a call as the engine gets it, from the line of tools/PROTOCOL.md. The place of the whole output stands in the
// details, and only when there is one: without it nothing may be cut (GR659).
func TestResultOfAnAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		line    string
		status  port.ToolStatus
		body    string
		cut     bool
		details string
	}{
		"a file": {
			`{"id":"c1","t":"result","status":"ok","text":"one","truncated":false,"full":"","details":{"contentHash":"ab","bytes":3}}`,
			port.ToolOK, "one", false, `{"bytes":3,"contentHash":"ab"}`,
		},
		"a long output": {
			`{"id":"c1","t":"result","status":"ok","text":"two","truncated":true,"full":"/out/1 <a>.txt","details":{"exitCode":0}}`,
			port.ToolOK, "two", true, `{"exitCode":0,"full":"/out/1 \u003ca\u003e.txt"}`,
		},
		"no facts":              {`{"status":"ok","text":"two","full":"/out/1.txt"}`, port.ToolOK, "two", false, `{"full":"/out/1.txt"}`},
		"nothing to say":        {`{"status":"error","text":"no","full":"","details":{}}`, port.ToolError, "no", false, ``},
		"above the limit":       {`{"status":"ok","text":"abcdefg"}`, port.ToolOK, "abcde", true, ``},
		"above it, in a letter": {`{"status":"ok","text":"abcdäg"}`, port.ToolOK, "abcd", true, ``},
	} {
		var a Answer
		if err := json.Unmarshal([]byte(c.line), &a); err != nil {
			t.Fatal(err)
		}
		r, err := a.ToolResult(5)
		if err != nil || r.Status != c.status || string(r.Body) != c.body || r.Truncated != c.cut || string(r.Details) != c.details {
			t.Errorf("%s: got %+v with the details %s, %v", name, r, r.Details, err)
		}
		if r.Label != port.LabelOutsideContent {
			t.Errorf("%s: the label is %d", name, r.Label)
		}
	}
	for _, limit := range []int{0, -1} { // the tool has no limit, as for the engine
		r, err := Answer{Status: "ok", Text: "abcdefg"}.ToolResult(limit)
		if err != nil || string(r.Body) != "abcdefg" || r.Truncated {
			t.Errorf("with the limit %d: got %+v, %v", limit, r, err)
		}
	}
}

// A picture stands behind the text that names it.
func TestPictureOfAnAnswer(t *testing.T) {
	var a Answer
	if err := json.Unmarshal([]byte(`{"status":"ok","text":"A picture","images":[{"mediaType":"image/png","data":"aGk="}]}`), &a); err != nil {
		t.Fatal(err)
	}
	r, err := a.ToolResult(100)
	if err != nil || r.Body != nil || len(r.Content) != 2 || string(r.Content[0].Text) != "A picture" {
		t.Fatalf("got %+v, %v", r, err)
	}
	if i := r.Content[1]; i.Kind != dialect.ContentImage || string(i.Image.Data) != "hi" || i.Image.Size != 2 || i.Image.Hash == [32]byte{} {
		t.Errorf("the picture is %+v", i)
	}
}
