// Records coercion and validation of tool arguments.

import { compile } from "@veyraco/fingers-schema";
import { formats } from "@veyraco/fingers-schema/formats";
import { validateToolArguments } from "../../../packages/ai/src/utils/validation.ts";
import { COERCIONS, GRID_SCHEMAS, GRID_VALUES, VALIDATIONS } from "../cases/schema.mjs";
import { engineFreeError } from "./engine-text.mjs";
import { isPlainJson, plain } from "./plain.mjs";
import { typeboxCases } from "./typebox-cases.mjs";

const COERCE = "legacy/ts/packages/schema/src/coerce.ts";

/** The value after coercion, and what the check then says about it. */
function parsed(schema, value, label) {
	const validator = compile(structuredClone(schema), { formats, coerce: true, unresolvedRefs: "reject" });
	const before = JSON.stringify(value);
	const coerced = validator.coerce(value);
	const errors = validator.errors(coerced);
	if (JSON.stringify(value) !== before) throw new Error(`${label}: the input was modified`);
	return {
		coerced: plain(coerced, label),
		valid: errors.length === 0,
		...(errors.length === 0 ? {} : { errors: errors.map(({ path, keyword, message }) => ({ path, keyword, message })) }),
	};
}

function validated({ name, about, source, schema, arguments: value, arguments_error }) {
	const tool = { name: "echo", description: "Echo tool", parameters: structuredClone(schema) };
	const call = {
		type: "toolCall",
		id: "call_1",
		name: "echo",
		arguments: value,
		...(arguments_error === undefined ? {} : { argumentsError: arguments_error }),
	};
	const input = { name, about, source, schema, arguments: value, arguments_error };
	try {
		return { ...input, result: plain(validateToolArguments(tool, call), name) };
	} catch (error) {
		// The failing paths are the lines "  - path: message" between the first line and the received arguments.
		const report = error.message.split("\n\nReceived arguments:")[0];
		const paths = [...report.matchAll(/^ {2}- (.*?): /gm)].map((match) => match[1]);
		return { ...input, failing_paths: paths, error: engineFreeError(error.message) };
	}
}

/** The schema as JSON, or undefined when it uses a type or a value JSON Schema does not have. */
function schemaText(schema) {
	let plainSchema = true;
	const text = JSON.stringify(schema, (key, member) => {
		if (typeof member === "function" || typeof member === "bigint" || typeof member === "symbol") {
			plainSchema = false;
			return null;
		}
		if (key === "type" && ["bigint", "symbol", "undefined", "void", "function", "constructor"].includes(member)) plainSchema = false;
		return member;
	});
	return plainSchema ? text : undefined;
}

export async function recordSchema() {
	const names = new Set();
	for (const { name } of [...COERCIONS, ...VALIDATIONS]) {
		if (names.has(name)) throw new Error(`two schema cases are called ${name}`);
		names.add(name);
	}

	const { results, conversions } = await typeboxCases();
	const conversionCases = [];
	const counts = new Map();
	let withoutJson = 0;
	for (const { test, schema, value, result } of conversions) {
		// TypeBox's schemas are JSON Schema with hidden marks of the library, which the text of the schema drops.
		const text = schemaText(schema);
		if (!isPlainJson(value) || !isPlainJson(result) || text === undefined) {
			withoutJson++;
			continue;
		}
		const count = (counts.get(test) ?? 0) + 1;
		counts.set(test, count);
		conversionCases.push({ name: count === 1 ? test : `${test} (${count})`, schema: JSON.parse(text), value, converted: result });
	}
	console.log(
		`typebox test: ${results.passed} passed, ${results.skipped} skipped by the legacy test, ${conversionCases.length} conversions kept, ${withoutJson} without a JSON form`,
	);

	return [
		[
			"schema/convert.json",
			{
				format: "fingers.schema.convert.v1",
				source: "legacy/ts/packages/schema/test/coerce-typebox.test.ts",
				upstream: "TypeBox 1.3.27, tests of Value.Convert, MIT License, Copyright (c) Haydn Paterson",
				code: `${COERCE} (Coercer.convertOnly)`,
				cases: conversionCases,
			},
		],
		[
			"schema/coerce.json",
			{
				format: "fingers.schema.coerce.v1",
				source: COERCE,
				cases: COERCIONS.map((item) => ({ ...item, ...parsed(item.schema, item.value, item.name) })),
			},
		],
		[
			"schema/coerce-grid.json",
			{
				format: "fingers.schema.grid.v1",
				source: COERCE,
				tables: GRID_SCHEMAS.map((schema) => ({
					schema,
					cases: GRID_VALUES.map((value) => ({ value, ...parsed(schema, value, JSON.stringify([schema, value])) })),
				})),
			},
		],
		[
			"schema/validate.json",
			{
				format: "fingers.schema.validate.v1",
				source: "legacy/ts/packages/ai/src/utils/validation.ts (validateToolArguments)",
				cases: VALIDATIONS.map(validated),
			},
		],
	];
}
