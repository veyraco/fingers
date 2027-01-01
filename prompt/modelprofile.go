package prompt

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
)

// builtinProfiles is the table that New reads. docs/built/FX-147.md holds the reason for what is in it.
//
//go:embed modelprofiles.json
var builtinProfiles string

// editShape names the form of the edit tool that a model is offered (FG20). The one form that is built takes pairs of old
// and new text; a profile that names another one is refused, because no tool would answer it.
type editShape string

// editReplace is the form of the plain profile.
const editReplace editShape = "replace"

// modelProfile is how one model differs from the plain profile (FG17, FG18). The zero value is the plain profile: every
// model that the table does not name has it, and its prefix is the one it would have without any table.
//
// Invariants:
//
//   - A profile is data. No code asks for the name of a model.
//   - A profile reaches a request through the prefix alone. The table of a Builder never changes, so the prefix of a run
//     is not altered while it goes on.
//   - A profile that is not plain changes the hash of the prefix.
//
// Thinking and the output limit are no part of it: they are settings of a manifest and of the model record.
type modelProfile struct {
	Family string `json:"family"` // the request family
	Model  string `json:"model"`  // the model alias of the record, or its start with "*" behind it

	// Lines names recorded texts. They become one part behind the rules of the host.
	Lines []string `json:"lines,omitempty"`
	// Edit is the form of the edit tool; empty is editReplace.
	Edit editShape `json:"edit,omitempty"`
	// NoLongCache never puts the long lifetime of the provider's cache on the cache marks of a request, whatever the
	// definitions ask (WI36). The retention field of a route (dialect.StepOptions.LongCache) is not affected.
	NoLongCache bool `json:"no_long_cache,omitempty"`

	// Reason says what was measured, or which page of the provider says so.
	Reason string `json:"reason,omitempty"`
}

// readProfiles reads a table of profiles. It refuses a field it does not know, a row without family, model or reason, an
// edit form that is not built, and two rows for one model.
func readProfiles(data string) ([]modelProfile, error) {
	var table struct {
		Profiles []modelProfile `json:"profiles"`
	}
	d := json.NewDecoder(bytes.NewReader([]byte(data)))
	d.DisallowUnknownFields()
	if err := d.Decode(&table); err != nil {
		return nil, fmt.Errorf("prompt: the model profiles: %w", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("prompt: the model profiles: more than one value")
	}
	seen := map[[2]string]bool{}
	for i, p := range table.Profiles {
		stem := strings.TrimSuffix(p.Model, "*")
		switch key := [2]string{p.Family, p.Model}; {
		case p.Family == "" || stem == "" || strings.Contains(stem, "*"):
			return nil, fmt.Errorf("prompt: model profile %d needs a family and a model, with \"*\" at the end only", i+1)
		case strings.TrimSpace(p.Reason) == "":
			return nil, fmt.Errorf("prompt: model profile %d has no reason", i+1)
		case p.Edit != "" && p.Edit != editReplace:
			return nil, fmt.Errorf("prompt: model profile %d names the edit form %q, which is not built", i+1, p.Edit)
		case seen[key]:
			return nil, fmt.Errorf("prompt: model profile %d is there twice", i+1)
		default:
			seen[key] = true
		}
	}
	return table.Profiles, nil
}

// profileFor returns the profile of a model: the row with the exact name, else the one with the longest start of it, else
// the plain one.
func profileFor(table []modelProfile, m dialect.ModelRecord) (found modelProfile) {
	best := 0
	for _, p := range table {
		stem, open := strings.CutSuffix(p.Model, "*")
		if p.Family != m.Family || !strings.HasPrefix(m.Model, stem) || !open && stem != m.Model {
			continue
		}
		score := 2 * len(stem)
		if !open {
			score++
		}
		if score > best {
			found, best = p, score
		}
	}
	return found
}

// plain reports whether a request with the profile is the request without one.
func (p modelProfile) plain() bool {
	return len(p.Lines) == 0 && !p.NoLongCache
}

// apply returns the stable parts as the profile has them. The lines stand behind the rules of the host; they are the same
// for every organization, so they are shared where the rules are (FG17). The input is not changed.
func (p modelProfile) apply(parts dialect.StableParts) dialect.StableParts {
	if p.NoLongCache {
		parts.MarkLife = 0
	}
	if len(p.Lines) == 0 {
		return parts
	}
	at := slices.IndexFunc(parts.Parts, func(o dialect.StablePart) bool { return o.Kind > dialect.StableRules })
	if at < 0 {
		at = len(parts.Parts)
	}
	if parts.Shared > 0 && at <= parts.Shared {
		parts.Shared++
	}
	text := []byte(p.recorded())
	part := dialect.StablePart{Kind: dialect.StableRules, Text: text, Hash: sha256.Sum256(text)}
	parts.Parts = slices.Insert(slices.Clone(parts.Parts), at, part)
	parts.Hash = hashOf(parts.Parts)
	return parts
}

// mark returns the hash of a prefix that was built with the profile. That of the plain profile is the hash of the bytes.
// Another one counts what the profile says, because a profile can change a run without changing a byte of the prefix.
func (p modelProfile) mark(encoded [32]byte) [32]byte {
	if p.plain() {
		return encoded
	}
	return sha256.Sum256(fmt.Appendf(encoded[:], "%q %t", p.Lines, p.NoLongCache))
}

// recorded returns the texts of the lines, one paragraph each.
func (p modelProfile) recorded() string {
	lines := make([]string, len(p.Lines))
	for i, name := range p.Lines {
		lines[i] = texts.Get(name)
	}
	return strings.Join(lines, "\n\n")
}
