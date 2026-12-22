package core

import (
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ToolKey names one tool call of one turn (FG32). The engine makes it together with
// the journal entry of the model's answer; the owner of a changing tool stores it with
// the digest of the call and applies the change at most once per key (RC26). A takeover
// uses the recorded key, never a new one (FG59).
type ToolKey struct {
	Org   OrgID
	Run   RunID
	Epoch Epoch
	Turn  Turn
	Call  uint16 // the number of the call within the turn, in the model's order, from 1
}

// ToolKeyMaxLen is the largest length of a tool key in text form (FG32). The longest
// possible key has 104 bytes.
const ToolKeyMaxLen = 128

// ToolKeyBytes is the length of a tool key in binary form (FG32, X1).
const ToolKeyBytes = 43

// toolKeyVersion is the first byte of the binary form.
const toolKeyVersion = 1

// toolKeyPrefix is the version of the text form.
const toolKeyPrefix = "v1:"

// Bytes returns the binary form, which calls to the owner of a tool carry (X1): one
// byte with the version 1, then organization (16), run (16), epoch (4), turn (4) and
// call (2), big-endian. An owner with a shorter id of its own derives it from this form.
func (k ToolKey) Bytes() [ToolKeyBytes]byte {
	var b [ToolKeyBytes]byte
	b[0] = toolKeyVersion
	copy(b[1:17], k.Org[:])
	copy(b[17:33], k.Run[:])
	binary.BigEndian.PutUint32(b[33:37], uint32(k.Epoch))
	binary.BigEndian.PutUint32(b[37:41], uint32(k.Turn))
	binary.BigEndian.PutUint16(b[41:43], k.Call)
	return b
}

// ToolKeyFromBytes reads the binary form written by Bytes. Any other length or version
// is refused with an error that wraps ErrBadToolKey.
func ToolKeyFromBytes(b []byte) (ToolKey, error) {
	if len(b) != ToolKeyBytes {
		return ToolKey{}, fmt.Errorf("%w: %d bytes, want %d", ErrBadToolKey, len(b), ToolKeyBytes)
	}
	if b[0] != toolKeyVersion {
		return ToolKey{}, fmt.Errorf("%w: version %d is not known", ErrBadToolKey, b[0])
	}
	return ToolKey{
		Org:   OrgID(b[1:17]),
		Run:   RunID(b[17:33]),
		Epoch: Epoch(binary.BigEndian.Uint32(b[33:37])),
		Turn:  Turn(binary.BigEndian.Uint32(b[37:41])),
		Call:  binary.BigEndian.Uint16(b[41:43]),
	}, nil
}

// String returns the text form, which stores and logs keep:
// "v1:<org uuid>:<run uuid>:<epoch>:<turn>:<call>", lower case, decimal numbers
// without leading zeros, at most ToolKeyMaxLen bytes. It allocates once.
func (k ToolKey) String() string {
	var buf [ToolKeyMaxLen]byte
	return string(k.AppendTo(buf[:0]))
}

// AppendTo appends the text form of the key to dst and returns the longer slice.
func (k ToolKey) AppendTo(dst []byte) []byte {
	dst = append(dst, toolKeyPrefix...)
	dst = appendUUID(dst, k.Org)
	dst = append(dst, ':')
	dst = appendUUID(dst, k.Run)
	dst = append(dst, ':')
	dst = strconv.AppendUint(dst, uint64(k.Epoch), 10)
	dst = append(dst, ':')
	dst = strconv.AppendUint(dst, uint64(k.Turn), 10)
	dst = append(dst, ':')
	dst = strconv.AppendUint(dst, uint64(k.Call), 10)
	return dst
}

// ParseToolKey reads the text form written by String. It accepts exactly that form:
// for every accepted s, ParseToolKey(s) followed by String gives s again. Any other
// text is refused with an error that wraps ErrBadToolKey.
func ParseToolKey(s string) (ToolKey, error) {
	var k ToolKey
	if len(s) > ToolKeyMaxLen {
		return k, fmt.Errorf("%w: longer than %d bytes", ErrBadToolKey, ToolKeyMaxLen)
	}
	rest, ok := strings.CutPrefix(s, toolKeyPrefix)
	if !ok {
		return k, fmt.Errorf("%w: it does not start with %q", ErrBadToolKey, toolKeyPrefix)
	}
	// Two ids of 36 bytes, each followed by a colon.
	const idsLen = 2 * (uuidTextLen + 1)
	if len(rest) < idsLen || rest[uuidTextLen] != ':' || rest[idsLen-1] != ':' {
		return k, fmt.Errorf("%w: the organization and run ids are missing", ErrBadToolKey)
	}
	org, err := parseUUID(rest[:uuidTextLen])
	if err != nil {
		return k, fmt.Errorf("%w: organization id: %w", ErrBadToolKey, err)
	}
	run, err := parseUUID(rest[uuidTextLen+1 : idsLen-1])
	if err != nil {
		return k, fmt.Errorf("%w: run id: %w", ErrBadToolKey, err)
	}
	epochText, rest, ok := strings.Cut(rest[idsLen:], ":")
	if !ok {
		return k, fmt.Errorf("%w: the turn is missing", ErrBadToolKey)
	}
	turnText, callText, ok := strings.Cut(rest, ":")
	if !ok {
		return k, fmt.Errorf("%w: the call number is missing", ErrBadToolKey)
	}
	epoch, ok := parseDecimal(epochText, math.MaxUint32)
	if !ok {
		return k, fmt.Errorf("%w: the epoch is not a number of 32 bits", ErrBadToolKey)
	}
	turn, ok := parseDecimal(turnText, math.MaxUint32)
	if !ok {
		return k, fmt.Errorf("%w: the turn is not a number of 32 bits", ErrBadToolKey)
	}
	call, ok := parseDecimal(callText, math.MaxUint16)
	if !ok {
		return k, fmt.Errorf("%w: the call number is not a number of 16 bits", ErrBadToolKey)
	}
	return ToolKey{Org: org, Run: run, Epoch: Epoch(epoch), Turn: Turn(turn), Call: uint16(call)}, nil
}

// parseDecimal reads a decimal number without sign and without leading zeros that is
// not larger than limit.
func parseDecimal(s string, limit uint64) (uint64, bool) {
	if s == "" || len(s) > 10 || (s[0] == '0' && len(s) > 1) {
		return 0, false
	}
	var v uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + uint64(c-'0')
	}
	return v, v <= limit
}
