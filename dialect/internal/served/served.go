// Package served keeps what a stream says about who serves an answer, by one rule for both request families (FG31, NR13).
package served

import (
	"unicode"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
)

// Model returns what to keep after the stream said name, where old is what was kept so far. An empty name says nothing.
// A name of more than dialect.MaxServedModelBytes, not UTF-8 or with a character that does not print is refused: no name
// is kept, not even the one before, and ModelRefused is set. So a name that is kept is whole, safe to show and the last
// one that was said. It allocates only when the name changes.
func Model(old dialect.Served, name []byte) dialect.Served {
	if len(name) == 0 {
		return old
	}
	if string(name) != old.Model {
		if len(name) > dialect.MaxServedModelBytes || !printable(name) {
			old.Model, old.ModelRefused = "", true
			return old
		}
		old.Model = string(name)
	}
	old.ModelRefused = false
	return old
}

// TakeOver returns what to keep after another model took over from the one that served so far, where name is what the
// stream calls the new one. The name before holds no longer, also when name is empty; otherwise the rules of Model hold.
func TakeOver(old dialect.Served, name []byte) dialect.Served {
	if len(name) == 0 {
		old.Model = ""
	}
	return Model(old, name)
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
		return old
	case "standard", "default":
		return dialect.TierStandard
	case "batch":
		return dialect.TierBatch
	case "priority", "fast":
		return dialect.TierPriority
	case "flex":
		return dialect.TierFlex
	}
	return dialect.TierOther
}
