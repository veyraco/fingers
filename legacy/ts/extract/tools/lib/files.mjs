// Reads the vector files of one folder of the corpus and fills in what the legacy code answers.

import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { foldAll } from "./text.mjs";

/** A result as JSON data: no undefined, no class instances, long texts folded. */
export function plain(value) {
	return value === undefined ? null : foldAll(JSON.parse(JSON.stringify(value)));
}

/** One line for each vector that could not be recorded; the run fails when there is one. */
export const failures = [];

/**
 * Records every *.json file of `folder`. `recorders` maps the name of a file to the function that answers one of its
 * vectors; a file without a recorder, a recorder without a file and a repeated id are errors, so no vector can stay
 * unchecked.
 */
export async function recordFolder(folder, recorders) {
	const names = readdirSync(folder)
		.filter((name) => name.endsWith(".json"))
		.sort();
	for (const name of Object.keys(recorders)) if (!names.includes(name)) throw new Error(`${name} is missing`);
	const files = [];
	for (const name of names) {
		const record = recorders[name];
		if (record === undefined) throw new Error(`${name} has no recorder`);
		const file = JSON.parse(readFileSync(join(folder, name), "utf8"));
		const ids = new Set();
		const vectors = [];
		for (const vector of file.vectors) {
			if (ids.has(vector.id)) throw new Error(`${name}: the id ${vector.id} is used twice`);
			ids.add(vector.id);
			const { expect: wanted, legacy: _old, ...input } = vector;
			let expected;
			try {
				expected = await record(structuredClone(input));
			} catch (error) {
				failures.push(`${name}: ${vector.id}: ${error.stack}`);
				vectors.push(vector);
				continue;
			}
			// With a deviation, "expect" is what the port must do and stays; the recording goes to "legacy".
			if (input.deviation === undefined) vectors.push({ ...input, expect: expected });
			else if (wanted !== undefined) vectors.push({ ...input, expect: wanted, legacy: expected });
			else throw new Error(`${name}: ${vector.id} has a deviation but no "expect"`);
		}
		files.push({ path: name, value: { ...file, vectors }, count: vectors.length });
	}
	return files;
}

/** The result of `call()`, or the message of what it throws, as an expectation. */
export async function outcome(call) {
	try {
		return { result: plain(await call()) };
	} catch (error) {
		return { error: plain(error.message) };
	}
}
