// Records the request each connection's legacy adapter sends for a neutral conversation.

import { streamSimple as streamAnthropic } from "../../../packages/ai/src/api/anthropic-messages.ts";
import { streamSimple as streamOpenAI } from "../../../packages/ai/src/api/openai-completions.ts";
import { normalizeContext } from "../../../packages/ai/src/utils/transcript.ts";
import { CONNECTIONS, CORE_CONNECTIONS } from "../cases/connections.mjs";
import { CONVERSATIONS } from "../cases/conversations.mjs";

export const API = { openai_chat: "openai-completions", anthropic_messages: "anthropic-messages" };

/** Request headers that carry meaning for the provider. Every other header is transport. */
const RECORDED_HEADERS = [
	"anthropic-beta",
	"anthropic-version",
	"session_id",
	"x-client-request-id",
	"x-session-affinity",
	"x-session-id",
];

/** Body fields that only say how the answer travels. A comparison leaves them out. */
export const TRANSPORT_BODY_FIELDS = ["stream", "stream_options"];

const ZERO_USAGE = {
	input: 0,
	output: 0,
	cacheRead: 0,
	cacheWrite: 0,
	totalTokens: 0,
	cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
};

/** The legacy model record of a connection. */
export function legacyModel(connection) {
	const { model } = connection;
	return {
		id: model.id,
		name: model.id,
		api: API[connection.family],
		provider: model.provider,
		baseUrl: model.base_url,
		reasoning: model.reasoning,
		input: model.input,
		cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
		contextWindow: model.context_window,
		maxTokens: model.max_output,
		...(model.thinking_levels ? { thinkingLevelMap: model.thinking_levels } : {}),
		compat: structuredClone(connection.compat),
	};
}

function legacyBlock(block, family) {
	if (block.type !== "thinking" || block.signature === undefined) return structuredClone(block);
	const { signature, ...rest } = block;
	return { ...rest, ...(signature[family] === undefined ? {} : { thinkingSignature: signature[family] }) };
}

/** The legacy context of a neutral conversation, as replayed on one connection. */
export function legacyContext(conversation, connection) {
	const messages = conversation.messages.map((message, index) => {
		const timestamp = index + 1;
		if (message.role !== "assistant") return { ...structuredClone(message), timestamp };
		const { from, stopReason, effort, content, ...rest } = message;
		const origin =
			from === "another model"
				? { api: "openai-responses", provider: "another", model: "another-model" }
				: { api: API[connection.family], provider: connection.model.provider, model: connection.model.id };
		return {
			...rest,
			...origin,
			content: content.map((block) => legacyBlock(block, connection.family)),
			usage: structuredClone(ZERO_USAGE),
			stopReason: stopReason ?? (content.some((block) => block.type === "toolCall") ? "toolUse" : "stop"),
			...(effort === undefined ? {} : { providerThinkingLevel: effort }),
			timestamp,
		};
	});
	return normalizeContext({
		...(conversation.system === undefined ? {} : { systemPrompt: conversation.system }),
		...(conversation.tools === undefined ? {} : { tools: structuredClone(conversation.tools) }),
		messages,
	});
}

const SHORT_ANSWER = {
	openai_chat:
		'data: {"id":"a","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}\n\ndata: [DONE]\n\n',
	anthropic_messages: [
		["message_start", { message: { id: "a", type: "message", role: "assistant", content: [], usage: { input_tokens: 1, output_tokens: 1 } } }],
		["content_block_start", { index: 0, content_block: { type: "text", text: "" } }],
		["content_block_delta", { index: 0, delta: { type: "text_delta", text: "ok" } }],
		["content_block_stop", { index: 0 }],
		["message_delta", { delta: { stop_reason: "end_turn" }, usage: { output_tokens: 1 } }],
		["message_stop", {}],
	]
		.map(([type, data]) => `event: ${type}\ndata: ${JSON.stringify({ type, ...data })}\n\n`)
		.join(""),
};

async function capture(conversation, connection) {
	const requests = [];
	const fetch = async (url, init) => {
		requests.push({ url: new URL(String(url)), method: init.method, headers: new Headers(init.headers), body: init.body });
		return new Response(SHORT_ANSWER[connection.family], {
			status: 200,
			headers: { "content-type": "text/event-stream" },
		});
	};
	const { reasoning, max_output, temperature, tool_choice, cache, session, thinking_budgets } = conversation.options ?? {};
	const options = {
		apiKey: "test-key",
		fetch,
		// Both are always stated, because the legacy code would otherwise read the environment.
		cacheRetention: cache ?? "short",
		env: {},
		sessionId: session,
		reasoning,
		maxTokens: max_output,
		temperature,
		toolChoice: tool_choice,
		thinkingBudgets: thinking_budgets,
	};
	const send = connection.family === "openai_chat" ? streamOpenAI : streamAnthropic;
	const answer = await send(legacyModel(connection), legacyContext(conversation, connection), options).result();
	const label = `${conversation.name} on ${connection.name}`;
	if (answer.stopReason !== "stop") throw new Error(`${label}: ${answer.errorMessage ?? answer.stopReason}`);
	if (requests.length !== 1) throw new Error(`${label}: ${requests.length} requests`);
	const [request] = requests;
	if (typeof request.body !== "string") throw new Error(`${label}: the body is not text`);
	const base = new URL(connection.model.base_url).pathname.replace(/\/$/, "");
	const headers = {};
	for (const name of RECORDED_HEADERS) {
		const value = request.headers.get(name);
		if (value !== null) headers[name] = value;
	}
	return {
		...(connection.unverified === undefined ? {} : { unverified: connection.unverified }),
		method: request.method,
		path: request.url.pathname.slice(base.length) + request.url.search,
		headers,
		body: JSON.parse(request.body),
	};
}

export async function recordRequests() {
	const files = [
		[
			"dialect/connections.json",
			{
				format: "fingers.dialect.connections.v1",
				source: "legacy/ts/packages/ai/src/providers/compat-schema.ts",
				transport: {
					body: TRANSPORT_BODY_FIELDS,
					headers: `every header except ${RECORDED_HEADERS.join(", ")}`,
				},
				connections: CONNECTIONS,
			},
		],
	];
	const names = new Set();
	for (const conversation of CONVERSATIONS) {
		if (names.has(conversation.name)) throw new Error(`two conversations are called ${conversation.name}`);
		names.add(conversation.name);
		const requests = {};
		for (const connection of CONNECTIONS) {
			if (!conversation.everywhere && !CORE_CONNECTIONS.includes(connection.name)) continue;
			requests[connection.name] = await capture(conversation, connection);
		}
		const { name, about, source, everywhere: _everywhere, ...input } = conversation;
		files.push([
			`dialect/requests/${name}.json`,
			{ format: "fingers.dialect.request.v1", name, about, source, conversation: input, requests },
		]);
	}
	return files;
}
