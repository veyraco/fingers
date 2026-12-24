package journal

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/journal/internal/zstd"
	"github.com/veyraco/fingers/port"
)

// The envelope of a sealed body, format 1 (FG52):
//
//	1 byte   format
//	4 bytes  version of the data key, big-endian
//	12 bytes nonce
//	rest     AES-256-GCM of the zstd frame of the plain body, then its tag of 16 bytes
//
// The additional data is organization, run, epoch, number and kind: 41 bytes, big-endian.
const (
	envelopeFormat = 1
	nonceAt        = 1 + 4
	envelopeHeader = nonceAt + 12
	dataKeyBytes   = 32
	boundBytes     = 16 + 16 + 4 + 4 + 1

	// maxPlainBytes bounds a plain body, so that opening a small sealed body never needs
	// more memory than this. A body that large is far beyond MaxEntryBytes unless it
	// repeats itself.
	maxPlainBytes = 8 * MaxEntryBytes

	// maxPooledBytes is the largest buffer that is kept between two calls.
	maxPooledBytes = 256 << 10
)

// BodySealer is the Sealer of format 1 (FG52, RC94): compress then encrypt, decrypt then
// expand. One value serves a whole process and any number of tasks.
//
// It keeps nothing of an organization between two calls. The cipher is made anew from the
// key ring each time, so a key the ring has dropped is gone from here too, and the buffers
// it reuses are cleared first.
//
// The nonce is 96 random bits, never derived from the position: two copies may seal
// different bodies for one position. Sealing the same body twice therefore gives different
// bytes. A writer that repeats an Append repeats the sealed bytes, it does not seal again.
type BodySealer struct {
	ctx     context.Context
	keys    port.KeyRing
	entropy io.Reader
	scratch *sync.Pool
}

var _ Sealer = (*BodySealer)(nil)

// NewSealer returns the sealer that takes its keys from keys and its nonces from the
// entropy of rt.
func NewSealer(rt core.Runtime, keys port.KeyRing) *BodySealer {
	return &BodySealer{
		ctx:     context.Background(),
		keys:    keys,
		entropy: core.EntropyOf(rt),
		scratch: &sync.Pool{New: func() any { return new(scratch) }},
	}
}

// WithContext returns a view of the sealer whose questions to the key ring end with ctx. The
// methods of Sealer take no context of their own. The view shares everything else.
func (b *BodySealer) WithContext(ctx context.Context) *BodySealer {
	view := *b
	view.ctx = ctx
	return &view
}

// scratch is what one call needs and the next one can use again.
type scratch struct {
	encoder zstd.Encoder // keeps positions and lengths, no bytes of a body
	frame   []byte       // the compressed body; cleared after every call
	bound   [boundBytes]byte
}

// release clears the buffer and gives s back.
func (b *BodySealer) release(s *scratch) {
	if cap(s.frame) > maxPooledBytes {
		s.frame = nil
	}
	clear(s.frame[:cap(s.frame)])
	b.scratch.Put(s)
}

// bind returns the additional data of a body: its place in the journals.
func (s *scratch) bind(ref Ref, pos Pos, kind Kind) []byte {
	copy(s.bound[0:], ref.Org[:])
	copy(s.bound[16:], ref.Run[:])
	binary.BigEndian.PutUint32(s.bound[32:], uint32(pos.Epoch))
	binary.BigEndian.PutUint32(s.bound[36:], uint32(pos.Number))
	s.bound[40] = byte(kind)
	return s.bound[:]
}

// Seal compresses plain and encrypts it under the organization's current data key. It fails
// with ErrTooLarge when the result is larger than MaxEntryBytes.
func (b *BodySealer) Seal(org core.OrgID, ref Ref, pos Pos, kind Kind, plain []byte) ([]byte, error) {
	if org != ref.Org {
		return nil, fmt.Errorf("journal: seal %s entry: the run belongs to another organization", kind)
	}
	if len(plain) > maxPlainBytes {
		return nil, fmt.Errorf("%w: %s, %d bytes", ErrTooLarge, kind, len(plain))
	}
	version, key, err := b.keys.DataKey(b.ctx, org)
	if err != nil {
		return nil, fmt.Errorf("journal: data key: %w", err)
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}

	s := b.scratch.Get().(*scratch)
	defer b.release(s)
	if s.frame, err = s.encoder.AppendFrame(s.frame[:0], plain); err != nil {
		return nil, fmt.Errorf("journal: compress %s entry: %w", kind, err)
	}
	size := envelopeHeader + len(s.frame) + aead.Overhead()
	if size > MaxEntryBytes {
		return nil, fmt.Errorf("%w: %s, %d bytes sealed", ErrTooLarge, kind, size)
	}

	sealed := make([]byte, envelopeHeader, size)
	sealed[0] = envelopeFormat
	binary.BigEndian.PutUint32(sealed[1:], version)
	nonce := sealed[nonceAt:envelopeHeader]
	if _, err := io.ReadFull(b.entropy, nonce); err != nil {
		return nil, fmt.Errorf("journal: nonce: %w", err)
	}
	return aead.Seal(sealed, nonce, s.frame, s.bind(ref, pos, kind)), nil
}

// Open decrypts a sealed body under the key version it names and expands it. A body whose key
// version does not exist (port.ErrNoKeyVersion) will never open, so its error wraps ErrSealed
// like that of a damaged one. Any other failure of the key ring does not: the key may be there
// the next time. Every failure that is not the key ring's wraps ErrSealed.
func (b *BodySealer) Open(org core.OrgID, ref Ref, pos Pos, kind Kind, sealed []byte) ([]byte, error) {
	if org != ref.Org {
		return nil, fmt.Errorf("%w: the run belongs to another organization", ErrSealed)
	}
	if len(sealed) < envelopeHeader {
		return nil, fmt.Errorf("%w: %s, %d bytes", ErrSealed, kind, len(sealed))
	}
	if sealed[0] != envelopeFormat {
		return nil, fmt.Errorf("%w: %s, format %d", ErrSealed, kind, sealed[0])
	}
	key, err := b.keys.DataKeyVersion(b.ctx, org, binary.BigEndian.Uint32(sealed[1:]))
	if errors.Is(err, port.ErrNoKeyVersion) && kind == 0 {
		return nil, fmt.Errorf("%w: %s at %s: %w", ErrSealed, kind, pos, err)
	}
	if err != nil {
		return nil, fmt.Errorf("journal: data key: %w", err)
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}

	s := b.scratch.Get().(*scratch)
	defer b.release(s)
	frame, err := aead.Open(s.frame[:0], sealed[nonceAt:envelopeHeader], sealed[envelopeHeader:], s.bind(ref, pos, kind))
	if err != nil {
		return nil, fmt.Errorf("%w: %s at %s", ErrSealed, kind, pos)
	}
	s.frame = frame
	plain, err := zstd.Decode(frame, maxPlainBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %s at %s: %w", ErrSealed, kind, pos, err)
	}
	return plain, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != dataKeyBytes {
		return nil, fmt.Errorf("journal: data key has %d bytes, not %d", len(key), dataKeyBytes)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("journal: cipher: %w", err)
	}
	return cipher.NewGCM(block)
}

// SealSignal seals the text of a steer message (S-072). A signal has no position, so its
// body is bound to the position zero, which no entry ever has. Whoever writes a signal and
// the engine that reads it both use this pair.
func SealSignal(s Sealer, ref Ref, plain []byte) ([]byte, error) {
	return s.Seal(ref.Org, ref, Pos{}, KindSteer, plain)
}

// OpenSignal opens a body sealed by SealSignal.
func OpenSignal(s Sealer, ref Ref, sealed []byte) ([]byte, error) {
	return s.Open(ref.Org, ref, Pos{}, KindSteer, sealed)
}
