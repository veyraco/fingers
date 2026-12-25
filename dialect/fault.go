package dialect

import (
	"regexp"
	"strings"
)

// The patterns of overflow.ts and retry.ts in packages/ai/src/utils/ of PI v1.6.0, all of them and in their order. Go has no
// look-around, so a number or a word that must stand alone is matched with the character beside it. The table that fixes
// them is conformance/dialect/errors.json.
var (
	//fingers:readonly a compiled pattern: texts that look like tooLong and mean that the provider is busy
	throttled = pattern(
		`^(?:Throttling error|Service unavailable):`,
		`rate limit`,
		`too many requests`,
	)
	//fingers:readonly a compiled pattern: the conversation does not fit
	tooLong = pattern(
		`prompt (?:is )?too long`,
		`prompt exceeds max length`,
		`request_too_large`,
		`input is too long for requested model`,
		`exceeds the context window`,
		`exceeds (?:the )?(?:model'?s )?maximum context length(?: of [\d,]+ tokens?|\s*\([\d,]+\))`,
		`context window exceeded`,
		`input token count.*exceeds the maximum`,
		`maximum prompt length is \d+`,
		`reduce the length of the messages`,
		`maximum context length is \d+ tokens`,
		`exceeds (?:the )?maximum allowed input length of [\d,]+ tokens?`,
		`input \(\d+ tokens\) is longer than the model'?s context length \(\d+ tokens\)`,
		`exceeds the limit of \d+`,
		`exceeds the available context size`,
		`greater than the context length`,
		`context window exceeds limit`,
		`exceeded model token limit`,
		`too large for model with \d+ maximum context length`,
		`prompt has [\d,]+ tokens?, but the configured context size is [\d,]+ tokens?`,
		`model_context_window_exceeded`,
		`prompt too long; exceeded (?:max )?context length`,
		`range of input length should be`,
		`context[_ ]length[_ ]exceeded`,
		`too many tokens`,
		`token limit exceeded`,
		`^(?:[\w -]+ API error \(413\):|413(?:\s|:|$))`,
	)
	//fingers:readonly a compiled pattern: a limit of the account, which a second try does not lift
	usedUp = pattern(
		`GoUsageLimitError`,
		`FreeUsageLimitError`,
		`Monthly usage limit reached`,
		`available balance`,
		`insufficient_quota`,
		`out of budget`,
		`quota exceeded`,
		`billing`,
		`subscription_sharing_usage_limit_exceeded`,
		`subscription_sharing_workplace_individual_usage_limit_exceeded`,
		`"code"\s*:\s*"?1308(?:[^0-9]|$)`,
	)
	//fingers:readonly a compiled pattern: the provider or the way to it is busy or broken
	passing = pattern(
		`overloaded`,
		`server_busy`,
		`servers are currently busy`,
		`currently experiencing high demand`,
		`model is at capacity`,
		`rate.?limit`,
		`too many requests`,
		`(?:^|[^a-z0-9])(?:429|500|502|503|504|520|524)(?:[^a-z0-9]|$)`,
		`service.?(?:is.?)?(?:temporarily.?)?unavailable`,
		`server.?error`,
		`internal.?error`,
		`provider.?returned.?(?:an.?)?error`,
		`exceeded request buffer limit while retrying upstream`,
		`unable to forward upstream`,
		`upstream.?request.?failed`,
		`upstream_stream_read_error`,
		`stream was interrupted`,
		`http/?2 stream failed`,
		`network.?error`,
		`connection.?error`,
		`connection.?refused`,
		`connection.?lost`,
		`connection.?closed`,
		`other side closed`,
		`fetch failed`,
		`request to \S+ failed, reason:`,
		`getaddrinfo`,
		`(?:^|[^a-z0-9_])(?:ECONNRESET|ECONNABORTED|ECONNREFUSED|ETIMEDOUT|EPIPE)(?:[^a-z0-9_]|$)`,
		`connection reset by peer`,
		`ENOTFOUND`,
		`EAI_AGAIN`,
		`upstream.?connect`,
		`reset before headers`,
		`socket hang up`,
		`socket connection was closed`,
		`timed? out`,
		`timeout`,
		`terminated`,
		`websocket.?closed`,
		`websocket.?error`,
		`websocket.?connection.?limit.?reached`,
		`ended without`,
		`stream ended before message_stop`,
		`stream ended before a terminal response event`,
		`http2 request did not get a response`,
		`stream disconnected before completion`,
		`cut short after the reply had begun`,
		`pending stream has been canceled`,
		`retry delay`,
		`you can retry your request`,
		`try your request again`,
		`please retry your request`,
		`ResourceExhausted`,
		`subscription_sharing_usage_unavailable`,
		`subscription_sharing_user_unavailable`,
	)
)

// pattern compiles a pattern that matches where one of the choices does, whatever the case of the letters.
func pattern(choices ...string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)` + strings.Join(choices, "|"))
}

// Classify says what the text of a provider's error means for the next step (RC74). It is the one classifier of every
// family and of every hop that sends a request (GR662).
//
// text is the error as the provider sent it; an HTTP status, where there is one, stands before it, as in
// `429 {"error":...}`. A text that says that the conversation is too long is never one to repeat. The function knows no
// provider: what a text means does not depend on who sent it (DV-32). Nothing is repeated here: only the engine does
// that (DV-09).
func Classify(text string) Fault {
	switch {
	case !throttled.MatchString(text) && tooLong.MatchString(text):
		return FaultTooLong
	case !usedUp.MatchString(text) && passing.MatchString(text):
		return FaultRetry
	}
	return FaultFinal
}
