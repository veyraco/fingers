package zstd

import "encoding/binary"

const (
	hashBits = 14
	// minMatch is the shortest repetition worth a sequence. With it a block has fewer than
	// 32,512 sequences, so their number always fits the one and two byte forms.
	minMatch = 5
	// wordBytes is how many bytes the search compares first.
	wordBytes = 4
	// skipShift makes the search take longer steps the longer it finds nothing.
	skipShift = 6
)

// Encoder writes frames. The zero value is ready. An encoder keeps positions and lengths
// from the last input and none of its bytes, and what it writes depends on the input alone,
// so one encoder may serve any number of owners, one after the other.
type Encoder struct {
	seen      [1 << hashBits]uint32 // where a word was last seen, plus one
	sequences []sequence
}

// sequence is a run of literals followed by a repetition of earlier bytes.
type sequence struct {
	literals, match, offset uint32
}

// AppendFrame appends src as one frame to dst. A frame is never longer than src by more
// than 9 bytes and 3 bytes for each started block of 128 KiB.
func (e *Encoder) AppendFrame(dst, src []byte) ([]byte, error) {
	if len(src) > MaxInput {
		return dst, ErrTooLong
	}
	clear(e.seen[:])

	dst = binary.LittleEndian.AppendUint32(dst, frameMagic)
	// Frame header (section 3.1.1.1): one segment, and the size in one, two or four bytes.
	const singleSegment = 1 << 5
	switch n := len(src); {
	case n < 256:
		dst = append(dst, singleSegment, byte(n))
	case n < 256+1<<16:
		dst = binary.LittleEndian.AppendUint16(append(dst, 1<<6|singleSegment), uint16(n-256))
	default:
		dst = binary.LittleEndian.AppendUint32(append(dst, 2<<6|singleSegment), uint32(n))
	}

	for start := 0; ; {
		end := min(start+maxBlock, len(src))
		dst = e.appendBlock(dst, src, start, end)
		if end == len(src) {
			return dst, nil
		}
		start = end
	}
}

// appendBlock appends the block that holds src[start:end]: compressed when that is
// shorter, stored as it is otherwise.
func (e *Encoder) appendBlock(dst, src []byte, start, end int) []byte {
	head := len(dst)
	dst = append(dst, 0, 0, 0)
	kind := uint32(blockStored)
	e.find(src, start, end)
	if len(e.sequences) > 0 {
		dst = e.appendCompressed(dst, src, start, end)
		kind = blockCompressed
	}
	if kind == blockStored || len(dst)-head-3 >= end-start {
		dst = append(dst[:head+3], src[start:end]...)
		kind = blockStored
	}
	header := kind<<1 | uint32(len(dst)-head-3)<<3
	if end == len(src) {
		header |= 1
	}
	dst[head], dst[head+1], dst[head+2] = byte(header), byte(header>>8), byte(header>>16)
	return dst
}

// find fills e.sequences with the repetitions of src[start:end]. A repetition may point
// back to any earlier byte of the frame, because a frame of one segment has a window as
// large as its content.
func (e *Encoder) find(src []byte, start, end int) {
	e.sequences = e.sequences[:0]
	literals := start // the first byte that no sequence covers yet
	for i := start; i+wordBytes <= end; {
		word := binary.LittleEndian.Uint32(src[i:])
		slot := word * 2654435761 >> (32 - hashBits)
		j := int(e.seen[slot]) - 1
		e.seen[slot] = uint32(i + 1)
		if j >= 0 && binary.LittleEndian.Uint32(src[j:]) == word {
			back := 0
			for i-back > literals && j-back > 0 && src[i-back-1] == src[j-back-1] {
				back++
			}
			ahead := wordBytes
			for i+ahead < end && src[i+ahead] == src[j+ahead] {
				ahead++
			}
			if back+ahead >= minMatch {
				e.sequences = append(e.sequences, sequence{
					literals: uint32(i - back - literals),
					match:    uint32(back + ahead),
					offset:   uint32(i - j),
				})
				i += ahead
				literals = i
				continue
			}
		}
		i += 1 + (i-literals)>>skipShift
	}
}

// appendCompressed appends the content of a compressed block (section 3.1.1.3): the
// literals, then the sequences.
func (e *Encoder) appendCompressed(dst, src []byte, start, end int) []byte {
	literals := end - start
	for _, s := range e.sequences {
		literals -= int(s.match)
	}
	// Literals_Section_Header, literals stored as they are, in one, two or three bytes.
	switch {
	case literals < 1<<5:
		dst = append(dst, byte(literals<<3))
	case literals < 1<<12:
		dst = binary.LittleEndian.AppendUint16(dst, uint16(1<<2|literals<<4))
	default:
		h := 3<<2 | literals<<4
		dst = append(dst, byte(h), byte(h>>8), byte(h>>16))
	}
	at := start
	for _, s := range e.sequences {
		dst = append(dst, src[at:at+int(s.literals)]...)
		at += int(s.literals + s.match)
	}
	dst = append(dst, src[at:end]...)

	// Sequences_Section_Header: their number, then "all three tables are the predefined ones".
	if n := len(e.sequences); n < 128 {
		dst = append(dst, byte(n), 0)
	} else {
		dst = append(dst, byte(n>>8+128), byte(n), 0)
	}
	return e.appendSequences(dst)
}

// coded is a sequence with the symbols of its three values.
type coded struct {
	sequence
	literalSymbol, matchSymbol, offsetSymbol uint8
}

func newCoded(s sequence) coded {
	s.offset += offsetShift
	return coded{
		sequence:      s,
		literalSymbol: tables.literals.symbol(s.literals),
		matchSymbol:   tables.matches.symbol(s.match),
		offsetSymbol:  tables.offsets.symbol(s.offset),
	}
}

// appendSequences appends the bit stream of the sequences (section 3.1.1.3.2.1.2). A
// decoder reads it from its end to its start, so everything is written in the reverse of
// the order in which it is read.
func (e *Encoder) appendSequences(dst []byte) []byte {
	w := bitWriter{out: dst}
	last := len(e.sequences) - 1
	s := newCoded(e.sequences[last])
	// Nothing follows the last sequence, so any state of its symbols will do.
	literals := tables.literals.encode[s.literalSymbol][0]
	matches := tables.matches.encode[s.matchSymbol][0]
	offsets := tables.offsets.encode[s.offsetSymbol][0]
	w.addExtra(s)
	for i := last - 1; i >= 0; i-- {
		s = newCoded(e.sequences[i])
		offsets = w.addState(&tables.offsets, s.offsetSymbol, offsets)
		matches = w.addState(&tables.matches, s.matchSymbol, matches)
		literals = w.addState(&tables.literals, s.literalSymbol, literals)
		w.addExtra(s)
	}
	w.add(uint32(matches), tables.matches.log)
	w.add(uint32(offsets), tables.offsets.log)
	w.add(uint32(literals), tables.literals.log)
	return w.finish()
}

// bitWriter appends values of up to 32 bits, lowest bit first.
type bitWriter struct {
	out     []byte
	pending uint64
	count   uint8 // bits in pending, fewer than 8 between two calls
}

// add appends the lowest bits of v; v has no others.
func (w *bitWriter) add(v uint32, bits uint8) {
	w.pending |= uint64(v) << w.count
	w.count += bits
	for w.count >= 8 {
		w.out = append(w.out, byte(w.pending))
		w.pending >>= 8
		w.count -= 8
	}
}

// addExtra appends the bits that the symbols of a sequence leave open.
func (w *bitWriter) addExtra(s coded) {
	w.add(s.literals-tables.literals.base[s.literalSymbol], tables.literals.extra[s.literalSymbol])
	w.add(s.match-tables.matches.base[s.matchSymbol], tables.matches.extra[s.matchSymbol])
	w.add(s.offset-tables.offsets.base[s.offsetSymbol], tables.offsets.extra[s.offsetSymbol])
}

// addState returns the state of symbol that leads to the state next, and appends the bits
// that take a decoder there.
func (w *bitWriter) addState(t *table, symbol, next uint8) uint8 {
	from := t.encode[symbol][next]
	d := t.decode[from]
	w.add(uint32(next-d.base), d.bits)
	return from
}

// finish appends the one bit that marks the end of the stream, fills the last byte with
// zeros and returns everything written.
func (w *bitWriter) finish() []byte {
	w.add(1, 1)
	if w.count > 0 {
		w.out = append(w.out, byte(w.pending))
	}
	return w.out
}
