// Plays one scenario (conformance/FORMAT.md) through the legacy `Agent` and its faux provider, and writes down what
// happened in the neutral form of the `expect` field.
//
// The legacy loop tells messages apart by object identity. Here every message has an id instead:
//   - messages of the scenario carry their number as `timestamp`, which the loop keeps when it copies a message;
//   - an answer carries `a<turn>` as its `responseId`, which the faux provider keeps;
//   - a tool result is `r:<call id>`;
//   - messages the loop makes itself get `s<n>` (tool changes) or `f<n>` (the message of a failed run).
import { Agent, agentLoop } from "@veyraco/fingers-agent";
import { createFauxCore, fauxAssistantMessage, getCurrentTools } from "@veyraco/fingers-ai";
import { ScriptedTime, settled } from "./time.mjs";

const MODEL = "model-1";
const MODELS = [MODEL, "model-2"].map((id) => ({ id, reasoning: true }));
const NO_USAGE = {
	input: 0,
	output: 0,
	cacheRead: 0,
	cacheWrite: 0,
	totalTokens: 0,
	cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
};
/** The faux provider streams this many characters at a time with `tokenSize` 1. */
const CHUNK = 4;

const STOP_TO_LEGACY = { end: "stop", tool_use: "toolUse", length: "length", error: "error", aborted: "aborted" };
const STOP_FROM_LEGACY = Object.fromEntries(Object.entries(STOP_TO_LEGACY).map(([name, legacy]) => [legacy, name]));

const ERROR_CODES = [
	[/^Agent is already processing/, "busy"],
	[/^No messages to continue from$/, "nothing_to_continue"],
	[/^Cannot continue from message role: assistant$/, "answer_is_last"],
];

const time = new ScriptedTime();
time.install();

let current;
process.on("unhandledRejection", (error) => {
	if (current === undefined) throw error;
	current.unhandled.push(messageOf(error));
});

const messageOf = (error) => (error instanceof Error ? error.message : String(error));
const textOf = (content) =>
	typeof content === "string" ? content : content.map((block) => (block.type === "text" ? block.text : "")).join("");
const textContent = (text) => [{ type: "text", text }];
const isEmpty = (value) =>
	value === undefined || value === null || (typeof value === "object" && Object.keys(value).length === 0);
const without = (fields) => Object.fromEntries(Object.entries(fields).filter(([, value]) => value !== undefined));

/** Records one scenario. Throws when the scenario itself is wrong, never when the loop misbehaves. */
export async function record(scenario) {
	time.reset();
	current = new Recording(scenario);
	try {
		return await current.play();
	} finally {
		current = undefined;
	}
}

class Recording {
	unhandled = [];
	#scenario;
	#events = [];
	#requests = [];
	#executions = [];
	#errors = [];
	#faults = [];
	#stalled = false;

	#tags = new Map([[0, "s0"]]);
	#ownIds = new WeakMap();
	#ownCounts = { s: 0, f: 0 };
	#inputIds = new Map();

	#runs = 0;
	#began = false;
	#run;
	/** The turn of the last `turn_start`, and how many answers the loop has asked for. A turn asks for one. */
	#turn = 0;
	#asked = 0;
	#running = 0;
	#batchPosition;
	#delivered = 0;
	#update;
	#applied = new Set();
	#fired = new Set();

	#core;
	#agent;
	#controller = new AbortController();
	#loopMessages = [];

	constructor(scenario) {
		this.#scenario = {
			start: {}, settings: {}, tools: [], model: [], toolResults: {}, hooks: [], listeners: [], inputs: [],
			...scenario,
		};
		for (const input of this.#scenario.inputs) {
			if ([input.prompt, input.steer, input.followUp].some((value) => typeof value === "string")) {
				this.#inputIds.set(input, `u${this.#inputIds.size + 1}`);
			}
		}
		const streamed = this.#scenario.inputs.some((input) => input.at.includes(":event:"));
		this.#core = createFauxCore({
			api: "faux",
			models: MODELS,
			tokenSize: { min: 1, max: 1 },
			// One chunk per scripted millisecond, so that an input can arrive between two chunks.
			...(streamed ? { tokensPerSecond: 1000 } : {}),
		});
		this.#agent = this.#createAgent();
	}

	/** The loop would answer an error in the scenario itself like any other failure, so it is also kept as a fault. */
	#broken(text) {
		this.#faults.push(text);
		throw new Error(text);
	}

	// --- Playing -----------------------------------------------------------------------------------------------

	async play() {
		await this.#launchAt("start");
		const { inputs, hooks, deviation } = this.#scenario;
		if (deviation === null) {
			inputs.forEach((input, index) => {
				if (!this.#applied.has(input)) this.#faults.push(`input ${index + 1} (${input.at}) was never reached`);
			});
			for (const hook of hooks) {
				if (this.#fired.has(hook) === (hook.never === true)) {
					this.#faults.push(`hook ${hook.at} was ${hook.never ? "reached" : "never reached"}`);
				}
			}
			if (this.#stalled) this.#faults.push("the run never ended");
			for (const text of this.unhandled) this.#faults.push(`unhandled rejection: ${text}`);
		}
		if (this.#faults.length > 0) throw new Error(this.#faults.join("; "));
		return JSON.parse(JSON.stringify(this.#result()));
	}

	/** Applies the inputs of a position outside a run, one after another, each with the run it starts. */
	async #launchAt(position) {
		for (const input of this.#scenario.inputs.filter((candidate) => candidate.at === position)) {
			this.#run = undefined;
			this.#began = false;
			this.#apply(input);
			if (this.#run === undefined) continue;
			if (!(await this.#drive(this.#run))) return;
			if (!this.#began) continue;
			this.#runs++;
			this.#events.push({ type: "run_idle", run: this.#runs });
			// Whatever a tool still does after the run must stay without effect.
			while (time.advance()) await settled();
			await this.#launchAt(`run:${this.#runs}:idle`);
		}
	}

	/** Runs scripted time until the run has ended. Returns false when nothing can end it any more. */
	async #drive(run) {
		let ended = false;
		run.then(() => {
			ended = true;
		});
		while (true) {
			await settled();
			if (ended) return true;
			if (this.#batchPosition !== undefined) {
				const position = this.#batchPosition;
				this.#batchPosition = undefined;
				if (this.#running > 0) this.#reach(position);
				continue;
			}
			if (!time.advance()) {
				this.#stalled = true;
				return false;
			}
		}
	}

	/** Applies the inputs of a position inside a run. */
	#reach(position) {
		for (const input of this.#scenario.inputs) {
			if (input.at === position && !this.#applied.has(input)) this.#apply(input);
		}
	}

	#apply(input) {
		this.#applied.add(input);
		const agent = this.#agent;
		if (input.prompt !== undefined) this.#start(input, () => this.#prompt(this.#messagesOf(input, input.prompt)));
		if (input.continue) this.#start(input, () => agent.continue());
		if (input.steer !== undefined) for (const message of this.#messagesOf(input, input.steer)) agent.steer(message);
		if (input.followUp !== undefined) {
			for (const message of this.#messagesOf(input, input.followUp)) agent.followUp(message);
		}
		if (input.cancel) {
			agent.abort();
			this.#controller.abort();
		}
		if (input.reset) {
			try {
				agent.reset();
			} catch (error) {
				this.#refused(input, error);
			}
		}
		if (input.set !== undefined) this.#set(input.set);
	}

	#start(input, call) {
		const run = call().catch((error) => this.#refused(input, error));
		this.#run ??= run;
	}

	#refused(input, error) {
		const text = messageOf(error);
		const code = ERROR_CODES.find(([pattern]) => pattern.test(text))?.[1];
		if (code === undefined) this.#faults.push(`unknown refusal: ${text}`);
		this.#errors.push({ input: this.#scenario.inputs.indexOf(input) + 1, code });
	}

	#set(values) {
		const { state } = this.#agent;
		if (values.tools !== undefined) state.tools = values.tools.map((name) => this.#tool(name));
		if (values.transcript !== undefined) state.messages = values.transcript.map((message) => this.#build(message));
		if (values.model !== undefined) state.model = this.#core.getModel(values.model);
		if (values.thinking !== undefined) state.thinkingLevel = values.thinking;
		if (values.session !== undefined) this.#agent.sessionId = values.session;
		if (values.identity !== undefined) this.#agent.identity = values.identity;
	}

	// --- The legacy side ---------------------------------------------------------------------------------------

	#createAgent() {
		const { start, settings, hooks, inputs } = this.#scenario;
		const uses = (pattern) => [...hooks, ...inputs].some(({ at }) => pattern.test(at));
		const keepLast = settings.keepLast;
		const agent = new Agent({
			initialState: {
				systemPrompt: start.system,
				model: this.#core.getModel(MODEL),
				thinkingLevel: start.thinking ?? "off",
				tools: (start.tools ?? this.#scenario.tools.map((tool) => tool.name)).map((name) => this.#tool(name)),
				messages: (start.transcript ?? []).map((message) => this.#build(message)),
			},
			streamFn: (...request) => this.#stream(...request),
			sessionId: start.session,
			toolExecution: settings.toolExecution,
			steeringMode: settings.steering,
			followUpMode: settings.followUp,
			...(settings.roles ? { convertToLlm: (messages) => this.#convert(messages) } : {}),
			...(keepLast ? { transformContext: async (messages) => messages.slice(-keepLast) } : {}),
			...(uses(/^call:.*:before$/) ? { beforeToolCall: (context) => this.#beforeCall(context) } : {}),
			...(uses(/^call:.*:after$/) ? { afterToolCall: (context) => this.#afterCall(context) } : {}),
			...(uses(/^turn:.*:finish$/) ? { finishTurn: () => this.#finishTurn() } : {}),
			...(uses(/^turn:.*:prepare$/) ? { prepareNextTurn: () => this.#prepareTurn() } : {}),
			...(uses(/^turn:.*:request$/) ? { prepareRequest: (request) => this.#prepareRequest(request) } : {}),
			onProviderStreamEvent: (data) => {
				this.#events.push({ type: "provider_event", data });
			},
		});
		agent.subscribe((event) => this.#listen(event));
		return agent;
	}

	/** Starts a run through `Agent`, or through the lower `agentLoop()` when the scenario asks for that entry. */
	#prompt(messages) {
		if (this.#scenario.entry !== "loop") return this.#agent.prompt(messages);
		const agent = this.#agent;
		const context = { messages: agent.state.messages.slice(), tools: agent.state.tools.slice() };
		const config = { model: agent.state.model, convertToLlm: agent.convertToLlm, finishTurn: agent.finishTurn };
		const stream = agentLoop(messages, context, config, this.#controller.signal, agent.streamFunction);
		return (async () => {
			for await (const event of stream) {
				if (event.type === "message_end") this.#loopMessages.push(event.message);
				await this.#listen(event);
			}
		})();
	}

	#stream(model, context, options) {
		const number = ++this.#asked;
		this.#delivered = 0;
		let turn = { events: [{ t: "stop", reason: "end" }] };
		// The loop also asks after a cancel. A provider sends nothing then, so it is no request.
		if (!options.signal?.aborted) {
			this.#requests.push(this.#describeRequest(number, model, context, options));
			turn = this.#scenario.model.find((candidate) => candidate.turn === number);
			if (turn === undefined) this.#broken(`turn ${number} has no answer`);
			if (turn.throw !== undefined) throw new Error(turn.throw);
		}
		const { events, message } = this.#answer(number, turn);
		this.#core.setResponses([
			async (_context, streamOptions, _state, requestModel) => {
				for (const event of events) await streamOptions?.onProviderStreamEvent?.(event.v, requestModel);
				return message;
			},
		]);
		return this.#core.streamSimple(model, context, options);
	}

	#describeRequest(turn, model, context, { reasoning = "off", sessionId, identity }) {
		return without({
			turn,
			messages: context.messages.map((message) => this.#idOf(message)),
			tools: getCurrentTools(context.messages).map((tool) => tool.name),
			model: model.id === MODEL ? undefined : model.id,
			thinking: reasoning === "off" ? undefined : reasoning,
			session: sessionId,
			identity: this.#scenario.settings.recordIdentity ? identity : undefined,
		});
	}

	/** The scripted answer of a turn as the message the faux provider streams. */
	#answer(number, turn) {
		const content = [];
		let stop;
		for (const event of turn.events) {
			const last = content.at(-1);
			if (event.t === "text") {
				if (last?.type === "text") last.text += event.v;
				else content.push({ type: "text", text: event.v });
			} else if (event.t === "thinking") {
				if (last?.type === "thinking") last.thinking += event.v;
				else content.push({ type: "thinking", thinking: event.v });
			} else if (event.t === "tool_call") {
				content.push({ type: "toolCall", id: event.id, name: event.name, arguments: event.args });
			} else if (event.t === "stop") {
				stop = event;
			} else if (event.t !== "provider") {
				this.#faults.push(`unknown model event ${event.t}`);
			}
		}
		if (stop === undefined) this.#faults.push(`the answer of turn ${number} has no stop event`);
		return {
			events: turn.events.filter((event) => event.t === "provider"),
			message: fauxAssistantMessage(content, {
				stopReason: STOP_TO_LEGACY[stop?.reason],
				errorMessage: stop?.error,
				responseId: `a${number}`,
			}),
		};
	}

	#tool(name) {
		const definition = this.#scenario.tools.find((tool) => tool.name === name);
		if (definition === undefined) throw new Error(`tool ${name} is not defined`);
		const { collect } = definition;
		return {
			name,
			label: name,
			description: definition.description ?? `${name} tool`,
			parameters: definition.schema,
			executionMode: definition.effect === "reads" ? "parallel" : "sequential",
			...(collect ? { prepareArguments: (args) => collectFields(args, collect) } : {}),
			execute: (callId, args, _signal, onUpdate) => this.#execute(callId, args, onUpdate),
		};
	}

	async #execute(callId, args, onUpdate) {
		const result = this.#scenario.toolResults[callId];
		if (result === undefined) this.#broken(`call ${callId} ran but has no result`);
		this.#executions.push({ call: callId, args: structuredClone(args) });
		if (this.#running === 0) this.#batchPosition = `turn:${this.#asked}:tools`;
		this.#running++;
		try {
			this.#reach(`call:${callId}:running`);
			for (const { afterMs = 0, text } of result.updates ?? []) {
				const update = () => onUpdate({ content: textContent(text), details: {} });
				if (afterMs === 0) update();
				else setTimeout(update, afterMs);
			}
			// A tool that never comes back, whatever happens to the run.
			if (result.never) await new Promise(() => {});
			if (result.afterMs) await time.sleep(result.afterMs);
			if (result.throw !== undefined) throw new Error(result.throw);
			return without({
				content: textContent(result.text),
				details: result.details,
				structuredContent: result.structured,
				usage: result.usage,
				isError: result.isError,
				terminate: result.terminate,
			});
		} finally {
			this.#running--;
		}
	}

	/** Messages of roles the model does not know, handled as `settings.roles` says. */
	#convert(messages) {
		const { roles } = this.#scenario.settings;
		return messages.flatMap((message) => {
			if (["system", "user", "assistant", "toolResult"].includes(message.role)) return [message];
			if (roles[message.role] !== "user") return [];
			return [{ role: "user", content: message.text, timestamp: message.timestamp }];
		});
	}

	// --- Hooks -------------------------------------------------------------------------------------------------

	/** Reaches a hook position: notes it when the scenario has a hook there, applies inputs, waits, fails. */
	async #step(position) {
		const { hooks } = this.#scenario;
		const any = position.replace(/^(call|turn):[^:]*(?::[^:]*)*:([^:]+)$/, "$1:*:$2");
		const hook = hooks.find(({ at }) => at === position) ?? hooks.find(({ at }) => at === any);
		if (hook !== undefined) {
			this.#fired.add(hook);
			this.#events.push({ type: "step", at: position });
		}
		this.#reach(position);
		if (hook?.delayMs) await time.sleep(hook.delayMs);
		if (hook?.throw !== undefined) throw new Error(hook.throw);
		return hook ?? {};
	}

	async #beforeCall({ toolCall, args }) {
		const { args: changed, block } = await this.#step(`call:${toolCall.id}:before`);
		if (changed !== undefined) Object.assign(args, changed);
		return block === undefined ? undefined : { ...block, block: true };
	}

	async #afterCall({ toolCall }) {
		const { patch } = await this.#step(`call:${toolCall.id}:after`);
		if (patch === undefined) return undefined;
		const { text, structured, ...rest } = patch;
		return without({
			...rest,
			content: text === undefined ? undefined : textContent(text),
			structuredContent: structured,
		});
	}

	async #finishTurn() {
		const { decision } = await this.#step(`turn:${this.#asked}:finish`);
		return decision === undefined ? undefined : { action: decision };
	}

	async #prepareTurn() {
		const { messages } = await this.#step(`turn:${this.#asked + 1}:prepare`);
		return messages === undefined ? undefined : { messages: messages.map((message) => this.#build(message)) };
	}

	async #prepareRequest({ context }) {
		const hook = await this.#step(`turn:${this.#asked + 1}:request`);
		return without({
			context: hook.context && { ...context, messages: hook.context.map((message) => this.#build(message)) },
			model: hook.model && this.#core.getModel(hook.model),
			thinkingLevel: hook.thinking,
		});
	}

	// --- Events ------------------------------------------------------------------------------------------------

	async #listen(event) {
		const noted = this.#note(event);
		for (const position of this.#positionsOf(event)) this.#reach(position);
		if (noted === undefined) return;
		for (const listener of this.#scenario.listeners) {
			const { on, message, call, delayMs, fail } = listener;
			if (on !== noted.type) continue;
			if (message !== undefined && message !== noted.message) continue;
			if (call !== undefined && call !== noted.call) continue;
			if (delayMs) {
				await time.sleep(delayMs);
				this.#events.push({ type: "listener_settled", on });
			}
			if (fail !== undefined) throw new Error(fail);
		}
	}

	/** Adds the neutral form of an event. Returns undefined for an update that only prolongs the previous one. */
	#note(event) {
		if (event.type !== "message_update") this.#update = undefined;
		let noted;
		switch (event.type) {
			case "agent_start":
				this.#began = true;
				noted = { type: event.type };
				break;
			case "turn_start":
				this.#turn = this.#asked + 1;
				noted = { type: event.type, turn: this.#turn };
				break;
			case "message_start":
			case "message_end":
				noted = { type: event.type, message: this.#idOf(event.message) };
				break;
			case "message_update":
				return this.#noteUpdate(event);
			case "tool_execution_start":
				noted = { type: event.type, call: event.toolCallId, tool: event.toolName, args: event.args };
				break;
			case "tool_execution_update":
				noted = { type: event.type, call: event.toolCallId, text: textOf(event.partialResult.content) };
				break;
			case "tool_execution_end":
				noted = without({
					type: event.type,
					call: event.toolCallId,
					isError: event.isError,
					structured: event.result.structuredContent,
					terminate: event.result.terminate || undefined,
				});
				break;
			case "turn_end":
				noted = {
					type: event.type,
					turn: this.#turn,
					message: this.#idOf(event.message),
					toolResults: event.toolResults.map((result) => result.toolCallId),
				};
				break;
			case "agent_end":
				noted = { type: event.type, messages: event.messages.map((message) => this.#idOf(message)) };
				break;
			default:
				this.#faults.push(`unknown event ${event.type}`);
				return undefined;
		}
		// A copy: later changes of the arguments must not reach the recording.
		noted = structuredClone(noted);
		this.#events.push(noted);
		return noted;
	}

	/** The pieces of one block are one event, because how an answer is cut into pieces is not behaviour. */
	#noteUpdate({ message, assistantMessageEvent: { type, contentIndex: block, delta = "", partial } }) {
		this.#delivered += delta.length;
		if (this.#update?.block === block) {
			if (this.#update.text !== undefined && type.endsWith("_delta")) this.#update.text += delta;
			return undefined;
		}
		const content = partial.content[block];
		this.#update = {
			type: "message_update",
			message: this.#idOf(message),
			block,
			...(content.type === "toolCall" ? { kind: "tool_call", call: content.id } : { kind: content.type, text: delta }),
		};
		this.#events.push(this.#update);
		return this.#update;
	}

	#positionsOf(event) {
		const number = this.#asked;
		switch (event.type) {
			case "message_update":
				return this.#eventPositions(number);
			case "message_end":
				return event.message.role === "assistant" ? [`turn:${number}:after_answer`] : [];
			case "tool_execution_update":
				return [`call:${event.toolCallId}:update`];
			case "tool_execution_end":
				return [`call:${event.toolCallId}:end`];
			case "turn_end":
				return [`turn:${number}:end`];
			default:
				return [];
		}
	}

	/** `turn:N:event:K` for the scripted pieces that have arrived. The provider cuts every four characters. */
	#eventPositions(number) {
		const prefix = `turn:${number}:event:`;
		const wanted = this.#scenario.inputs.filter((input) => input.at.startsWith(prefix) && !this.#applied.has(input));
		if (wanted.length === 0) return [];
		const { events } = this.#scenario.model.find((turn) => turn.turn === number);
		return wanted.flatMap(({ at }) => {
			const pieces = events.slice(0, Number(at.slice(prefix.length)));
			if (pieces.some(({ t, v }) => t !== "text" || v.length % CHUNK !== 0)) {
				this.#faults.push(`${at}: the pieces before it must be text of a multiple of ${CHUNK} characters`);
			}
			return this.#delivered >= pieces.reduce((sum, { v }) => sum + v.length, 0) ? [at] : [];
		});
	}

	// --- Messages ----------------------------------------------------------------------------------------------

	#messagesOf(input, value) {
		if (typeof value !== "string") return value.map((message) => this.#build(message));
		return [this.#build({ id: this.#inputIds.get(input), role: "user", text: value })];
	}

	/** A message of the scenario as a legacy message. */
	#build(message) {
		const { id, role } = message;
		if (role === "assistant") {
			return {
				role,
				content: message.blocks.map((block) => {
					if (block.t === "text") return { type: "text", text: block.v };
					if (block.t === "thinking") return { type: "thinking", thinking: block.v };
					return { type: "toolCall", id: block.id, name: block.name, arguments: block.args };
				}),
				api: "faux",
				provider: "faux",
				model: MODEL,
				usage: NO_USAGE,
				stopReason: STOP_TO_LEGACY[message.stop],
				responseId: id,
				timestamp: this.#tag(id),
			};
		}
		if (role === "toolResult") {
			return {
				role,
				toolCallId: message.call,
				toolName: message.tool,
				content: textContent(message.text),
				isError: message.isError,
				timestamp: this.#tag(id),
			};
		}
		if (role === "system") {
			return without({
				role,
				content: message.text,
				sections: message.sections,
				toolsAdded: message.toolsAdded?.map((name) => {
					const { description, parameters } = this.#tool(name);
					return { name, description, parameters };
				}),
				toolsRemoved: message.toolsRemoved?.map((name) => ({ name })),
				timestamp: this.#tag(id),
			});
		}
		return { role, ...(role === "user" ? { content: message.text } : { text: message.text }), timestamp: this.#tag(id) };
	}

	#tag(id) {
		for (const [tag, known] of this.#tags) if (known === id) return tag;
		this.#tags.set(this.#tags.size, id);
		return this.#tags.size - 1;
	}

	#idOf(message) {
		if (message.role === "assistant") return message.responseId ?? this.#ownId(message, "f");
		if (message.role === "toolResult") return `r:${message.toolCallId}`;
		return this.#tags.get(message.timestamp) ?? this.#ownId(message, "s");
	}

	#ownId(message, prefix) {
		if (!this.#ownIds.has(message)) this.#ownIds.set(message, `${prefix}${++this.#ownCounts[prefix]}`);
		return this.#ownIds.get(message);
	}

	/** A legacy message as FORMAT.md describes messages. */
	#describe(message) {
		const { role } = message;
		const id = this.#idOf(message);
		switch (role) {
			case "system":
				return without({
					id,
					role,
					text: textOf(message.content),
					sections: message.sections,
					toolsAdded: message.toolsAdded?.map((tool) => tool.name),
					toolsRemoved: message.toolsRemoved?.map((tool) => tool.name),
				});
			case "user":
				return { id, role, text: textOf(message.content) };
			case "assistant":
				return without({
					id,
					role,
					blocks: message.content.map((block) => {
						if (block.type === "text") return { t: "text", v: block.text };
						if (block.type === "thinking") return { t: "thinking", v: block.thinking };
						return { t: "tool_call", id: block.id, name: block.name, args: block.arguments };
					}),
					stop: STOP_FROM_LEGACY[message.stopReason] ?? message.stopReason,
					error: message.errorMessage,
				});
			case "toolResult":
				return without({
					id,
					role,
					call: message.toolCallId,
					tool: message.toolName,
					text: textOf(message.content),
					isError: message.isError,
					details: isEmpty(message.details) ? undefined : message.details,
					usage: message.usage,
					ms: message.durationMs,
				});
			default:
				return { id, role, text: message.text };
		}
	}

	#result() {
		const agent = this.#agent;
		const messages = this.#scenario.entry === "loop" ? this.#loopMessages : agent.state.messages;
		const ids = (list) => (list.length === 0 ? undefined : list.map((message) => this.#idOf(message)));
		const queued = without({
			steer: ids(agent.steeringQueue.messages),
			followUp: ids(agent.followUpQueue.messages),
			next: ids(agent.peekQueuedMessages()),
		});
		const unlessEmpty = (value) => (isEmpty(value) ? undefined : value);
		return without({
			events: this.#events,
			transcript: messages.map((message) => this.#describe(message)),
			requestCount: this.#requests.length,
			requests: unlessEmpty(this.#requests),
			executions: unlessEmpty(this.#executions),
			errors: unlessEmpty(this.#errors),
			queued: unlessEmpty(queued),
			stalled: this.#stalled || undefined,
			unhandled: unlessEmpty(this.unhandled),
		});
	}
}

/** The argument shim of a tool: moves loose fields into one new entry of a list. */
function collectFields(args, { fields, into }) {
	if (!fields.every((field) => typeof args[field] === "string")) return args;
	return { [into]: [...(args[into] ?? []), Object.fromEntries(fields.map((field) => [field, args[field]]))] };
}
