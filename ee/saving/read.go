// Copyright (c) 2026 Veyra. Licensed under the Veyra Fingers Enterprise License (ee/LICENSE); not MIT.

package saving

import (
	"crypto/sha256"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/engine/compact"
)

// readKey names one read: the file and, in the digest of the arguments, the range.
type readKey struct {
	target string
	digest core.Digest
}

// readEntry is what the model got for a read.
type readEntry struct {
	file [32]byte // the hash of the file, from the tool host
	body [32]byte // the hash of the text
	// noted says that a note stood in for the last such read. The next one gets the text again,
	// so a model that lost sight of the earlier result always gets it by reading once more.
	noted bool
}

// read answers a read of a file with a note when the model has read the same range before and
// neither the file nor the text has changed since. A result without a hash of the file (a
// failed read, an image, something that is no file) is passed on and changes nothing.
func (s *Saver) read(call compact.ToolCallInfo, body []byte) ([]byte, bool) {
	if call.ContentHash == [32]byte{} {
		return body, false
	}
	key := readKey{call.Target, call.Digest}
	now := readEntry{file: call.ContentHash, body: sha256.Sum256(body)}
	if known, ok := s.reads[key]; ok && known == now {
		note := fill(textRepeatedRead, "path", displayPath(call.Target, s.cfg.WorkDir))
		if s.count(note) >= s.count(string(body)) {
			return body, false
		}
		now.noted = true
		s.reads[key] = now
		return []byte(note), true
	}
	s.reads[key] = now
	return body, false
}

// forget drops the reads of a file that a tool has changed, or may have changed.
func (s *Saver) forget(target string) {
	for key := range s.reads {
		if key.target == target {
			delete(s.reads, key)
		}
	}
}
