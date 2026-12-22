// Records corpus A (conformance/loop) from the frozen TypeScript code.
//
//   node legacy/ts/extract/loop/run.mjs [--check] <output folder>
//
// It plays every committed scenario through the legacy loop and writes the file again with what it recorded. The
// scenario itself is the input and is never changed. A scenario without a deviation gets the recording as `expect`.
// One with a deviation keeps its `expect`, which is what the engine must do, and gets the recording as `legacy`.
// The same scenario gives the same bytes: no time, no random value, no version of the runner is recorded.
//
// A scenario that cannot be played makes the run fail. With `--check`, so does a file that differs from the
// committed one. Nothing here opens a connection or reads a key: the model is the legacy faux provider.
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { isDeepStrictEqual } from "node:util";
import { formatScenario } from "./format.mjs";

const args = process.argv.slice(2);
const check = args.includes("--check");
const target = args.find((argument) => !argument.startsWith("--"));
if (target === undefined) {
	console.error("usage: run.mjs [--check] <output folder>");
	process.exit(2);
}

// Applies the source aliases of the legacy workspace, so that nothing needs a build.
await import("../../packages/coding-agent/src/experimental/source-resolver.ts");
const { record } = await import("./recording.mjs");

const source = fileURLToPath(new URL("../../../../conformance/loop/", import.meta.url));
const output = join(target, "loop");
mkdirSync(output, { recursive: true });

const names = readdirSync(source).filter((name) => name.endsWith(".json")).sort();
let failed = 0;
let same = 0;
for (const name of names) {
	const committed = readFileSync(join(source, name), "utf8");
	const scenario = JSON.parse(committed);
	try {
		const recorded = await record(scenario);
		if (scenario.deviation === null) {
			scenario.expect = recorded;
		} else {
			if (isDeepStrictEqual(scenario.expect, recorded)) {
				throw new Error(`the legacy loop already does what ${scenario.deviation} asks for`);
			}
			scenario.legacy = recorded;
		}
	} catch (error) {
		failed++;
		console.error(`failed: ${name}: ${error.message}`);
	}
	const text = formatScenario(scenario);
	if (text === committed) same++;
	else console.log(`different: loop/${name}`);
	writeFileSync(join(output, name), text);
}
console.log(
	`loop: ${names.length} scenarios recorded, ${same} equal to the committed ones, ${names.length - same} different, ${failed} failed`,
);
process.exit(failed > 0 || (check && same !== names.length) ? 1 : 0);
