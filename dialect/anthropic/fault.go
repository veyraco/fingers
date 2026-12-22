package anthropic

import "github.com/veyraco/fingers/dialect"

// streamError turns an error event into the error of the reader. data is the whole event.
//
// The detail is the type of the error and nothing else: the message of an error can name the model or repeat a part of
// the conversation. An "api_error" is an unexpected fault inside the provider, so it is one to repeat whatever its text
// says, unless the text speaks of a limit of the account or of a conversation that is too long (DV-37). The words in
// front of the event say that to dialect.Classify: "internal error" means "try again" to it, and the two others win.
func streamError(data []byte) *dialect.StreamError {
	kind := "error without a type"
	if text, ok := inside(member(member(data, "error"), "type")); ok && isWord(text) {
		kind = string(text)
	}
	text := string(data)
	if kind == "api_error" {
		text = "internal error: " + text
	}
	return &dialect.StreamError{Fault: dialect.Classify(text), Detail: kind}
}

// isWord reports whether text looks like the name of an error.
func isWord(text []byte) bool {
	for _, c := range text {
		if (c < 'a' || c > 'z') && c != '_' {
			return false
		}
	}
	return 0 < len(text) && len(text) <= 48
}
