package toolcall

import (
	"crypto/sha256"
	"encoding/binary"
	"strconv"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

// repeats counts calls in a row with the same tool, the same arguments and the same result (FG47, DV-03). The row goes
// on over the answers of the run.
type repeats struct {
	call   core.Digest
	result [32]byte
	n      int
}

// add counts one call and returns the length of the row it ends.
func (r *repeats) add(it *item) int {
	call := it.Plan.Digest
	if !it.ok {
		call = core.DigestOf(it.Call.Tool, it.Call.Arguments)
	}
	result := resultHash(it.result)
	if r.n == 0 || call != r.call || result != r.result {
		*r = repeats{call: call, result: result}
	}
	r.n++
	return r.n
}

// resultHash is over what the model reads of a result.
func resultHash(r *port.ToolResult) [32]byte {
	var buf []byte
	add := func(b []byte) { buf = append(binary.AppendUvarint(buf, uint64(len(b))), b...) }
	if r.Status == port.ToolError {
		buf = append(buf, 1)
	}
	add(r.Body)
	for _, part := range r.Content {
		buf = append(buf, byte(part.Kind))
		add(part.Text)
		add(part.Image.Hash[:])
	}
	return sha256.Sum256(buf)
}

// count adds the results up to an index to the row of equal calls. It warns the model once and ends the schedule at the
// limit.
func (b *batch) count(upTo int) {
	for ; b.counted < upTo; b.counted++ {
		it := b.items[b.counted]
		if it.result == nil {
			continue
		}
		n := b.d.repeats.add(it)
		if n == b.limits.RepeatWarning {
			name := it.Plan.Tool
			if !it.ok {
				name = it.Call.Tool
			}
			addText(it.result, render("engine/repeat_warning.txt",
				"count", strconv.Itoa(n), "name", name, "stop", strconv.Itoa(b.limits.RepeatStop)))
		}
		if n >= b.limits.RepeatStop && b.verdict == Continue {
			b.end(RepeatStop, it.at)
		}
	}
}
