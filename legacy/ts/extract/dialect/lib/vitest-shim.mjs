// The part of vitest that coerce-typebox.test.ts uses. Tests run at once, in file order.

import { deepEqual, strictEqual } from "node:assert/strict";
import { isDeepStrictEqual } from "node:util";

const suites = [];
let test;

export const results = { passed: 0, skipped: 0 };

/** The name of the test that runs now, with its suites. */
export function currentTest() {
	return test;
}

export function describe(name, body) {
	suites.push(name);
	try {
		body();
	} finally {
		suites.pop();
	}
}

export function it(name, body) {
	test = [...suites, name].join(" > ");
	try {
		const pending = body();
		if (pending !== undefined) throw new Error(`${test}: the shim runs no asynchronous test`);
		results.passed++;
	} finally {
		test = undefined;
	}
}
it.skip = () => {
	results.skipped++;
};

export function expect(actual) {
	return {
		toBe: (expected) => strictEqual(actual, expected, test),
		toEqual: (expected) => {
			// vitest's toEqual ignores members that are undefined; -0 and 0 differ in both.
			if (!isDeepStrictEqual(actual, expected)) deepEqual(definedOnly(actual), definedOnly(expected), test);
		},
	};
}

function definedOnly(value) {
	if (Array.isArray(value)) return value.map(definedOnly);
	if (typeof value !== "object" || value === null) return value;
	return Object.fromEntries(
		Object.entries(value)
			.filter(([, member]) => member !== undefined)
			.map(([key, member]) => [key, definedOnly(member)]),
	);
}
