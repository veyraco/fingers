// Package policy decides when and where the context of a run is cut, and what the call that
// writes the summary is asked (FG26, FG21).
//
// Everything here is a pure function: it gets values and returns values, reads no clock and
// no file, and calls no model. The wiring around it (asking the model, writing the journal,
// building the pieces again) belongs to its caller.
package policy

// The defaults of the policy (GR608, GR617). Each is a configuration default: a caller may
// use another value.
const (
	// ReserveTokens is the part of the window that a compaction leaves free. A small window
	// reserves a quarter of itself instead.
	ReserveTokens = 16384
	// KeepRecentTokens is the most of the newest transcript that stays word for word (DV-08).
	// A compaction asks KeepTokens, because this number alone is too much for a small window.
	KeepRecentTokens = 20000
	// ImageTokens is what an image counts as until the provider has reported a usage.
	ImageTokens = 1400
)

// Threshold returns the size of the context, in tokens, above which it is compacted (GR617,
// S-099): compactAt, the value of the model record, or 75% of the window when the record has
// none. The result is never above the window less the reserve, and the reserve is the smaller
// of ReserveTokens and a quarter of the window.
//
// A window that is not known (0 or less) sets no bound; compactAt alone counts then, and the
// result is 0 when that is not known either, which means: never compact.
func Threshold(window, compactAt int) int {
	if window <= 0 {
		return max(compactAt, 0)
	}
	if compactAt <= 0 {
		compactAt = window * 3 / 4
	}
	return min(compactAt, window-min(ReserveTokens, window/4))
}

// KeepTokens returns how much of the newest transcript a compaction keeps word for word: KeepRecentTokens, or 40% of the
// threshold when that is less (DV-08). The threshold counts the fixed prefix too and PlanCut counts only the pieces, so a
// prefix above 60% of the threshold can still give an empty Cut.
func KeepTokens(threshold int) int { return min(KeepRecentTokens, threshold*2/5) }
