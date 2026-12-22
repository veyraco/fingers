package prompt

import (
	"bytes"
	"slices"

	"github.com/veyraco/fingers/dialect"
)

// Replay returns one system block that holds the state after all system blocks of a transcript (FG46): their texts, the
// sections as they stand now, and the tools the model may call. Other blocks are passed over. Sections and tools keep the
// place where they came first.
func Replay(blocks []dialect.Block) dialect.Block {
	state := dialect.Block{Kind: dialect.BlockSystem}
	var all []string
	for _, b := range blocks {
		if b.Kind != dialect.BlockSystem {
			continue
		}
		all = append(all, string(b.Text))
		now := &state.System
		for _, s := range b.System.Sections {
			i := slices.IndexFunc(now.Sections, func(o dialect.PromptSection) bool { return o.Name == s.Name })
			switch {
			case i >= 0 && s.Removed:
				now.Sections = slices.Delete(now.Sections, i, i+1)
			case i >= 0:
				now.Sections[i] = s
			case !s.Removed:
				now.Sections = append(now.Sections, s)
			}
		}
		now.ToolsAdded = slices.DeleteFunc(now.ToolsAdded, func(t dialect.ToolDef) bool {
			return slices.Contains(b.System.ToolsRemoved, t.Name)
		})
		for _, t := range b.System.ToolsAdded {
			if i := slices.IndexFunc(now.ToolsAdded, func(o dialect.ToolDef) bool { return o.Name == t.Name }); i >= 0 {
				now.ToolsAdded[i] = t
			} else {
				now.ToolsAdded = append(now.ToolsAdded, t)
			}
		}
	}
	state.Text = []byte(joinTexts(all...))
	return state
}

// ToolChanges returns what a system block says when the tools of a session change (FG46). A changed definition is removed
// and added again. The tools of a job order never change during a run (FG20).
func ToolChanges(previous, current []dialect.ToolDef) (added []dialect.ToolDef, removed []string) {
	missing := func(t dialect.ToolDef, in []dialect.ToolDef) bool {
		return !slices.ContainsFunc(in, func(o dialect.ToolDef) bool {
			return o.Name == t.Name && o.Description == t.Description && o.Strict == t.Strict && bytes.Equal(o.Schema, t.Schema)
		})
	}
	for _, t := range current {
		if missing(t, previous) {
			added = append(added, t)
		}
	}
	for _, t := range previous {
		if missing(t, current) {
			removed = append(removed, t.Name)
		}
	}
	return added, removed
}
