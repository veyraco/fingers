// Package hostresult makes the result of a tool call from an answer of the tool host (toolhost.v1, tools/PROTOCOL.md). Every
// adapter between the engine and a tool host uses it, on one machine and in a cluster, so there is one rule for what stands in
// port.ToolResult.Details (GR659).
package hostresult

import (
	"crypto/sha256"
	"encoding/json"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// Answer is what a line of the type result says about its call (TS7). A field that is not named here is ignored.
type Answer struct {
	Status    string `json:"status"` // "ok" or "error"
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	Full      string `json:"full"` // the file with the whole output, on the machine of the host
	Images    []struct {
		MediaType string `json:"mediaType"`
		Data      []byte `json:"data"` // base64 in the line
	} `json:"images"`
	Details map[string]json.RawMessage `json:"details"`
}

// ToolResult returns the result of the call. A text above maxBytes is cut at the border of a character; 0 or less means that the
// tool has no limit, as in toolcall. Details is the object of the answer, with the path of the whole output in the field "full" when
// there is one (GR659).
//
// Whatever a file or a command says can come from anywhere, so none of it may give the model orders (FG51).
func (a Answer) ToolResult(maxBytes int) (port.ToolResult, error) {
	out := port.ToolResult{Status: port.ToolOK, Label: port.LabelOutsideContent, Truncated: a.Truncated, Body: []byte(a.Text)}
	if a.Status != "ok" {
		out.Status = port.ToolError
	}
	if limit := maxBytes; limit > 0 && len(out.Body) > limit {
		for limit > 0 && !utf8.RuneStart(out.Body[limit]) {
			limit--
		}
		out.Body, out.Truncated = out.Body[:limit:limit], true
	}
	if len(a.Images) > 0 {
		if len(out.Body) > 0 {
			out.Content = append(out.Content, dialect.ContentPart{Kind: dialect.ContentText, Text: out.Body})
			out.Body = nil
		}
		for _, image := range a.Images {
			out.Content = append(out.Content, dialect.ContentPart{Kind: dialect.ContentImage, Image: dialect.ImageRef{
				MediaType: image.MediaType, Size: uint64(len(image.Data)), Hash: sha256.Sum256(image.Data), Data: image.Data,
			}})
		}
	}
	var err error
	out.Details, err = details(a.Details, a.Full)
	return out, err
}

// details returns the facts for programs, nil when there are none.
func details(facts map[string]json.RawMessage, full string) ([]byte, error) {
	if full == "" {
		if len(facts) == 0 {
			return nil, nil
		}
		return json.Marshal(facts)
	}
	all := make(map[string]json.RawMessage, len(facts)+1)
	for name, fact := range facts {
		all[name] = fact
	}
	path, err := json.Marshal(full)
	if err != nil {
		return nil, err
	}
	all["full"] = path
	return json.Marshal(all)
}
