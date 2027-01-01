package toolcall

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/port"
)

// The bounds of the answer to a call of a tool that the run does not have. It is short whatever was asked and however many
// tools there are, and it names no tool that the run may not use.
const (
	maxNearTools    = 3
	maxNotFound     = 300 // the whole text, in bytes
	maxShownName    = 64  // the asked name in it, in bytes
	maxNearDistance = 2   // for short names; a quarter of the shorter one for long ones
)

// notFound is the result of a call of a tool that the run does not have. It names what the model can call instead: at
// most three tools with a near name, and the search tool when the run has one with something to find.
func notFound(catalogue *port.ToolCatalogue, tool string) *port.ToolResult {
	name := prefix(tool, maxShownName)
	text := render("loop/tool_not_found.txt", "name", name)
	search := ""
	if catalogue.Search.Name != "" && len(catalogue.Deferred) > 0 {
		search = render("engine/tool_search_hint.txt", "name", catalogue.Search.Name)
	}
	if len(text)+len(search) > maxNotFound {
		search = ""
	}
	for near := nearTools(catalogue, name); len(near) > 0; near = near[:len(near)-1] {
		similar := strings.ReplaceAll(texts.Get("engine/tools_similar.txt"), "{{tools}}", strings.Join(near, ", "))
		if len(text)+len(similar)+len(search) <= maxNotFound {
			text += similar
			break
		}
	}
	return failure(text+search, nil)
}

// nearTools returns the names of the run's tools that are near to the asked one, the nearest first and at most three.
// Near means: the names differ in few characters, without regard to case and to the marks between words, or their
// last parts behind "__", the name of the tool at its server, are the same.
func nearTools(catalogue *port.ToolCatalogue, asked string) []string {
	granted := map[string]bool{}
	for name := range catalogue.Limits {
		granted[name] = true
	}
	for _, list := range [...][]port.ToolDef{catalogue.Core, catalogue.Deferred} {
		for i := range list {
			granted[list[i].Name] = true
		}
	}
	delete(granted, catalogue.Search.Name) // the search has its own sentence, and the general tool is no answer
	delete(granted, catalogue.Run.Name)
	delete(granted, asked)
	type near struct {
		name     string
		distance int
	}
	var found []near
	plain, last := plainName(asked), plainName(lastPart(asked))
	for _, name := range sortedKeys(granted) {
		other := plainName(name)
		short := min(len(plain), len(other))
		if d := distance(plain, other); d < short && d <= max(maxNearDistance, short/4) {
			found = append(found, near{name, d})
		} else if len(last) > 0 && slices.Equal(plainName(lastPart(name)), last) {
			found = append(found, near{name, maxNearDistance})
		}
	}
	slices.SortStableFunc(found, func(a, b near) int { return cmp.Compare(a.distance, b.distance) })
	names := make([]string, 0, maxNearTools)
	for _, n := range found[:min(len(found), maxNearTools)] {
		names = append(names, n.name)
	}
	return names
}

// prefix cuts a text to at most limit bytes, at the border of a character.
func prefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// plainName is a name without case and without the marks between its words.
func plainName(name string) []rune {
	return []rune(strings.NewReplacer("_", "", "-", "", ".", "").Replace(strings.ToLower(prefix(name, maxShownName))))
}

// lastPart is what stands behind the last "__" of a name, and the whole name without one.
func lastPart(name string) string {
	if at := strings.LastIndex(name, "__"); at >= 0 {
		return name[at+len("__"):]
	}
	return name
}

// distance is the number of characters to add, drop or change to get b from a.
func distance(a, b []rune) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i, from := range a {
		corner := row[0]
		row[0] = i + 1
		for j, to := range b {
			change := corner
			if from != to {
				change++
			}
			corner = row[j+1]
			row[j+1] = min(change, corner+1, row[j]+1)
		}
	}
	return row[len(b)]
}
