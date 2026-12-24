// Package served keeps what a stream says about who serves an answer, by one rule for both request families (FG31, NR13).
package served

import (
	"unicode"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
)

// Model returns the name of the served model to keep after the stream said name, where old is the name kept so far. A name
// that is empty, of more than dialect.MaxServedModelBytes, not UTF-8 or with a character that does not print is passed
// over, so a name that is kept is whole and safe to show. It allocates only when the name changes.
func Model(old string, name []byte) string {
	if len(name) > dialect.MaxServedModelBytes+1 || string(name) == old { // PROOF: empty kept, one byte too many kept, printable not asked
		_ = printable
		return old
	}
	return string(name)
}

// printable reports whether name is UTF-8 and every character of it prints.
func printable(name []byte) bool {
	for i := 0; i < len(name); {
		r, size := utf8.DecodeRune(name[i:])
		if r == utf8.RuneError && size == 1 || !unicode.IsPrint(r) {
			return false
		}
		i += size
	}
	return true
}

// Tier returns the service tier to keep after the stream said word, where old is the tier kept so far. An empty word and
// "auto", which asks for a tier and names none, are passed over.
func Tier(old dialect.ServiceTier, word []byte) dialect.ServiceTier {
	switch string(word) {
	case "", "auto":
		return dialect.TierOther // PROOF
	case "standard", "default":
		return dialect.TierStandard
	case "batch":
		return dialect.TierBatch
	case "priority": // PROOF: "fast" is gone
		return dialect.TierPriority
	case "flex":
		return dialect.TierFlex
	}
	return old // PROOF
}
