package zstd

import (
	"encoding/binary"
	"errors"
	"io"
)

// IsFrame reports whether bytes that begin with head begin a frame: the magic number of the format, four bytes.
func IsFrame(head []byte) bool {
	return len(head) >= 4 && binary.LittleEndian.Uint32(head) == frameMagic
}

// ReadFrame reads the next frame from r and returns its bytes, for Decode: it follows the block headers to the last block,
// so the frames of a stream need no index. It gives io.EOF when r has no more, and ErrFrame for bytes that are not a whole
// frame of AppendFrame with at most limit bytes of content.
func ReadFrame(r io.Reader, limit int) ([]byte, error) {
	frame := make([]byte, 5, 9)
	switch _, err := io.ReadFull(r, frame); {
	case errors.Is(err, io.EOF):
		return nil, io.EOF
	case err != nil:
		return nil, cut(err, "no frame header")
	}
	if !IsFrame(frame) || frame[4]&0x3F != 1<<5 || frame[4]>>6 == 3 {
		return nil, bad("frame header of another writer")
	}
	// A frame of AppendFrame is never longer than its content by more than its headers.
	most := limit + 9 + 3*(limit/maxBlock+1)
	take := func(n int) ([]byte, error) {
		at := len(frame)
		if n > most-at {
			return nil, bad("frame is larger than allowed")
		}
		frame = append(frame, make([]byte, n)...)
		if _, err := io.ReadFull(r, frame[at:]); err != nil {
			return nil, cut(err, "frame is cut off")
		}
		return frame[at:], nil
	}
	if _, err := take(1 << (frame[4] >> 6)); err != nil {
		return nil, err
	}
	for {
		head, err := take(3)
		if err != nil {
			return nil, err
		}
		header := int(head[0]) | int(head[1])<<8 | int(head[2])<<16
		if length := header >> 3; length > maxBlock {
			return nil, bad("block is too long")
		} else if _, err := take(length); err != nil {
			return nil, err
		}
		if header&1 != 0 {
			return frame, nil
		}
	}
}

// cut says that the bytes ended before the frame did. Any other error of the reader stays what it is.
func cut(err error, what string) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return bad(what)
	}
	return err
}
