// Records the streaming JSON parser, the final parse of tool arguments, the repair and the removal of half pairs.

import { readFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";
import { parseToolCallArguments, repairJson } from "../../../packages/ai/src/utils/json-parse.ts";
import { sanitizeSurrogates } from "../../../packages/ai/src/utils/sanitize-unicode.ts";
import { StreamingJsonParser, ToolCallArgumentsStream } from "../../../packages/ai/src/utils/streaming-json.ts";
import { ARGUMENTS, INCOMPLETE, REPAIRS, STREAMED, SURROGATE_TEXTS } from "../cases/json.mjs";
import { engineFreeError } from "./engine-text.mjs";
import { isPlainJson } from "./plain.mjs";

const SUITE = "legacy/ts/packages/ai/test/data/json-test-suite.json";

/** The value of `text` read in pieces of `size` UTF-16 units; undefined when no value started. */
function finalValue(text, size) {
	const parser = new StreamingJsonParser();
	for (let index = 0; index < text.length; index += size) parser.append(text.slice(index, index + size));
	// A snapshot is refused while a fresh copy is not paid for; empty pieces pay for it.
	let value = parser.snapshot();
	for (let index = 0; index < 1000; index++) {
		parser.append("");
		value = parser.snapshot();
	}
	return value;
}

function settled(text, label) {
	const value = finalValue(text, text.length || 1);
	for (const size of [1, 2, 3]) {
		if (!isDeepStrictEqual(finalValue(text, size), value)) throw new Error(`${label}: the value depends on the pieces`);
	}
	return value;
}

/**
 * `{ value }`, or `{ no_value: true }` when the text holds none. -0 becomes 0, as in JSON.stringify. A number too
 * large for a double is Infinity in the legacy code, which JSON cannot say: it becomes the text "<Infinity>" or
 * "<-Infinity>", and the case is marked `infinite`.
 */
function valueOf(value, label) {
	if (value === undefined) return { no_value: true };
	let infinite = false;
	const text = JSON.stringify(value, (_key, member) => {
		if (typeof member !== "number" || Number.isFinite(member)) return member;
		infinite = true;
		return `<${member}>`;
	});
	const copy = JSON.parse(text);
	if (!isPlainJson(copy)) throw new Error(`${label}: the value has no JSON form`);
	return { value: copy, ...(infinite ? { infinite: true } : {}) };
}

function streamed({ input, source }) {
	const call = new ToolCallArgumentsStream();
	const steps = [];
	let last = JSON.stringify({});
	let characters = 0;
	for (const character of input) {
		characters++;
		const partial = call.append(character);
		const text = JSON.stringify(partial);
		if (text === last) continue;
		last = text;
		steps.push({ characters, arguments: JSON.parse(text) });
	}
	return { input, source, steps, final: finished(call.finish()) };
}

function finished({ arguments: value, argumentsError }) {
	return { arguments: value, ...(argumentsError === undefined ? {} : { error: engineFreeError(argumentsError) }) };
}

export function recordJson() {
	const suite = JSON.parse(readFileSync(new URL("../../../packages/ai/test/data/json-test-suite.json", import.meta.url), "utf8"));
	const utf8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
	const documents = [];
	const skipped = [];
	for (const [name, base64] of Object.entries(suite.files)) {
		const bytes = Buffer.from(base64, "base64");
		let text;
		try {
			text = utf8.decode(bytes);
		} catch {
			skipped.push(name);
			continue;
		}
		documents.push({ name, input: text, ...valueOf(settled(text, name), name) });
	}
	return [
		[
			"json/incomplete.json",
			{
				format: "fingers.json.incomplete.v1",
				source: "legacy/ts/packages/ai/src/utils/streaming-json.ts (StreamingJsonParser)",
				cases: INCOMPLETE.map(({ input, source }) => ({ input, ...valueOf(settled(input, input), input), source })),
			},
		],
		[
			"json/suite.json",
			{
				format: "fingers.json.incomplete.v1",
				source: SUITE,
				upstream: suite.source,
				license: suite.license,
				skipped_not_utf8: skipped,
				cases: documents,
			},
		],
		[
			"json/arguments-streamed.json",
			{
				format: "fingers.json.streamed.v1",
				source: "legacy/ts/packages/ai/src/utils/streaming-json.ts (ToolCallArgumentsStream)",
				cases: STREAMED.map(streamed),
			},
		],
		[
			"json/arguments-final.json",
			{
				format: "fingers.json.final.v1",
				source: "legacy/ts/packages/ai/src/utils/json-parse.ts (parseToolCallArguments)",
				cases: ARGUMENTS.map(({ input, source }) => ({ input, ...finished(parseToolCallArguments(input)), source })),
			},
		],
		[
			"json/repair.json",
			{
				format: "fingers.json.repair.v1",
				source: "legacy/ts/packages/ai/src/utils/json-parse.ts (repairJson)",
				cases: REPAIRS.map(({ input, source }) => ({ input, output: repairJson(input), source })),
			},
		],
		[
			"json/surrogates.json",
			{
				format: "fingers.json.surrogates.v1",
				source: "legacy/ts/packages/ai/src/utils/sanitize-unicode.ts (sanitizeSurrogates)",
				cases: SURROGATE_TEXTS.map(({ input, source }) => ({ input, output: sanitizeSurrogates(input), source })),
			},
		],
	];
}
