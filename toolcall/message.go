package toolcall

import (
	_ "embed" // the text of a result an earlier attempt left
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// earlierChange is the note of FG58. It is a data file here until docs/notes/proposal-FX-17-1.md gives it a place in
// conformance/texts.
//
//go:embed earlier_change.txt
var earlierChange string

// render fills the places of a text of the index: name, value, name, value.
func render(file string, pairs ...string) string { return fill(texts.Get(file), pairs...) }

func fill(text string, pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		pairs[i] = "{{" + pairs[i] + "}}"
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// failure is the error result of a call. cause is for people and records; the model never sees it (DV-15).
func failure(text string, cause error) *port.ToolResult {
	r := &port.ToolResult{Status: port.ToolError, Body: []byte(text), Label: port.LabelInside}
	if cause != nil {
		r.Details, _ = json.Marshal(map[string]string{"error": cause.Error()}) // a string always has a JSON form
	}
	return r
}

func notFound(tool string) *port.ToolResult {
	return failure(render("loop/tool_not_found.txt", "name", tool), nil)
}

func badArguments(tool string, err error) *port.ToolResult {
	return failure(render("loop/invalid_arguments.txt", "name", tool, "error", err.Error()), nil)
}

func internalError(tool string, cause error) *port.ToolResult {
	return failure(render("engine/tool_internal_error.txt", "name", tool), cause)
}

func serviceFailed(tool string, cause error) *port.ToolResult {
	return failure(render("engine/tool_service_failed.txt", "name", tool), cause)
}

func tooLarge(tool string, size, limit int) *port.ToolResult {
	return failure(render("engine/arguments_too_large.txt",
		"name", tool, "bytes", strconv.Itoa(size), "limit", strconv.Itoa(limit)), nil)
}

// addText puts a text of the engine after the result of a tool, after two line feeds. The bytes of the tool's own result
// are not touched, because its owner may still hold them.
func addText(r *port.ToolResult, text string) {
	if len(r.Content) > 0 {
		r.Content = append(slices.Clone(r.Content), dialect.ContentPart{Kind: dialect.ContentText, Text: []byte(text)})
		return
	}
	if len(r.Body) > 0 {
		text = "\n\n" + text
	}
	r.Body = append(slices.Clone(r.Body), text...)
}

// cut shortens a body to a limit, at the border of a character. A limit of zero is none.
func cut(r *port.ToolResult, limit int) {
	if limit <= 0 || len(r.Body) <= limit {
		return
	}
	for limit > 0 && !utf8.RuneStart(r.Body[limit]) {
		limit--
	}
	r.Body, r.Truncated = r.Body[:limit:limit], true
}

func sortedKeys(set map[string]bool) []string { return slices.Sorted(maps.Keys(set)) }
