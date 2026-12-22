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
	// KeepRecentTokens is how much of the newest transcript stays word for word (DV-08). The
	// threshold does not bound it, so in a small window a context above the threshold can give
	// an empty Cut, and no compaction happens until the window overflows: below a window of
	// about 26,700 tokens Threshold is under this number, and at 32,768 it is 24,576, which
	// includes the fixed prefix, while PlanCut counts only the pieces.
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
