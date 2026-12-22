// Records the neutral events the legacy adapters read from a provider stream.

import { isDeepStrictEqual } from "node:util";
import { streamSimple as streamAnthropic } from "../../../packages/ai/src/api/anthropic-messages.ts";
import { streamSimple as streamOpenAI } from "../../../packages/ai/src/api/openai-completions.ts";
import { STREAMS } from "../cases/streams.mjs";
import { engineFreeError } from "./engine-text.mjs";
import { plain } from "./plain.mjs";
import { legacyContext, legacyModel } from "./requests.mjs";

/**
 * Cuts in bytes; 0 sends the stream as one piece and gives the recorded events. Every other cut must give the same
 * events, except for a stream whose `legacy_fault` says why the legacy code fails at some cuts.
 */
const CUTS = [0, 1, 2, 7, 64];

const CONNECTION = {
	openai_chat: {
		family: "openai_chat",
		model: { id: "model-1", provider: "example", base_url: "https://model.example.com/v1", reasoning: true, input: ["text"], context_window: 200000, max_output: 32000 },
		compat: {},
	},
	anthropic_messages: {
		family: "anthropic_messages",
		model: { id: "model-1", provider: "example", base_url: "https://model.example.com", reasoning: true, input: ["text"], context_window: 200000, max_output: 32000 },
		compat: { supportsMessageThreads: false },
	},
};

function body(bytes, cut, end) {
	let offset = 0;
	return new ReadableStream({
		pull(controller) {
			if (offset < bytes.length) {
				const next = cut === 0 ? bytes.length : Math.min(bytes.length, offset + cut);
				controller.enqueue(bytes.slice(offset, next));
				offset = next;
			} else if (end === "reset") {
				controller.error(Object.assign(new TypeError("terminated"), { cause: new Error("other side closed") }));
			} else {
				controller.close();
			}
		},
	});
}

function toolCall(block) {
	return {
		id: block.id,
		name: block.name,
		arguments: block.arguments,
		...(block.argumentsError === undefined ? {} : { argumentsError: engineFreeError(block.argumentsError) }),
	};
}

function contentBlock(block) {
	if (block.type === "toolCall") return { type: "toolCall", ...toolCall(block) };
	if (block.type === "thinking") {
		const { thinkingSignature, ...rest } = block;
		return { ...rest, ...(thinkingSignature === undefined ? {} : { signature: thinkingSignature }) };
	}
	return { ...block };
}

function finalMessage(message) {
	const { cost: _cost, ...usage } = message.usage;
	return {
		content: message.content.map(contentBlock),
		stopReason: message.stopReason,
		rawStopReason: message.rawStopReason,
		errorMessage: message.errorMessage === undefined ? undefined : engineFreeError(message.errorMessage),
		responseId: message.responseId,
		responseModel: message.responseModel,
		usage,
	};
}

/** An event without the running message; the start of a call keeps the id and name known at that moment. */
function neutralEvent(event) {
	const { partial, message: _message, error: _error, toolCall: call, ...rest } = event;
	if (event.type === "toolcall_start") {
		const block = partial.content[event.contentIndex];
		return { ...rest, id: block.id, name: block.name };
	}
	return call === undefined ? { ...rest } : { ...rest, toolCall: toolCall(call) };
}

async function read(stream, cut) {
	const connection = CONNECTION[stream.family];
	const bytes = new TextEncoder().encode(stream.stream.join(""));
	const send = stream.family === "openai_chat" ? streamOpenAI : streamAnthropic;
	const answer = send(legacyModel(connection), legacyContext({ messages: [{ role: "user", content: "Go." }] }, connection), {
		apiKey: "test-key",
		cacheRetention: "none",
		env: {},
		fetch: async () =>
			new Response(body(bytes, cut, stream.end), { status: 200, headers: { "content-type": "text/event-stream" } }),
	});
	// Events point into one running message, so each is copied when it is emitted, not when it is read.
	const events = [];
	const push = answer.push.bind(answer);
	answer.push = (event) => {
		events.push(plain(neutralEvent(event), stream.name));
		push(event);
	};
	const message = await answer.result();
	return { events, message: plain(finalMessage(message), stream.name) };
}

export async function recordStreams() {
	const files = [];
	const names = new Set();
	for (const stream of STREAMS) {
		if (names.has(stream.name)) throw new Error(`two streams are called ${stream.name}`);
		names.add(stream.name);
		const expected = await read(stream, CUTS[0]);
		const changedBy = [];
		for (const cut of CUTS.slice(1)) {
			if (!isDeepStrictEqual(await read(stream, cut), expected)) changedBy.push(cut);
		}
		if (changedBy.length > 0 !== (stream.legacy_fault !== undefined)) {
			throw new Error(`${stream.name}: cuts that change the legacy events: ${changedBy.join(", ") || "none"}`);
		}
		if ((expected.message.stopReason === "error") !== true && stream.broken) {
			throw new Error(`${stream.name}: the legacy code did not notice the broken stream`);
		}
		files.push([
			`dialect/streams/${stream.name}.json`,
			{
				format: "fingers.dialect.stream.v1",
				name: stream.name,
				family: stream.family,
				about: stream.about,
				source: stream.source,
				broken: stream.broken === true,
				end: stream.end ?? "closed",
				legacy_fault: stream.legacy_fault,
				stream: stream.stream,
				expect: expected,
			},
		]);
	}
	return files;
}
