package facts

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/compact/policy"
	journalv1 "github.com/veyraco/fingers/gen/veyra/fingers/journal/v1"
)

func change(tool, target string, state core.ChangeState) *journalv1.MadeChange {
	return &journalv1.MadeChange{Key: "key", Tool: tool, Target: target, State: uint32(state)}
}

// The facts stand behind the summary in a fixed order and in fixed words, whatever the model wrote (FG26).
func TestSummary(t *testing.T) {
	files := policy.Files{Read: []string{"a.txt"}, Modified: []string{"b.txt"}}
	for name, c := range map[string]struct {
		m    *journalv1.Compacted
		want string
	}{
		"no facts": {&journalv1.Compacted{Summary: []byte("Sum.\n")}, "Sum.\n"},
		"all of them": {
			&journalv1.Compacted{
				Summary: []byte("Sum."), Plan: []byte("1. look {{changes}}\n2. write\n"), OpenPoints: []string{"the price\nis missing", " "},
				Files: JoinFiles(files),
				Changes: []*journalv1.MadeChange{
					change("set", "shelf 1", core.ChangeDone), change("mail", "ann", core.ChangeUnknown), change("set", "shelf 2", core.ChangeRefused),
					change("set", "shelf 1", core.ChangeDone),
				},
			},
			"Sum.\n\n<read-files>\na.txt\n</read-files>\n\n<modified-files>\nb.txt\n</modified-files>" +
				"\n\n<plan>\n1. look {{changes}}\n2. write\n</plan>" +
				"\n\n<open-points>\nStill missing at the last check of the job:\n- the price is missing\n</open-points>" +
				"\n\n<changes-made>\nThese changes were already made. Do not make them again:\n" +
				"- mail ann (not known whether it was made; look before you do it again)\n- set shelf 1 (made 2 times)\n</changes-made>",
		},
	} {
		if got := string(Summary(c.m)); got != c.want {
			t.Errorf("%s: got\n%s\nwant\n%s", name, got, c.want)
		}
		block := string(Block(c.m))
		if !strings.Contains(block, "<summary>\n"+c.want+"\n</summary>") {
			t.Errorf("%s: the block is\n%s", name, block)
		}
	}
	if got := SplitFiles(JoinFiles(files)); !slices.Equal(got.Read, files.Read) || !slices.Equal(got.Modified, files.Modified) {
		t.Errorf("the files came back as %+v", got)
	}
	if got := SplitFiles([]string{"old.txt"}); !slices.Equal(got.Read, []string{"old.txt"}) {
		t.Errorf("a plain path came back as %+v", got)
	}
}

// The list of changes has an end, and says so: a run with thousands of them must still fit its window after a compaction.
func TestManyChanges(t *testing.T) {
	m := &journalv1.Compacted{}
	for i := range maxChanges + 7 {
		m.Changes = append(m.Changes, change("set", fmt.Sprintf("t%03d-%s", i, strings.Repeat("é", 300)), core.ChangeDone))
	}
	got := string(Summary(m))
	if strings.Contains(got, "t006-") || !strings.Contains(got, "t007-") || !strings.Contains(got, "t206-") ||
		!strings.Contains(got, "- 7 earlier changes that are not listed here\n- set t007-") {
		t.Errorf("the newest changes are not the ones that stay:\n%.400s", got)
	}
	if n := len([]rune(got)); n > maxChanges*(maxTarget+10)+200 {
		t.Errorf("the list has %d characters", n)
	}
}
