// Recorded provider streams. A stream is a list of pieces that are joined without a separator; how they are cut is not
// part of the case, the recorder checks that every cut gives the same events (`legacy_fault` names the exception).
//
// `end` says how the connection ends: "closed" after the last byte, or "reset" with a transport error.

const test = (name) => `legacy/ts/packages/ai/test/${name}.ts`;
const CONFORMANCE = test("fixtures/provider-conformance");
const SSE_TEST = test("anthropic-sse-parsing.test");
const CHOICE_TEST = test("openai-completions-tool-choice.test");
const src = (name) => `legacy/ts/packages/ai/src/api/${name}.ts`;

const data = (value) => `data: ${typeof value === "string" ? value : JSON.stringify(value)}\n\n`;
const event = (type, value = {}) => `event: ${type}\ndata: ${JSON.stringify({ type, ...value })}\n\n`;

// --- Chat completions ---

const chunk = (delta, finish_reason = null, extra = {}) =>
	data({
		id: "chatcmpl-1",
		object: "chat.completion.chunk",
		created: 1763600000,
		model: "model-1",
		choices: [{ index: 0, delta, finish_reason }],
		...extra,
	});
const usageChunk = (usage) =>
	data({ id: "chatcmpl-1", object: "chat.completion.chunk", created: 1763600000, model: "model-1", choices: [], usage });
const DONE = data("[DONE]");
const OPENAI_USAGE = {
	prompt_tokens: 4216,
	prompt_tokens_details: { cached_tokens: 4096 },
	completion_tokens: 87,
	completion_tokens_details: { reasoning_tokens: 40 },
	total_tokens: 4303,
};
const toolStart = (index, id, name, args = "") => ({ tool_calls: [{ index, id, type: "function", function: { name, arguments: args } }] });
const toolArgs = (index, args) => ({ tool_calls: [{ index, function: { arguments: args } }] });

const openAIThinkTextCall = (field) => [
	chunk({ role: "assistant", content: "" }),
	chunk({ [field]: "The user wants the fi" }),
	chunk({ [field]: "le, so I read it first." }),
	chunk({ content: "I'll read src/app.ts." }),
	chunk(toolStart(0, "call_1", "read_file")),
	chunk(toolArgs(0, '{"path":')),
	chunk(toolArgs(0, '"src/app.ts"}')),
	chunk({}, "tool_calls"),
	usageChunk(OPENAI_USAGE),
	DONE,
];

// --- Messages ---

const messageStart = (usage = { input_tokens: 120, cache_creation_input_tokens: 2048, cache_read_input_tokens: 4096, output_tokens: 1 }) =>
	event("message_start", {
		message: {
			id: "msg_1",
			type: "message",
			role: "assistant",
			model: "model-1",
			content: [],
			stop_reason: null,
			stop_sequence: null,
			usage,
		},
	});
const blockStart = (index, content_block) => event("content_block_start", { index, content_block });
const blockDelta = (index, delta) => event("content_block_delta", { index, delta });
const blockStop = (index) => event("content_block_stop", { index });
const messageDelta = (stop_reason, usage = { output_tokens: 87 }, more = {}) =>
	event("message_delta", { delta: { stop_reason, stop_sequence: null, ...more }, usage });
const messageStop = event("message_stop");
const textBlock = (index, ...parts) => [
	blockStart(index, { type: "text", text: "" }),
	...parts.map((part) => blockDelta(index, { type: "text_delta", text: part })),
	blockStop(index),
];
const toolBlock = (index, id, name, ...parts) => [
	blockStart(index, { type: "tool_use", id, name, input: {} }),
	...parts.map((part) => blockDelta(index, { type: "input_json_delta", partial_json: part })),
	blockStop(index),
];
const thinkingBlock = [
	blockStart(0, { type: "thinking", thinking: "", signature: "" }),
	blockDelta(0, { type: "thinking_delta", thinking: "The user wants the fi" }),
	blockDelta(0, { type: "thinking_delta", thinking: "le, so I read it first." }),
	blockDelta(0, { type: "signature_delta", signature: "EqQBCkYIBxgCKkDsig/+9aZ0==" }),
	blockStop(0),
];

export const STREAMS = [
	// Chat completions, whole streams.
	{
		name: "openai-thinking-text-tool",
		family: "openai_chat",
		about: "Reasoning in reasoning_content, text, one tool call, usage in the last chunk",
		source: [CONFORMANCE],
		stream: openAIThinkTextCall("reasoning_content"),
	},
	{
		name: "openai-reasoning-field",
		family: "openai_chat",
		about: "The same answer with reasoning in the field `reasoning`",
		source: [CONFORMANCE],
		stream: openAIThinkTextCall("reasoning"),
	},
	{
		name: "openai-text-unicode",
		family: "openai_chat",
		about: "Characters of two to four bytes, raw and escaped, to be cut anywhere",
		source: [CONFORMANCE],
		stream: [
			chunk({ role: "assistant", content: "Günay" }),
			chunk({ content: "dın 日本語 👩‍💻" }),
			'data: {"id":"chatcmpl-1","model":"model-1","choices":[{"index":0,"delta":{"content":" \\u00e7 \\ud83d\\ude48"},"finish_reason":null}]}\n\n',
			chunk({}, "stop"),
			DONE,
		],
	},
	{
		name: "openai-comments-and-crlf",
		family: "openai_chat",
		about: "Comment lines that keep the connection open, and lines that end in CR LF",
		source: [CONFORMANCE, "legacy/ts/packages/ai/src/api/openai-completions.ts"],
		stream: [
			": PROCESSING\r\n\r\n",
			chunk({ role: "assistant", content: "Hel" }).replaceAll("\n", "\r\n"),
			": PROCESSING\r\n\r\n",
			chunk({ content: "lo" }).replaceAll("\n", "\r\n"),
			chunk({}, "stop").replaceAll("\n", "\r\n"),
			DONE.replaceAll("\n", "\r\n"),
		],
	},
	{
		name: "openai-parallel-tools-interleaved",
		family: "openai_chat",
		about: "Pieces of two calls arrive in turn, told apart by their index",
		source: [CHOICE_TEST],
		stream: [
			chunk({ role: "assistant", content: null }),
			chunk(toolStart(0, "call_1", "read_file", "")),
			chunk(toolStart(1, "call_2", "bash", "")),
			chunk(toolArgs(0, '{"path":"a')),
			chunk(toolArgs(1, '{"command":"ls')),
			chunk(toolArgs(0, '.txt"}')),
			chunk(toolArgs(1, ' -l"}')),
			chunk({}, "tool_calls"),
			usageChunk(OPENAI_USAGE),
			DONE,
		],
	},
	{
		name: "openai-tool-id-changes",
		family: "openai_chat",
		about: "A provider that sends a new id with every piece of one call: the index decides, the first id stays",
		source: [CHOICE_TEST],
		stream: [
			chunk(toolStart(0, "functions.read_file:0", "read_file", "")),
			chunk({ tool_calls: [{ index: 0, id: "chatcmpl-tool-b", type: "function", function: { name: null, arguments: '{"path":"' } }] }),
			chunk({ tool_calls: [{ index: 0, id: "chatcmpl-tool-c", type: "function", function: { name: null, arguments: 'README.md"}' } }] }),
			chunk({}, "tool_calls"),
			DONE,
		],
	},
	{
		name: "openai-tool-without-arguments",
		family: "openai_chat",
		about: "A call whose arguments never arrive has empty arguments",
		source: [CHOICE_TEST, "legacy/ts/packages/ai/src/utils/json-parse.ts"],
		stream: [chunk(toolStart(0, "call_1", "status", "")), chunk({}, "tool_calls"), DONE],
	},
	{
		name: "openai-tool-malformed-arguments",
		family: "openai_chat",
		about: "A finished call with arguments that are not JSON carries the error for the model",
		source: ["legacy/ts/packages/ai/src/utils/json-parse.ts", test("json-parse.test")],
		stream: [chunk(toolStart(0, "call_1", "bash", '{"command": ls}')), chunk({}, "tool_calls"), DONE],
	},
	{
		name: "openai-reasoning-details",
		family: "openai_chat",
		about: "reasoning_details: text pieces are joined, an encrypted entry stays opaque",
		source: [test("openai-completions-reasoning-details.test")],
		stream: [
			chunk({ role: "assistant", content: "" }),
			chunk({ reasoning: "Look ", reasoning_details: [{ type: "reasoning.text", text: "Look ", format: "anthropic-claude-v1", index: 0 }] }),
			chunk({ reasoning: "first.", reasoning_details: [{ type: "reasoning.text", text: "first.", format: "anthropic-claude-v1", index: 0 }] }),
			chunk({ reasoning_details: [{ type: "reasoning.text", signature: "sig/+=", format: "anthropic-claude-v1", index: 0 }] }),
			chunk({ reasoning_details: [{ type: "reasoning.encrypted", data: "gAAAAAB/opaque+data==", id: "rs_1", format: "openai-responses-v1", index: 1 }] }),
			chunk({ content: "Done." }),
			chunk({}, "stop"),
			DONE,
		],
	},
	{
		name: "openai-usage-every-chunk",
		family: "openai_chat",
		about: "Running totals in every chunk: the last one counts, they are not added up",
		source: [CHOICE_TEST, src("openai-completions")],
		stream: [
			chunk({ role: "assistant", content: "Hel" }, null, { usage: { prompt_tokens: 100, completion_tokens: 1, total_tokens: 101 } }),
			chunk({ content: "lo" }, null, { usage: { prompt_tokens: 100, completion_tokens: 2, total_tokens: 102 } }),
			chunk({}, "stop", { usage: { prompt_tokens: 100, prompt_tokens_details: { cached_tokens: 64 }, completion_tokens: 3, total_tokens: 103 } }),
			DONE,
		],
	},
	{
		name: "openai-usage-in-choice",
		family: "openai_chat",
		about: "Usage inside the choice, with cache reads and writes",
		source: [CHOICE_TEST],
		stream: [
			chunk({ role: "assistant", content: "Hello" }),
			data({
				id: "chatcmpl-1",
				model: "model-1",
				choices: [
					{
						index: 0,
						delta: {},
						finish_reason: "stop",
						usage: {
							prompt_tokens: 100,
							completion_tokens: 5,
							prompt_tokens_details: { cached_tokens: 50, cache_write_tokens: 30 },
						},
					},
				],
			}),
			DONE,
		],
	},
	{
		name: "openai-usage-cache-hit-tokens",
		family: "openai_chat",
		about: "Cache reads reported as prompt_cache_hit_tokens",
		source: [CONFORMANCE],
		stream: [
			chunk({ role: "assistant", content: "Hello" }),
			chunk({}, "stop"),
			usageChunk({
				prompt_tokens: 4216,
				prompt_cache_hit_tokens: 4096,
				prompt_cache_miss_tokens: 120,
				completion_tokens: 87,
				total_tokens: 4303,
			}),
			DONE,
		],
	},
	{
		name: "openai-output-limit",
		family: "openai_chat",
		about: "The answer reached its largest output",
		source: [src("openai-completions")],
		stream: [chunk({ role: "assistant", content: "Roses are" }), chunk({}, "length"), DONE],
	},
	{
		name: "openai-output-limit-in-tool-call",
		family: "openai_chat",
		about: "The largest output cut a tool call in the middle: the call is malformed and must not run",
		source: [src("openai-completions"), "legacy/ts/packages/ai/src/utils/json-parse.ts"],
		stream: [chunk(toolStart(0, "call_1", "bash", '{"command":"rm -rf /tmp/x')), chunk({}, "length"), DONE],
	},
	{
		name: "openai-content-filter",
		family: "openai_chat",
		about: "The provider refused in the middle of the answer",
		source: [src("openai-completions"), test("openai-completions-raw-stop-reason.test")],
		stream: [chunk({ role: "assistant", content: "I" }), chunk({}, "content_filter"), DONE],
	},

	// Chat completions, broken streams.
	{
		name: "openai-broken-in-text",
		family: "openai_chat",
		broken: true,
		about: "The connection closes in the middle of the text, at the end of an event",
		source: [CHOICE_TEST],
		stream: [chunk({ role: "assistant", content: "Hel" }), chunk({ content: "lo" })],
	},
	{
		name: "openai-broken-in-tool-call",
		family: "openai_chat",
		broken: true,
		about: "The connection closes inside the arguments of a tool call",
		source: [src("openai-completions")],
		stream: [chunk({ role: "assistant", content: null }), chunk(toolStart(0, "call_1", "bash", '{"command":"rm -rf /tmp'))],
	},
	{
		name: "openai-broken-inside-event",
		family: "openai_chat",
		broken: true,
		about: "The connection closes in the middle of a data line; the half event is not used",
		source: [src("openai-completions")],
		stream: [chunk({ role: "assistant", content: "Hel" }), chunk({ content: "lo" }).slice(0, 60)],
	},
	{
		name: "openai-broken-error-event",
		family: "openai_chat",
		broken: true,
		about: "The provider reports an error inside the stream",
		source: [src("openai-completions"), "legacy/ts/packages/ai/src/utils/error-body.ts"],
		stream: [
			chunk({ role: "assistant", content: "Hel" }),
			data({ error: { message: "The upstream server is overloaded", type: "server_error", code: 503 } }),
		],
	},
	{
		name: "openai-broken-reset",
		family: "openai_chat",
		broken: true,
		about: "The transport fails after some text",
		source: [src("openai-completions"), "legacy/ts/packages/ai/src/utils/error-body.ts"],
		stream: [chunk({ role: "assistant", content: "Hel" })],
		end: "reset",
	},

	// Messages, whole streams.
	{
		name: "anthropic-thinking-text-tool",
		family: "anthropic_messages",
		about: "Signed thinking, text, one tool call; usage in the first event and the last",
		source: [CONFORMANCE],
		stream: [
			messageStart(),
			...thinkingBlock,
			...textBlock(1, "I'll read src/app.ts."),
			...toolBlock(2, "toolu_1", "read_file", '{"path":', '"src/app.ts"}'),
			messageDelta("tool_use"),
			messageStop,
		],
	},
	{
		name: "anthropic-text-with-pings",
		family: "anthropic_messages",
		about: "ping events, unknown events and an event after the end are ignored",
		source: [SSE_TEST],
		stream: [
			messageStart(),
			event("ping"),
			blockStart(0, { type: "text", text: "" }),
			blockDelta(0, { type: "text_delta", text: "Günaydın " }),
			event("ping"),
			event("something_new", { value: 1 }),
			blockDelta(0, { type: "text_delta", text: "👩‍💻" }),
			blockStop(0),
			messageDelta("end_turn"),
			messageStop,
			"event: done\ndata: [DONE]\n\n",
		],
	},
	{
		name: "anthropic-crlf",
		family: "anthropic_messages",
		about: "Lines that end in CR LF",
		source: [SSE_TEST, src("anthropic-messages")],
		legacy_fault:
			"When a piece ends between CR and LF, the legacy reader takes the LF for an empty line and loses the event. The events here are those of the uncut stream; the port must give them for every cut.",
		stream: [messageStart(), ...textBlock(0, "Hel", "lo"), messageDelta("end_turn"), messageStop].map((part) =>
			part.replaceAll("\n", "\r\n"),
		),
	},
	{
		name: "anthropic-parallel-tools",
		family: "anthropic_messages",
		about: "Two calls, the second without arguments",
		source: [CONFORMANCE, src("anthropic-messages")],
		stream: [
			messageStart(),
			...toolBlock(0, "toolu_1", "read_file", '{"path": "a', '.txt", "limit": 1', "0}"),
			...toolBlock(1, "toolu_2", "status", ""),
			messageDelta("tool_use"),
			messageStop,
		],
	},
	{
		name: "anthropic-malformed-json-repaired",
		family: "anthropic_messages",
		about: "A raw tab inside a JSON text and an invalid escape in the arguments are repaired",
		source: [SSE_TEST],
		stream: [
			messageStart(),
			blockStart(0, { type: "tool_use", id: "toolu_1", name: "edit", input: {} }),
			'event: content_block_delta\ndata: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\\"path\\":\\"A:\\\\H\\",\\"text\\":\\"col1\tcol2\\"}"}}\n\n',
			blockStop(0),
			messageDelta("tool_use"),
			messageStop,
		],
	},
	{
		name: "anthropic-content-in-block-start",
		family: "anthropic_messages",
		about: "A proxy puts the first text, thinking and arguments into content_block_start; the legacy code loses the arguments",
		source: [SSE_TEST],
		stream: [
			messageStart(),
			blockStart(0, { type: "thinking", thinking: "Plan", signature: "sig-0" }),
			blockDelta(0, { type: "thinking_delta", thinking: " it" }),
			blockStop(0),
			blockStart(1, { type: "text", text: "Hel" }),
			blockDelta(1, { type: "text_delta", text: "lo" }),
			blockStop(1),
			blockStart(2, { type: "tool_use", id: "toolu_1", name: "read_file", input: { path: "a.txt" } }),
			blockStop(2),
			messageDelta("tool_use"),
			messageStop,
		],
	},
	{
		name: "anthropic-redacted-thinking",
		family: "anthropic_messages",
		about: "Redacted thinking keeps its data as the signature",
		source: [src("anthropic-messages")],
		stream: [
			messageStart(),
			blockStart(0, { type: "redacted_thinking", data: "EmwKAhgBEgy3redacted/+data==" }),
			blockStop(0),
			...textBlock(1, "Seven."),
			messageDelta("end_turn"),
			messageStop,
		],
	},
	{
		name: "anthropic-usage-cumulative",
		family: "anthropic_messages",
		about: "message_delta repeats the totals: they replace the counts of the start, they are not added",
		source: [SSE_TEST, src("anthropic-messages")],
		stream: [
			messageStart({ input_tokens: 12, cache_creation_input_tokens: 0, cache_read_input_tokens: 0, output_tokens: 1 }),
			...textBlock(0, "Hello"),
			messageDelta("end_turn", { input_tokens: 15, cache_read_input_tokens: 7, cache_creation_input_tokens: 3, output_tokens: 5 }),
			messageStop,
		],
	},
	{
		name: "anthropic-output-limit",
		family: "anthropic_messages",
		about: "The answer reached its largest output",
		source: [src("anthropic-messages")],
		stream: [messageStart(), ...textBlock(0, "Roses are"), messageDelta("max_tokens"), messageStop],
	},
	{
		name: "anthropic-refusal",
		family: "anthropic_messages",
		about: "The provider refused and says why",
		source: [SSE_TEST],
		stream: [
			messageStart(),
			messageDelta("refusal", { output_tokens: 1 }, {
				stop_details: { type: "refusal", category: "cyber", explanation: "This request was declined by a safety check." },
			}),
			messageStop,
		],
	},

	// Messages, broken streams.
	{
		name: "anthropic-broken-in-text",
		family: "anthropic_messages",
		broken: true,
		about: "The connection closes in the middle of a text block",
		source: [src("anthropic-messages")],
		stream: [messageStart(), blockStart(0, { type: "text", text: "" }), blockDelta(0, { type: "text_delta", text: "Hel" })],
	},
	{
		name: "anthropic-broken-in-tool-call",
		family: "anthropic_messages",
		broken: true,
		about: "The connection closes inside the arguments of a tool call",
		source: [src("anthropic-messages")],
		stream: [
			messageStart(),
			blockStart(0, { type: "tool_use", id: "toolu_1", name: "bash", input: {} }),
			blockDelta(0, { type: "input_json_delta", partial_json: '{"command":"rm -rf /tmp' }),
		],
	},
	{
		name: "anthropic-broken-before-stop",
		family: "anthropic_messages",
		broken: true,
		about: "Every block is finished but message_stop never comes",
		source: [src("anthropic-messages")],
		stream: [messageStart(), ...textBlock(0, "Hello"), messageDelta("end_turn")],
	},
	{
		name: "anthropic-broken-inside-event",
		family: "anthropic_messages",
		broken: true,
		about: "The connection closes in the middle of a data line",
		source: [src("anthropic-messages")],
		stream: [
			messageStart(),
			blockStart(0, { type: "text", text: "" }),
			blockDelta(0, { type: "text_delta", text: "Hello" }).slice(0, 90),
		],
	},
	{
		name: "anthropic-broken-error-event",
		family: "anthropic_messages",
		broken: true,
		about: "An error event after some text",
		source: [src("anthropic-messages")],
		stream: [
			messageStart(),
			blockStart(0, { type: "text", text: "" }),
			blockDelta(0, { type: "text_delta", text: "Hel" }),
			event("error", { error: { type: "overloaded_error", message: "Overloaded" } }),
		],
	},
	{
		name: "anthropic-broken-reset",
		family: "anthropic_messages",
		broken: true,
		about: "The transport fails inside a thinking block",
		source: [src("anthropic-messages"), "legacy/ts/packages/ai/src/utils/error-body.ts"],
		stream: [
			messageStart(),
			blockStart(0, { type: "thinking", thinking: "", signature: "" }),
			blockDelta(0, { type: "thinking_delta", thinking: "The user" }),
		],
		end: "reset",
	},
];
