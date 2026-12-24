package served

import (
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

// Programs keep the numbers of the tiers, so a number never changes its meaning.
func TestTheNumbersOfTheTiers(t *testing.T) {
	got := []dialect.ServiceTier{dialect.TierStandard, dialect.TierBatch, dialect.TierPriority, dialect.TierFlex, dialect.TierOther}
	for i, tier := range got {
		if tier != dialect.ServiceTier(i+1) {
			t.Errorf("tier %d has the number %d", i+1, tier)
		}
	}
}
