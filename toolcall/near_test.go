package toolcall

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/port"
)

// A call of a tool that the run does not have is answered with at most three near names, all of tools that the run may
// use, with the search only when there is something to find, and in at most 300 bytes.
func TestNotFoundNamesNearTools(t *testing.T) {
	defs := func(names ...string) []port.ToolDef {
		out := make([]port.ToolDef, len(names))
		for i, name := range names {
			out[i] = port.ToolDef{Name: name}
		}
		return out
	}
	catalogue := &port.ToolCatalogue{
		Core:     defs("read_file", "post__send"),
		Deferred: defs("read_files", "read_film"),
		Search:   port.ToolDef{Name: "tools__search"},
		Run:      port.ToolDef{Name: "tools__run"},
		Limits:   map[string]port.ToolLimit{"read_fill": {}, "tools__search": {}, "tools__run": {}},
	}
	const search = ". Find other tools with tools__search"
	long := strings.Repeat("é", 400)
	for asked, want := range map[string]string{
		"read_fil":     "Tool read_fil not found. Similar tools: read_file, read_fill, read_film" + search,
		"mail__send":   "Tool mail__send not found. Similar tools: post__send" + search,
		"tools__searc": "Tool tools__searc not found" + search,
		"zzzzzzzz":     "Tool zzzzzzzz not found" + search,
		long:           "Tool " + long[:64] + " not found" + search,
	} {
		got := notFound(catalogue, asked)
		if string(got.Body) != want || got.Status != port.ToolError || len(got.Body) > maxNotFound {
			t.Errorf("%q: %q, want %q", asked, got.Body, want)
		}
	}
	catalogue.Deferred = nil // nothing to search
	if got := string(notFound(catalogue, "zzzzzzzz").Body); got != "Tool zzzzzzzz not found" {
		t.Errorf("without deferred tools: %q", got)
	}
}

// Long names of near tools do not pass the bound: names are left out until the text fits.
func TestNotFoundStaysShort(t *testing.T) {
	stem := strings.Repeat("a", 100)
	catalogue := &port.ToolCatalogue{Limits: map[string]port.ToolLimit{
		stem + "__send": {}, stem + "b__send": {}, stem + "c__send": {},
	}}
	got := string(notFound(catalogue, "x__send").Body)
	if len(got) > maxNotFound || !strings.HasPrefix(got, "Tool x__send not found. Similar tools: "+stem) {
		t.Errorf("%d bytes: %q", len(got), got)
	}
}

// A host that limits the time of a command says so in the definition of bash, with the two times that it enforces.
func TestShellDefinition(t *testing.T) {
	bash := port.ToolDef{Name: "bash", Description: "Run.", Schema: []byte(`{}`)}
	got := ShellDefinition(bash, 2*time.Minute, 30*time.Minute)
	said := strings.TrimPrefix(got.Description, "Run. ")
	if !strings.HasPrefix(said, "Stops after 120 s; set timeout up to 1800 s. ") || len(said) > 300 {
		t.Errorf("%d bytes: %q", len(said), got.Description)
	}
	var schema struct {
		Properties map[string]struct{ Description string }
	}
	if err := json.Unmarshal(got.Schema, &schema); err != nil ||
		schema.Properties["timeout"].Description != "Timeout in seconds (optional)" {
		t.Errorf("%s: %v", got.Schema, err)
	}
	if bash.Description != "Run." {
		t.Errorf("the definition that was passed is changed: %q", bash.Description)
	}
}
