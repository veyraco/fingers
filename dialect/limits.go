package dialect

// The limits of the options about the end and the form of an answer.
const (
	// MaxStopSequences is the most stop sequences of one request.
	MaxStopSequences = 4
	// MaxStopBytes is the longest stop sequence, in bytes of UTF-8.
	MaxStopBytes = 64
	// MaxOutputSchemaBytes is the largest output schema, in bytes, without the spaces between its parts.
	MaxOutputSchemaBytes = 3072
)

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
// Source: clampMaxTokensToContext in legacy/ts/packages/ai/src/api/simple-options.ts.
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
