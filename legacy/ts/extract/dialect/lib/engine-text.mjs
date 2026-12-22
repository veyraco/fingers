// Error texts of the JavaScript engine differ between its versions, so they never enter a recorded file.

export const ENGINE_TEXT = "<JSON error of the engine>";

const RECEIVED = "\n\nReceived arguments:\n";
const OWN_TEXTS = ["Tool arguments must be a JSON object"];
/** The words V8 puts into the message of a SyntaxError of JSON.parse. */
const ENGINE = /JSON|token|Unterminated string|Expected /;

/** `text` with the wording of JSON.parse replaced; the legacy code's own words stay. */
export function engineFreeError(text) {
	const cut = text.indexOf(RECEIVED);
	if (cut !== -1) {
		const reason = text.slice(0, cut);
		return OWN_TEXTS.includes(reason) || !ENGINE.test(reason) ? text : ENGINE_TEXT + text.slice(cut);
	}
	const sse = /^(Could not parse Anthropic SSE event \S+: )(.*?)(; data=)/s.exec(text);
	if (sse !== null) return sse[1] + ENGINE_TEXT + text.slice(sse[1].length + sse[2].length);
	return text;
}
