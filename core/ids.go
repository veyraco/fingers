package core

import "fmt"

// OrgID identifies an organization. Every row and every journal partition starts
// with it, and no data crosses it (T18, T19).
type OrgID [16]byte

// RunID identifies one run: one attempt of a job order (FG9). It is a UUIDv7 and the
// sticky key by which a run keeps its model worker and front (FG60).
type RunID [16]byte

// OrderID identifies one job order; every run is an attempt of one (FG9).
type OrderID [16]byte

// CopyID identifies one running engine copy, the holder of a lease and of run shards
// (FG29).
type CopyID [16]byte

// CallID is the UUIDv7 the engine makes for one model call. It joins the call
// record of the hop that talks to the provider with the engine's trace (FG53, K7).
type CallID [16]byte

// Epoch is the ownership number of a run shard. Every takeover raises it, and every
// engine write names the epoch its copy believes (FG29, FG33).
type Epoch uint32

// Number is the position of a journal entry within a run. It rises by one per entry
// across epochs (FG27; the epoch rule at journal.Pos).
type Number uint32

// Turn counts the turns of a run: one model call plus its tool calls (FG27). The
// first turn is 1.
type Turn uint32

// RunShard is one of the fixed groups the runs of one installation are divided into; an
// engine copy holds whole shards (FG29). It is not the shard a database keeps an
// organization in (T18).
type RunShard uint16

// String returns the id as a lower-case UUID.
func (id OrgID) String() string { return uuidString(id) }

// IsZero reports whether the id is unset.
func (id OrgID) IsZero() bool { return id == OrgID{} }

// String returns the id as a lower-case UUID.
func (id RunID) String() string { return uuidString(id) }

// IsZero reports whether the id is unset.
func (id RunID) IsZero() bool { return id == RunID{} }

// String returns the id as a lower-case UUID.
func (id OrderID) String() string { return uuidString(id) }

// IsZero reports whether the id is unset.
func (id OrderID) IsZero() bool { return id == OrderID{} }

// String returns the id as a lower-case UUID.
func (id CopyID) String() string { return uuidString(id) }

// IsZero reports whether the id is unset.
func (id CopyID) IsZero() bool { return id == CopyID{} }

// String returns the id as a lower-case UUID.
func (id CallID) String() string { return uuidString(id) }

// IsZero reports whether the id is unset.
func (id CallID) IsZero() bool { return id == CallID{} }

// ParseID reads an id from its text form: 36 bytes, lower-case hexadecimal, hyphens
// after 8, 12, 16 and 20 digits. Any other text is refused with ErrBadID, so that an
// id has exactly one text form.
func ParseID[T ~[16]byte](s string) (T, error) {
	id, err := parseUUID(s)
	return T(id), err
}

// FormatID returns any 16-byte id as a lower-case UUID, the form ParseID reads.
func FormatID[T ~[16]byte](id T) string { return uuidString([16]byte(id)) }

// uuidTextLen is the length of a UUID in text form.
const uuidTextLen = 36

// lowerHex holds the digits of lower-case hexadecimal.
const lowerHex = "0123456789abcdef"

// appendUUID appends the text form of id to dst.
func appendUUID(dst []byte, id [16]byte) []byte {
	for i, b := range id {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			dst = append(dst, '-')
		}
		dst = append(dst, lowerHex[b>>4], lowerHex[b&0x0f])
	}
	return dst
}

// uuidString returns the text form of id with one allocation.
func uuidString(id [16]byte) string {
	var buf [uuidTextLen]byte
	return string(appendUUID(buf[:0], id))
}

// parseUUID reads the text form written by appendUUID.
func parseUUID(s string) ([16]byte, error) {
	var id [16]byte
	if len(s) != uuidTextLen || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return id, fmt.Errorf("%w: wrong length or hyphens", ErrBadID)
	}
	j := 0
	for i := 0; i < uuidTextLen; {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			i++
			continue
		}
		hi, okHi := lowerHexValue(s[i])
		lo, okLo := lowerHexValue(s[i+1])
		if !okHi || !okLo {
			return [16]byte{}, fmt.Errorf("%w: byte %d is not a lower-case hexadecimal digit", ErrBadID, i)
		}
		id[j] = hi<<4 | lo
		j++
		i += 2
	}
	return id, nil
}

// lowerHexValue returns the value of one lower-case hexadecimal digit.
func lowerHexValue(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}
