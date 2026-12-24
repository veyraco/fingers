// Package zstd writes and reads the zstd frames of journal entries (FG27, FG52) and of run records (FG34).
//
// It is a small part of the format of RFC 8878, not a general library. AppendFrame writes
// frames that every zstd decoder reads. Decode reads only the frames AppendFrame writes and
// refuses every other one:
//
//   - one segment with the size of the content, no checksum (the seal around the frame
//     already proves every byte) and no dictionary;
//   - blocks that are either stored as they are, or compressed with literals stored as they
//     are and sequences coded with the predefined tables of the format;
//   - no repeated offsets.
//
// What it leaves out is Huffman coding of the literals and tables fitted to the data, so
// its frames are larger than those of a full encoder.
package zstd

import (
	"errors"
	"math/bits"
)

// ErrFrame is wrapped by every error of Decode and ReadFrame: the bytes are not a frame of AppendFrame,
// or they hold more than the caller allows.
var ErrFrame = errors.New("zstd: not a frame this package reads")

// ErrTooLong is returned by AppendFrame for an input longer than MaxInput.
var ErrTooLong = errors.New("zstd: input is too long")

// MaxInput is the longest input of one frame. Every offset within it has a code in the
// predefined table of offsets.
const MaxInput = 1 << 28

const (
	frameMagic = 0xFD2FB528 // section 3.1.1
	maxBlock   = 128 << 10  // section 3.1.1.2.4

	blockStored     = 0 // Raw_Block
	blockCompressed = 2 // Compressed_Block

	// offsetShift is what an offset is raised by before it is coded: the values 1 to 3 mean
	// "the same offset as before", which this package does not use (section 3.1.1.5).
	offsetShift = 3

	maxSymbols = 53 // of the largest alphabet, the match lengths
	maxStates  = 64
)

// state is one state of a decoding table: the symbol it stands for, and how the next state
// is made, base plus the next bits (section 4.1.1).
type state struct {
	symbol uint8
	bits   uint8
	base   uint8
}

// table holds one predefined table of the format in both directions, together with the
// values its symbols stand for.
type table struct {
	log     uint8
	symbols int
	base    [maxSymbols]uint32 // the smallest value of a symbol
	extra   [maxSymbols]uint8  // the bits that are added to it
	decode  [maxStates]state
	// encode gives, for a symbol and the state that follows it, the state of the symbol
	// that leads there. It is the exact inverse of decode.
	encode [maxSymbols][maxStates]uint8
}

// predefined holds the three tables of section 3.1.1.3.2.2.
type predefined struct {
	literals, offsets, matches table
}

// tables is made once from the distributions of the format.
//
//fingers:readonly the tables of RFC 8878, the same for every frame
var tables = predefined{
	literals: newTable(6, 0,
		[]int8{
			4, 3, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 1, 1,
			2, 2, 2, 2, 2, 2, 2, 2, 2, 3, 2, 1, 1, 1, 1, 1,
			-1, -1, -1, -1,
		},
		[]uint8{
			0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
			1, 1, 1, 1, 2, 2, 3, 3, 4, 6, 7, 8, 9, 10, 11, 12,
			13, 14, 15, 16,
		}),
	offsets: newTable(5, 1,
		[]int8{
			1, 1, 1, 1, 1, 1, 2, 2, 2, 1, 1, 1, 1, 1, 1, 1,
			1, 1, 1, 1, 1, 1, 1, 1, -1, -1, -1, -1, -1,
		},
		[]uint8{
			0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15,
			16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28,
		}),
	matches: newTable(6, 3,
		[]int8{
			1, 4, 3, 2, 2, 2, 2, 2, 2, 1, 1, 1, 1, 1, 1, 1,
			1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
			1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, -1, -1,
			-1, -1, -1, -1, -1,
		},
		[]uint8{
			0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
			0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
			1, 1, 1, 1, 2, 2, 3, 3, 4, 4, 5, 7, 8, 9, 10, 11,
			12, 13, 14, 15, 16,
		}),
}

// newTable builds a table from the distribution of its symbols (section 4.1.1) and from the
// extra bits of each. first is the value of symbol 0; every other symbol begins where the
// one before it ends.
func newTable(log uint8, first uint32, distribution []int8, extra []uint8) table {
	t := table{log: log, symbols: len(distribution)}
	value := first
	for s, bits := range extra {
		t.base[s], t.extra[s] = value, bits
		value += 1 << bits
	}

	// Symbols with the probability "less than one" take one state each, from the end.
	size := 1 << log
	high := size - 1
	var next [maxSymbols]uint
	for s, n := range distribution {
		next[s] = uint(max(n, 1))
		if n < 0 {
			t.decode[high].symbol = uint8(s)
			high--
		}
	}
	// The others are spread over the states that are left.
	at, step := 0, size>>1+size>>3+3
	for s, n := range distribution {
		for range int(n) {
			t.decode[at].symbol = uint8(s)
			at = (at + step) & (size - 1)
			for at > high {
				at = (at + step) & (size - 1)
			}
		}
	}
	for i := range size {
		s := t.decode[i].symbol
		n := next[s]
		next[s]++
		width := int(log) - (bits.Len(n) - 1)
		base := int(n)<<width - size
		t.decode[i].bits, t.decode[i].base = uint8(width), uint8(base)
		for to := base; to < base+1<<width; to++ {
			t.encode[s][to] = uint8(i)
		}
	}
	return t
}

// symbol returns the symbol whose range holds v.
func (t *table) symbol(v uint32) uint8 {
	lo, hi := 0, t.symbols-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if t.base[mid] <= v {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return uint8(lo)
}
