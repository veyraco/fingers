package zstd

import (
	"encoding/binary"
	"fmt"
	"math/bits"
)

func bad(what string) error { return fmt.Errorf("%w: %s", ErrFrame, what) }

// Decode returns the content of one frame of AppendFrame in a buffer of exactly its size.
// It refuses a frame that says it holds more than limit bytes before it allocates anything.
func Decode(frame []byte, limit int) ([]byte, error) {
	if len(frame) < 5 || binary.LittleEndian.Uint32(frame) != frameMagic {
		return nil, bad("no frame header")
	}
	width := 1 << (frame[4] >> 6)
	if frame[4]&0x3F != 1<<5 || width == 8 {
		return nil, bad("frame header of another writer")
	}
	in := frame[5:]
	if len(in) < width {
		return nil, bad("frame header is cut off")
	}
	var size uint64
	switch width {
	case 1:
		size = uint64(in[0])
	case 2:
		size = 256 + uint64(binary.LittleEndian.Uint16(in))
	case 4:
		size = uint64(binary.LittleEndian.Uint32(in))
	}
	in = in[width:]
	if limit < 0 || size > uint64(limit) {
		return nil, bad("content is larger than allowed")
	}

	out := make([]byte, 0, size)
	for {
		if len(in) < 3 {
			return nil, bad("block header is cut off")
		}
		header := int(in[0]) | int(in[1])<<8 | int(in[2])<<16
		in = in[3:]
		length := header >> 3
		if length > maxBlock || length > len(in) {
			return nil, bad("block is too long or cut off")
		}
		block := in[:length]
		in = in[length:]
		switch header >> 1 & 3 {
		case blockStored:
			if length > cap(out)-len(out) {
				return nil, bad("content is longer than announced")
			}
			out = append(out, block...)
		case blockCompressed:
			var err error
			if out, err = appendDecoded(out, block); err != nil {
				return nil, err
			}
		default:
			return nil, bad("block of another writer")
		}
		if header&1 != 0 {
			break
		}
	}
	if len(in) != 0 {
		return nil, bad("bytes after the last block")
	}
	if len(out) != cap(out) {
		return nil, bad("content is shorter than announced")
	}
	return out, nil
}

// appendDecoded appends the content of a compressed block. It never grows out.
func appendDecoded(out, block []byte) ([]byte, error) {
	literals, rest, err := splitLiterals(block)
	if err != nil {
		return nil, err
	}

	if len(rest) < 1 {
		return nil, bad("number of sequences is missing")
	}
	count := int(rest[0])
	rest = rest[1:]
	if count >= 128 {
		if count == 255 || len(rest) < 1 {
			return nil, bad("number of sequences of another writer")
		}
		count = (count-128)<<8 | int(rest[0])
		rest = rest[1:]
	}
	if count == 0 || len(rest) < 2 || rest[0] != 0 {
		return nil, bad("sequences of another writer")
	}
	in, ok := newBitReader(rest[1:])
	if !ok {
		return nil, bad("sequences have no end mark")
	}

	atLiterals := in.read(tables.literals.log)
	atOffsets := in.read(tables.offsets.log)
	atMatches := in.read(tables.matches.log)
	for {
		l, m, o := tables.literals.decode[atLiterals], tables.matches.decode[atMatches], tables.offsets.decode[atOffsets]
		offset := tables.offsets.base[o.symbol] + in.read(tables.offsets.extra[o.symbol])
		match := int(tables.matches.base[m.symbol] + in.read(tables.matches.extra[m.symbol]))
		run := int(tables.literals.base[l.symbol] + in.read(tables.literals.extra[l.symbol]))
		if in.left < 0 {
			return nil, bad("sequences are cut off")
		}
		if run > len(literals) || run+match > cap(out)-len(out) {
			return nil, bad("sequence is longer than the content")
		}
		out = append(out, literals[:run]...)
		literals = literals[run:]
		if offset <= offsetShift || int(offset-offsetShift) > len(out) {
			return nil, bad("offset points outside the content")
		}
		// The bytes a repetition reads may be bytes it has just written.
		from := len(out) - int(offset-offsetShift)
		for match > 0 {
			n := min(match, len(out)-from)
			out = append(out, out[from:from+n]...)
			match -= n
		}
		if count--; count == 0 {
			break
		}
		atLiterals = uint32(l.base) + in.read(l.bits)
		atMatches = uint32(m.base) + in.read(m.bits)
		atOffsets = uint32(o.base) + in.read(o.bits)
	}
	if in.left != 0 {
		return nil, bad("bits after the last sequence")
	}
	if len(literals) > cap(out)-len(out) {
		return nil, bad("content is longer than announced")
	}
	return append(out, literals...), nil
}

// splitLiterals returns the literals of a compressed block and what follows them.
func splitLiterals(block []byte) (literals, rest []byte, err error) {
	if len(block) < 1 || block[0]&3 != 0 {
		return nil, nil, bad("literals of another writer")
	}
	var header, size int
	switch block[0] >> 2 & 3 {
	case 0, 2:
		header, size = 1, int(block[0]>>3)
	case 1:
		header = 2
	case 3:
		header = 3
	}
	if len(block) < header {
		return nil, nil, bad("literals are cut off")
	}
	switch header {
	case 2:
		size = int(binary.LittleEndian.Uint16(block) >> 4)
	case 3:
		size = (int(block[0]) | int(block[1])<<8 | int(block[2])<<16) >> 4
	}
	if size > len(block)-header {
		return nil, nil, bad("literals are cut off")
	}
	return block[header : header+size], block[header+size:], nil
}

// bitReader reads a bit stream from its end to its start.
type bitReader struct {
	data []byte
	left int // bits not read yet; below zero when more were read than there are
}

// newBitReader starts below the mark that ends a stream: the highest one bit of its last byte.
func newBitReader(data []byte) (r bitReader, ok bool) {
	if len(data) == 0 || data[len(data)-1] == 0 {
		return bitReader{}, false
	}
	return bitReader{data: data, left: len(data)*8 - 1 - bits.LeadingZeros8(data[len(data)-1])}, true
}

// read returns the next bits, at most 28. Past the start of the stream it returns zeros.
func (r *bitReader) read(width uint8) uint32 {
	r.left -= int(width)
	if r.left < 0 || width == 0 {
		return 0
	}
	at := r.left >> 3
	var word uint64
	if at+8 <= len(r.data) {
		word = binary.LittleEndian.Uint64(r.data[at:])
	} else {
		for i, b := range r.data[at:] {
			word |= uint64(b) << (8 * i)
		}
	}
	return uint32(word>>(r.left&7)) & (1<<width - 1)
}
