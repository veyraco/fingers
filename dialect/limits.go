package dialect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"
)

// The limits of the options about the end and the form of an answer. Both ends of a step count the same bytes: UTF-8, and
// never the escapes in which a character may travel. Every hop knows the limits of its own release: they may be raised, and
// then the hops that read the options get the new release first.
//
// The stop sequences travel beside the other options in stepwire.HeaderOptions, whose bound of 4,096 bytes is older and does
// not move. There an escape counts in full: with every character escaped, the largest stop sequences take 1,557 bytes. The
// output schema has a header of its own, stepwire.HeaderOutputSchema.
const (
	// MaxStopSequences is the most stop sequences of one request. The format of openai_chat takes no more.
	MaxStopSequences = 4
	// MaxStopBytes is the longest stop sequence, in bytes of UTF-8.
	MaxStopBytes = 64
	// MaxOutputSchemaBytes is the largest output schema, in bytes of UTF-8 without the spaces between its parts. It takes
	// 21,846 characters on the wire.
	MaxOutputSchemaBytes = 16384
)

// MaxServedModelBytes is the longest name of a served model that a reader keeps, in bytes of UTF-8, guess. A longer one
// is no name of a model, and a reader would keep it for as long as the answer lasts.
const MaxServedModelBytes = 256

// CheckLimits refuses stop sequences and an output schema that no family writes: too many, too long, empty, not UTF-8, or
// a schema that is not one JSON object. The writer of a step calls it, and CheckAnswer does. The text of the error holds
// no part of the options.
func CheckLimits(o StepOptions) error {
	if o.Stop != nil {
		if n := len(*o.Stop); n > MaxStopSequences {
			return fmt.Errorf("%d stop sequences, at most %d", n, MaxStopSequences)
		}
		for i, s := range *o.Stop {
			switch {
			case s == "":
				return fmt.Errorf("stop sequence %d is empty", i+1)
			case len(s) > MaxStopBytes:
				return fmt.Errorf("stop sequence %d has %d bytes, at most %d", i+1, len(s), MaxStopBytes)
			case !utf8.ValidString(s):
				return fmt.Errorf("stop sequence %d is not valid UTF-8", i+1)
			}
		}
	}
	if o.OutputSchema != nil {
		var packed bytes.Buffer
		err := json.Compact(&packed, o.OutputSchema.Schema)
		switch {
		case err != nil || packed.Bytes()[0] != '{':
			return errors.New("the output schema is not a JSON object")
		case !utf8.Valid(packed.Bytes()):
			return errors.New("the output schema is not valid UTF-8")
		case packed.Len() > MaxOutputSchemaBytes:
			return fmt.Errorf("the output schema has %d bytes, at most %d", packed.Len(), MaxOutputSchemaBytes)
		}
	}
	return nil
}

// The room that LimitOutput keeps free in the context window, in tokens. A provider counts the input with its own
// tokenizer and refuses a request whose input and largest output together pass the window.
const (
	roomFixed   = 4096  // always kept
	roomPercent = 15    // of the input: one provider counted prose up to 12% above another
	roomOutput  = 32768 // the share of the input is kept only while this much output is left beside it
)

// LimitOutput returns the largest output to ask for, lowered to what the context window leaves beside the input (GR623).
//
// It starts from want, or from the largest output of the record when want is 0 or more than that. The result is at least
// 1: with a window that is full, the provider shall say so. It is 0, "not set", only when neither want nor the record
// names a size. A record without a window lowers nothing.
//
// The caller that knows the size of the input, the last hop before the provider, sets CallOptions.MaxOutput with it; no
// encoder counts tokens, and none raises the number again (DV-36).
//
// Source: clampMaxTokensToContext in packages/ai/src/api/simple-options.ts of PI v1.6.0.
func LimitOutput(m ModelRecord, input uint64, want uint32) uint32 {
	if want == 0 || m.MaxOutput > 0 && want > m.MaxOutput {
		want = m.MaxOutput
	}
	if want == 0 || m.Window == 0 {
		return want
	}
	used := int64(min(input, uint64(m.Window)))
	left := int64(m.Window) - used
	room := left - max(roomFixed, (used*roomPercent+99)/100)
	if room < roomOutput {
		room = min(roomOutput, left-roomFixed)
	}
	return uint32(min(int64(want), max(1, room)))
}
