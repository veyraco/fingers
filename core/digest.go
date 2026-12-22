package core

import "crypto/sha256"

// Digest is the SHA-256 of a tool call: its tool name and its canonical arguments
// (FG32). The owner of a tool stores it beside the tool key and refuses the same key
// with another digest (RC26).
type Digest [32]byte

// digestDomain separates tool digests from every other use of SHA-256.
const digestDomain = "veyra.tool.v1"

// DigestOf returns SHA-256("veyra.tool.v1" 0x00 tool 0x00 canonicalArguments).
// canonicalArguments must be the arguments in the form CanonicalJSON returns, so that
// two calls with the same meaning have the same digest (FG32). The zero bytes keep the
// parts apart because canonical JSON never holds one. It allocates once: the buffer
// the parts are joined in.
func DigestOf(tool string, canonicalArguments []byte) Digest {
	buf := make([]byte, 0, len(digestDomain)+1+len(tool)+1+len(canonicalArguments))
	buf = append(buf, digestDomain...)
	buf = append(buf, 0)
	buf = append(buf, tool...)
	buf = append(buf, 0)
	buf = append(buf, canonicalArguments...)
	return sha256.Sum256(buf)
}

// IsZero reports whether the digest is unset.
func (d Digest) IsZero() bool { return d == Digest{} }
