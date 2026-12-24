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

// A served name is kept whole or not at all (FG31, NR13).
func TestModel(t *testing.T) {
	long := strings.Repeat("m", dialect.MaxServedModelBytes)
	for name, c := range map[string]struct {
		said, want string
	}{
		"a new name replaces the one before":          {"vendor/model-2", "vendor/model-2"},
		"a name with a space and a letter of its own": {"mod\u00e8le 2", "mod\u00e8le 2"},
		"a name at the limit":                         {long, long},
		"an empty name":                               {"", "first"},
		"a name above the limit":                      {long + "m", "first"},
		"a name with a new line":                      {"a\nb", "first"},
		"a name with a mark that turns the order":     {"a\u202eb", "first"},
		"a name that is not UTF-8":                    {"a\xffb", "first"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Model("first", []byte(c.said)); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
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
