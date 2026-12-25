package main

import (
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/veyraco/fingers/bench/internal/kit"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/engine/compact/control"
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
		twice    = `[{"a":"one"` + mark + `},{"b":"two"` + mark + `}]` // as a request with a turn behind it has them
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
		"a byte between the two marks":   {twice, `[{"a":"one"},{"b":"twO"` + mark + `},{"c":"three"` + mark + `}]`, "rules", false},
		"two marks move on":              {twice, `[{"a":"one"},{"b":"two"` + mark + `},{"c":"three"` + mark + `}]`, "rules", true},
		"without marks, more at the end": {unmarked, `[{"a":"core"},{"b":"one"},{"c":"two"}]`, "rules", true},
		"without marks, a byte changed":  {unmarked, `[{"a":"core"},{"b":"onE"},{"c":"two"}]`, "rules", false},
	} {
		if got := newRequest(content(c.system, c.now)).follows(newRequest(content("rules", c.before))); got != c.want {
			t.Errorf("%s: follows = %v, want %v", name, got, c.want)
		}
	}
}

// The error of the program has to count a request that broke the rule after a compaction too, or it speaks of none.
func TestTheErrorCountsARequestAfterACompaction(t *testing.T) {
	var mu sync.Mutex
	run, all := &kit.Run{Data: &state{}}, &totals{}
	all.look(&mu, run, content("rules", `[{"a":"one"`+plainMark+`}]`))
	if err := all.err(); err != nil {
		t.Fatalf("one request alone breaks the rule: %v", err)
	}
	run.Steps, run.Data.(*state).rebuilt = 1, true
	all.look(&mu, run, content("rulez", `[{"a":"short"`+plainMark+`}]`))
	if err := all.err(); err == nil || !strings.HasPrefix(err.Error(), "1 of 1 requests") {
		t.Errorf("the error is %v, want one of one request", err)
	}
}

// Leaving older pictures out changes the messages in the middle (FG26). That is no break when the engine reported it, and the
// report holds for one request.
func TestPicturesThatWereReportedAreNoBreak(t *testing.T) {
	const picture, gone = `{"type":"image","n":1}`, `{"type":"text","n":1}`
	for name, c := range map[string]struct {
		reported        bool
		trimmed, breaks int
	}{
		"reported":     {true, 1, 1},
		"not reported": {false, 0, 2},
	} {
		var mu sync.Mutex
		run, all := &kit.Run{Data: &state{}}, &totals{}
		all.look(&mu, run, content("rules", "["+picture+","+picture+plainMark+"]"))
		if c.reported {
			run.Data.(*state).noted(control.PicturesLeftOut)
		}
		run.Steps = 1
		all.look(&mu, run, content("rules", "["+gone+","+picture+plainMark+"]"))
		run.Steps = 2 // fewer pictures once more, and nobody said so
		all.look(&mu, run, content("rules", "["+gone+","+gone+plainMark+"]"))
		if all.trimmed != c.trimmed || all.breaks != c.breaks {
			t.Errorf("%s: %d requests left pictures out and %d broke the rule, want %d and %d", name, all.trimmed, all.breaks, c.trimmed, c.breaks)
		}
	}
}

func TestCheckRefusesARunWithoutATurn(t *testing.T) {
	for turns, fits := range map[int]bool{-1: false, 0: false, 1: true} {
		if err := (options{turns: turns}).check(); (err == nil) != fits {
			t.Errorf("%d turns: %v", turns, err)
		}
	}
}
