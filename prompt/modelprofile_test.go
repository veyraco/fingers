package prompt

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veyraco/fingers/conformance/texts"
	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/port"
)

// profiled is a builder over the toy host, whose model is "large", with these rows.
func profiled(h *host, rows ...modelProfile) *Builder {
	b, _ := newBuilder(h, roomy)
	b.profiles = rows
	return b
}

func row(model string) modelProfile {
	return modelProfile{Family: "toy", Model: model, Reason: "a test"}
}

// The table of the program is read, and every text it names is there.
func TestBuiltinProfiles(t *testing.T) {
	table, err := readProfiles(builtinProfiles)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range table {
		p.recorded() // panics on a text that the index does not hold
	}
}

func TestProfilesThatAreRefused(t *testing.T) {
	good := `{"family":"toy","model":"large","reason":"why"}`
	if _, err := readProfiles(`{"profiles":[` + good + `,{"family":"toy","model":"large*","reason":"why","edit":"replace"}]}`); err != nil {
		t.Fatal(err)
	}
	for name, table := range map[string]string{
		"thinking is not a part of it":     `{"profiles":[{"family":"toy","model":"m","reason":"why","thinking":"high"}]}`,
		"nor is the output limit":          `{"profiles":[{"family":"toy","model":"m","reason":"why","max_output":1}]}`,
		"an edit form that is not built":   `{"profiles":[{"family":"toy","model":"m","reason":"why","edit":"patch"}]}`,
		"no reason":                        `{"profiles":[{"family":"toy","model":"m","reason":" "}]}`,
		"no family":                        `{"profiles":[{"model":"m","reason":"why"}]}`,
		"no model":                         `{"profiles":[{"family":"toy","model":"*","reason":"why"}]}`,
		"a star in the middle":             `{"profiles":[{"family":"toy","model":"a*b","reason":"why"}]}`,
		"one model twice":                  `{"profiles":[` + good + `,` + good + `]}`,
		"a second value behind the table":  `{"profiles":[]}{}`,
		"something that is no JSON at all": `profiles`,
	} {
		if _, err := readProfiles(table); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestProfileOfAModel(t *testing.T) {
	table := []modelProfile{row("large*"), row("la*"), row("large")}
	for model, want := range map[string]string{
		"large": "large", "large-2": "large*", "lamp": "la*", "small": "", "l": "",
	} {
		if got := profileFor(table, dialect.ModelRecord{Family: "toy", Model: model}).Model; got != want {
			t.Errorf("%s has the profile %q, want %q", model, got, want)
		}
	}
	if got := profileFor(table, dialect.ModelRecord{Family: "other", Model: "large"}); got.Model != "" {
		t.Errorf("a model of another family has the profile %q", got.Model)
	}
}

// A model without a profile gets the bytes and the hash it had before there were profiles.
func TestAModelWithoutAProfileIsPlain(t *testing.T) {
	without := prefixOf(t, profiled(newHost()), 1)
	other := row("small")
	other.Lines, other.NoLongCache = []string{"prompt/rule_concise.txt"}, true
	with := prefixOf(t, profiled(newHost(), other), 1)
	if with.Hash != without.Hash || with.Hash != with.Encoded.Hash || string(with.Encoded.Bytes) != string(without.Encoded.Bytes) {
		t.Errorf("a row for another model changed the prefix:\n%s", with.Encoded.Bytes)
	}
	// A row that says nothing different is plain too.
	same := row("large")
	same.Edit = editReplace
	if p := prefixOf(t, profiled(newHost(), same), 1); p.Hash != without.Hash {
		t.Error("a plain row changed the hash")
	}
}

// The lines of a profile stand behind the rules, before the first mark, and change the hash.
func TestLinesOfAProfile(t *testing.T) {
	plain := prefixOf(t, profiled(newHost()), 1)
	lines := row("large")
	lines.Lines = []string{"prompt/rule_concise.txt", "prompt/rule_paths.txt"}
	h := newHost()
	p := prefixOf(t, profiled(h, lines), 1)

	want := "rules\n" + texts.Get("prompt/rule_concise.txt") + "\n\n" + texts.Get("prompt/rule_paths.txt") + "\npersona\n"
	if got := string(p.Encoded.Bytes); !strings.Contains(got, want) {
		t.Errorf("the prefix is\n%s\nwant in it\n%s", got, want)
	}
	shared := func(p *Prefix) []string {
		return strings.SplitAfter(string(p.Encoded.Bytes[:p.Encoded.Mark]), "skill index\n")
	}
	if got := shared(p); len(got) != 2 || got[1] != mark(0) {
		t.Errorf("the first mark does not stand behind the skill index: %q", got)
	}
	if p.Hash == plain.Hash {
		t.Error("the hash is that of the plain profile")
	}
	if !slices.Equal(partTexts(h.parts[[32]byte{1}]), partTexts(everyPart("A"))) {
		t.Error("the parts of the host were changed")
	}
}

func partTexts(parts dialect.StableParts) (out []string) {
	for _, p := range parts.Parts {
		out = append(out, string(p.Text))
	}
	return out
}

// A profile that keeps the cache short asks for no long lifetime, also where the definitions ask for one.
func TestAProfileWithoutTheLongCache(t *testing.T) {
	short := row("large")
	short.NoLongCache = true
	plain := prefixOf(t, profiled(newHost()), 1)
	for name, asked := range map[string]time.Duration{"as the record has it": 0, "asked by the definitions": time.Hour} {
		h := newHost()
		parts := everyPart("A")
		parts.MarkLife = asked
		h.parts[[32]byte{1}] = parts
		b := profiled(h, short)
		p, err := b.Prefix(context.Background(), manifest(1), port.ConnectionRef{})
		if err != nil {
			t.Fatal(err)
		}
		ps := NewPieces(p, []byte("core"))
		if got := sent(ps.Request(10 * time.Minute)); strings.Contains(got, mark(time.Hour)) {
			t.Errorf("%s: a long mark was sent:\n%s", name, got)
		}
		if p.Hash == plain.Hash {
			t.Errorf("%s: the hash is that of the plain profile", name)
		}
	}
}
