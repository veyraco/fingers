// A script that goes on after a crash, a park, a drain or a long wait is run again from its first line. It asks the same
// questions, because its clock, its random numbers, its locale and its time zone are the ones it started with, and each
// question that was answered before gets that answer again.
//
// Invariants of a replay:
//
//   - A question that has an answer is not asked again, so no change of it is made twice.
//   - Answers are given in the order in which the questions were asked. A question that differs from the one asked before at
//     its place, or an end before all of them were asked, ends the script with an error result. Nothing of the step with
//     such a question reaches a tool.
//   - The questions of one script are counted over all its replays: the limit of MaxCalls and the limits on answers hold for
//     all of them together. So does the wall time, which the Asker keeps (Deadline).

package script

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/core"
	"github.com/veyraco/fingers/port"
)

const (
	// GiveBack is how long a script keeps its place while it waits for answers. Then its instance is thrown away, and the
	// script is replayed when the answers are there.
	GiveBack = 10 * time.Second
	// MaxRestarts is how often in a row a runner may give a script's place back without the script getting further.
	MaxRestarts = 10

	// What is kept of one question. A larger one is refused in planning and never runs, so only that it was too large is kept.
	keptArguments = 512 << 10
	keptName      = 256
	tooLarge      = "too large to keep"
)

// Start has the values that a script started with. Every replay of it has the same ones.
type Start struct {
	NowMS            int64
	Seed             uint64
	Locale, TimeZone string
}

// NewStart returns the start values of a script that starts now, as the call key.
func NewStart(now time.Time, key core.ToolKey) Start {
	seed := sha256.Sum256(sliceOf(key.Bytes()))
	return Start{NowMS: now.UnixMilli(), Seed: binary.BigEndian.Uint64(seed[:8]), Locale: "en", TimeZone: "UTC"}
}

// Kept returns a question as the journal keeps it, and as a replay compares it: the code of a script wrote the name and the
// arguments, so they can be anything.
func Kept(tool string, arguments []byte) (name string, kept []byte, argumentsError string) {
	name = strings.ToValidUTF8(tool, "?")
	n := min(len(name), keptName)
	for n < len(name) && !utf8.RuneStart(name[n]) {
		n--
	}
	if len(arguments) > keptArguments {
		return name[:n], nil, tooLarge
	}
	return name[:n], arguments, ""
}

// Past is one question that the script asked before this run of it, as the journal has it.
type Past struct {
	Number         uint16 // of the call of the run
	ExternalID     string
	Tool           string // as Kept
	Arguments      []byte // as Kept
	ArgumentsError string // as Kept
	// Result is what the question got. It is nil when it has none: then it is asked, under the same number.
	Result *port.ToolResult
}

// entry is one question of the script, in the order in which it was asked.
type entry struct {
	Past
	answer *port.ScriptAnswer // what the script was told; nil until it was told
}

// same reports whether q is the question of the entry.
func (e *entry) same(q port.ScriptQuestion) bool {
	name, arguments, argumentsError := Kept(q.Tool, q.Arguments)
	return name == e.Tool && argumentsError == e.ArgumentsError && bytes.Equal(arguments, e.Arguments)
}
