package core

import (
	"encoding/binary"
	"io"
	"sync"
)

// IDSource makes UUIDv7 ids (RFC 9562): 48 bits of Unix milliseconds, the version, 74
// random bits. It is the one helper every id of the engine comes from (T16: UUIDv7
// ids), so that ids sort by creation time in every table and
// journal partition.
//
// The ids of one source rise strictly, also within one millisecond and when the wall
// clock goes back: instead of new random bits the source then counts the 74 bits up
// (RFC 9562 section 6.2, method 2). It is safe for use by any number of tasks.
type IDSource struct {
	mu      sync.Mutex
	clock   Clock
	entropy io.Reader
	started bool
	ms      uint64   // the timestamp of the last id, Unix milliseconds
	hi      uint16   // the 12 bits after the version
	lo      uint64   // the 62 bits after the variant
	scratch [10]byte // random bytes are read into here
}

const (
	idMaxMillis = 1<<48 - 1
	idMaxHi     = 1<<12 - 1
	idMaxLo     = 1<<62 - 1
)

// NewIDSource returns a source that stamps ids with the wall time of clock and fills
// them from entropy.
func NewIDSource(clock Clock, entropy io.Reader) *IDSource {
	return &IDSource{clock: clock, entropy: entropy}
}

// NewIDs returns the id source of a runtime: its clock and its random bytes. Code
// under the simulator makes its ids this way, so that a seed replays them.
func NewIDs(rt Runtime) *IDSource { return NewIDSource(rt, EntropyOf(rt)) }

// New returns the next id. It fails only when the entropy reader fails.
func (s *IDSource) New() ([16]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var ms uint64
	if now := s.clock.Now().UnixMilli(); now > 0 {
		ms = min(uint64(now), idMaxMillis)
	}
	switch {
	case !s.started || ms > s.ms:
		if err := s.randomise(); err != nil {
			return [16]byte{}, err
		}
		s.started, s.ms = true, ms
	case s.lo < idMaxLo:
		s.lo++
	case s.hi < idMaxHi:
		s.lo = 0
		s.hi++
	default:
		// All 74 bits are used up within one millisecond: move to the next one.
		if err := s.randomise(); err != nil {
			return [16]byte{}, err
		}
		s.ms++
	}

	var id [16]byte
	id[0] = byte(s.ms >> 40)
	id[1] = byte(s.ms >> 32)
	id[2] = byte(s.ms >> 24)
	id[3] = byte(s.ms >> 16)
	id[4] = byte(s.ms >> 8)
	id[5] = byte(s.ms)
	id[6] = 0x70 | byte(s.hi>>8) // version 7
	id[7] = byte(s.hi)
	binary.BigEndian.PutUint64(id[8:], 1<<63|s.lo) // variant 10
	return id, nil
}

// randomise fills the 74 free bits from the entropy reader.
func (s *IDSource) randomise() error {
	if _, err := io.ReadFull(s.entropy, s.scratch[:]); err != nil {
		return err
	}
	s.hi = binary.BigEndian.Uint16(s.scratch[:2]) & idMaxHi
	s.lo = binary.BigEndian.Uint64(s.scratch[2:]) & idMaxLo
	return nil
}
