// Plain JSON values, and the text of a recorded file.

import { isDeepStrictEqual } from "node:util";

/** Whether `value` survives JSON unchanged. -0, NaN, undefined, bigint and class instances do not. */
export function isPlainJson(value) {
	try {
		const text = JSON.stringify(value);
		return text !== undefined && isDeepStrictEqual(JSON.parse(text), value);
	} catch {
		return false; // a bigint
	}
}

/** `value` without undefined members, which JSON drops anyway; throws when anything else would change. */
export function plain(value, label) {
	const text = JSON.stringify(value);
	const copy = text === undefined ? undefined : JSON.parse(text);
	if (text === undefined || !isDeepStrictEqual(copy, dropUndefined(value))) {
		throw new Error(`${label}: the value has no JSON form`);
	}
	return copy;
}

function dropUndefined(value) {
	if (Array.isArray(value)) return value.map(dropUndefined);
	if (typeof value !== "object" || value === null) return value;
	const copy = {};
	for (const [key, member] of Object.entries(value)) {
		if (member === undefined) continue;
		Object.defineProperty(copy, key, { value: dropUndefined(member), enumerable: true, configurable: true, writable: true });
	}
	return copy;
}

const WIDTH = 116;

/** Readable, stable JSON: a value that fits on a line stays on it. Key order is the order of creation. */
export function toText(value, label) {
	return `${format(plain(value, label), 0, 0)}\n`;
}

function format(value, depth, used) {
	const flat = inline(value);
	if (typeof value !== "object" || value === null || depth * 2 + used + flat.length <= WIDTH) return flat;
	const inner = "  ".repeat(depth + 1);
	const outer = "  ".repeat(depth);
	if (Array.isArray(value)) {
		return `[\n${value.map((item) => inner + format(item, depth + 1, 1)).join(",\n")}\n${outer}]`;
	}
	const members = Object.entries(value).map(([key, member]) => {
		const name = `${JSON.stringify(key)}: `;
		return inner + name + format(member, depth + 1, name.length + 1);
	});
	return `{\n${members.join(",\n")}\n${outer}}`;
}

function inline(value) {
	if (Array.isArray(value)) return `[${value.map(inline).join(", ")}]`;
	if (typeof value !== "object" || value === null) return JSON.stringify(value);
	const members = Object.entries(value).map(([key, member]) => `${JSON.stringify(key)}: ${inline(member)}`);
	return members.length === 0 ? "{}" : `{ ${members.join(", ")} }`;
}
