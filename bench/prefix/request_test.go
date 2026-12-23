package main

import (
	"net"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// content returns a request with a system section and these messages, cut into buffers at an odd place.
func content(system, messages string) dialect.Content {
	half := len(messages) / 2
	return dialect.Content{Sections: []dialect.Section{
		{Name: dialect.SectionSystem, Data: net.Buffers{[]byte(system)}},
		{Name: dialect.SectionMessages, Data: net.Buffers{[]byte(messages[:half]), []byte(messages[half:])}},
	}}
}

// The program ends with an error when a request does not begin with what the provider has in its cache (GT13). So it must see
// one changed byte there, and must not take a mark that moved on for a change.
func TestFollowsSeesEveryByteBeforeTheLastMark(t *testing.T) {
	const (
		mark     = plainMark
		long     = `,"cache_control":{"type":"ephemeral","ttl":"1h"}`
		marked   = `[{"a":"core"` + long + `},{"b":"one"` + mark + `}]`
		unmarked = `[{"a":"core"},{"b":"one"}]`
	)
	for name, c := range map[string]struct {
		before, now string
		system      string
		want        bool
	}{
		"the mark moves on":              {marked, `[{"a":"core"` + long + `},{"b":"one"},{"c":"two"` + mark + `}]`, "rules", true},
		"both marks are there":           {marked, `[{"a":"core"` + long + `},{"b":"one"` + mark + `},{"c":"two"` + mark + `}]`, "rules", true},
		"a byte changed":                 {marked, `[{"a":"core"` + long + `},{"b":"onE"},{"c":"two"` + mark + `}]`, "rules", false},
		"the long mark became another":   {marked, `[{"a":"core"` + mark + `},{"b":"one"},{"c":"two"` + mark + `}]`, "rules", false},
		"a message is gone":              {marked, `[{"a":"core"` + long + `},{"c":"two"` + mark + `}]`, "rules", false},
		"the system text changed":        {marked, `[{"a":"core"` + long + `},{"b":"one"},{"c":"two"` + mark + `}]`, "rulez", false},
		"what followed the mark differs": {`[{"a":"one"` + mark + `},{"b":"two"}]`, `[{"a":"one"},{"b":"2"` + mark + `}]`, "rules", true},
		"without marks, more at the end": {unmarked, `[{"a":"core"},{"b":"one"},{"c":"two"}]`, "rules", true},
		"without marks, a byte changed":  {unmarked, `[{"a":"core"},{"b":"onE"},{"c":"two"}]`, "rules", false},
	} {
		if got := newRequest(content(c.system, c.now)).follows(newRequest(content("rules", c.before))); got != c.want {
			t.Errorf("%s: follows = %v, want %v", name, got, c.want)
		}
	}
}
