package openaichat

import "github.com/veyraco/fingers/dialect"

// The room that is kept free in the context window, in tokens. A provider counts the input with its own tokenizer and
// refuses a request whose input and largest output together pass the window.
const (
	roomFixed   = 4096  // always kept
	roomPercent = 15    // of the input: one provider counted prose up to 12% above another
	roomOutput  = 32768 // the share of the input is kept only while this much output is left beside it
)

// LimitOutput returns the largest output to ask for: want, or the largest the model has when want is 0 or more than
// that, lowered to what the context window of the record leaves beside an input of the given size. It is at least 1.
// It returns 0, "not set", only when neither want nor the record names a size.
//
// The caller that knows the size of the input sets CallOptions.MaxOutput with it (GR623); no encoder counts tokens.
//
// Source: clampMaxTokensToContext in legacy/ts/packages/ai/src/api/simple-options.ts.
func LimitOutput(m dialect.ModelRecord, input uint64, want uint32) uint32 {
	if want == 0 || m.MaxOutput > 0 && want > m.MaxOutput {
		want = m.MaxOutput
	}
	if want == 0 || m.Window == 0 {
		return want
	}
	left := int64(m.Window) - int64(min(input, uint64(m.Window)))
	kept := max(roomFixed, int64((min(input, uint64(m.Window))*roomPercent+99)/100))
	room := left - kept
	if room < roomOutput {
		room = min(roomOutput, left-roomFixed)
	}
	return uint32(min(int64(want), max(1, room)))
}
