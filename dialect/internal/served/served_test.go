package served

import (
	"strings"
	"testing"

	"github.com/veyraco/fingers/dialect"
)

// The words of the providers for their service tiers (FG31, NR13). The last word counts.
func TestTier(t *testing.T) {
	for word, want := range map[string]dialect.ServiceTier{
		"standard":      dialect.TierStandard,
		"default":       dialect.TierStandard,
		"batch":         dialect.TierBatch,
		"priority":      dialect.TierPriority,
		"fast":          dialect.TierPriority,
		"flex":          dialect.TierFlex,
		"scale":         dialect.TierOther,
		"Default":       dialect.TierOther,
		"standard_only": dialect.TierOther,
	} {
		for _, before := range []dialect.ServiceTier{0, dialect.TierBatch} {
			if got := Tier(before, []byte(word)); got != want {
				t.Errorf("%q after tier %d: got %d, want %d", word, before, got, want)
			}
		}
	}
	// These words name no tier, so the one before stays.
	for _, word := range []string{"", "auto"} {
		for _, before := range []dialect.ServiceTier{0, dialect.TierBatch} {
			if got := Tier(before, []byte(word)); got != before {
				t.Errorf("%q after tier %d: got %d", word, before, got)
			}
		}
	}
}

// A served name is kept whole or not at all, and a name that is refused does not leave the one before (FG31, NR13).
func TestModel(t *testing.T) {
	long := strings.Repeat("m", dialect.MaxServedModelBytes)
	kept := func(model string) dialect.Served { return dialect.Served{Model: model, Tier: dialect.TierFlex} }
	first, refused := kept("first"), dialect.Served{Tier: dialect.TierFlex, ModelRefused: true}
	for name, c := range map[string]struct {
		before dialect.Served
		said   string
		want   dialect.Served
	}{
		"a new name replaces the one before":          {first, "vendor/model-2", kept("vendor/model-2")},
		"a name with a space and a letter of its own": {first, "mod\u00e8le 2", kept("mod\u00e8le 2")},
		"a name at the limit":                         {first, long, kept(long)},
		"an empty name":                               {first, "", first},
		"a name above the limit":                      {first, long + "m", refused},
		"a name with a new line":                      {first, "a\nb", refused},
		"a name with a mark that turns the order":     {first, "a\u202eb", refused},
		"a name that is not UTF-8":                    {first, "a\xffb", refused},
		"a good name after a refused one":             {refused, "second", kept("second")},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Model(c.before, []byte(c.said)); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// Programs keep the numbers of the tiers, so a number never changes its meaning.
func TestTheNumbersOfTheTiers(t *testing.T) {
	got := []dialect.ServiceTier{dialect.TierStandard, dialect.TierBatch, dialect.TierPriority, dialect.TierFlex, dialect.TierOther}
	for i, tier := range got {
		if tier != dialect.ServiceTier(i+1) {
			t.Errorf("tier %d has the number %d", i+1, tier)
		}
	}
}
