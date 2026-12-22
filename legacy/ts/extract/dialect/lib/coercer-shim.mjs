// The legacy Coercer, with a note of every conversion the running test asks for.

import { Coercer as LegacyCoercer } from "../../../packages/schema/src/coerce.ts";
import { currentTest } from "./vitest-shim.mjs";

export const conversions = [];

export class Coercer extends LegacyCoercer {
	#schema;

	constructor(compiler, schema) {
		super(compiler, schema);
		this.#schema = schema;
	}

	convertOnly(value) {
		const result = super.convertOnly(value);
		conversions.push({ test: currentTest(), schema: this.#schema, value, result });
		return result;
	}
}
