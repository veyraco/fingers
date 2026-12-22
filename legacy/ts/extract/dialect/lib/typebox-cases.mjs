// Runs the legacy test of the conversion rules (packages/schema/test/coerce-typebox.test.ts) and keeps every
// conversion it makes: schema, value and result. The test's own expectations are checked while it runs.
//
// The test file imports `vitest` and the Coercer; both are replaced here by the shims in this folder.

import { registerHooks } from "node:module";
import { pathToFileURL, fileURLToPath } from "node:url";

const TEST = new URL("../../../packages/schema/test/coerce-typebox.test.ts", import.meta.url);

export async function typeboxCases() {
	const hooks = registerHooks({
		resolve(specifier, context, next) {
			if (context.parentURL === TEST.href) {
				if (specifier === "vitest") return next(new URL("./vitest-shim.mjs", import.meta.url).href, context);
				if (specifier === "../src/coerce.ts") return next(new URL("./coercer-shim.mjs", import.meta.url).href, context);
			}
			return next(specifier, context);
		},
	});
	try {
		await import(pathToFileURL(fileURLToPath(TEST)).href);
	} finally {
		hooks.deregister();
	}
	const { results } = await import("./vitest-shim.mjs");
	const { conversions } = await import("./coercer-shim.mjs");
	return { results, conversions };
}
