// Records corpus B (conformance/dialect, conformance/json, conformance/schema) from the frozen TypeScript code.
//
//   node legacy/ts/extract/dialect/run.mjs [--check] <output folder>
//
// See README.md in this folder. Nothing here opens a connection or reads a key.

import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repository = resolve(here, "../../../..");
const CONDITION = "--conditions=source";

const args = process.argv.slice(2);
const check = args.includes("--check");
const target = args.find((argument) => !argument.startsWith("--"));
if (target === undefined) {
	console.error("usage: run.mjs [--check] <output folder>");
	process.exit(2);
}

if (!process.execArgv.includes(CONDITION)) {
	// The packages of the legacy tree resolve to their sources only under this condition. The child also starts with
	// an empty environment, because the legacy code reads provider keys and cache settings from it.
	const child = spawnSync(
		process.execPath,
		[CONDITION, "--disable-warning=ExperimentalWarning", fileURLToPath(import.meta.url), ...args],
		{ stdio: "inherit", env: { PATH: process.env.PATH ?? "" } },
	);
	process.exit(child.status ?? 1);
}

const { recordRequests } = await import("./lib/requests.mjs");
const { recordStreams } = await import("./lib/streams.mjs");
const { recordErrors } = await import("./lib/errors.mjs");
const { recordJson } = await import("./lib/json-tables.mjs");
const { recordSchema } = await import("./lib/schema-tables.mjs");
const { toText } = await import("./lib/plain.mjs");

/** Path below conformance/ to the value of the file. */
const files = new Map();
for (const record of [recordRequests, recordStreams, recordErrors, recordJson, recordSchema]) {
	for (const [path, value] of await record()) {
		if (files.has(path)) throw new Error(`two records write ${path}`);
		files.set(path, toText(value, path));
	}
}

let same = 0;
const missing = [];
const different = [];
for (const [path, text] of files) {
	if (text.includes("test-key")) throw new Error(`${path} holds the key of the request`);
	const output = join(resolve(target), path);
	mkdirSync(dirname(output), { recursive: true });
	// Read the committed file first: the output folder may be conformance/ itself.
	const committed = join(repository, "conformance", path);
	if (!existsSync(committed)) missing.push(path);
	else if (readFileSync(committed, "utf8") === text) same++;
	else different.push(path);
	writeFileSync(output, text);
}

// A committed file that no record writes any more is stale, or was written by hand.
const unrecorded = [];
for (const folder of ["dialect", "json", "schema"]) {
	for (const name of readdirSync(join(repository, "conformance", folder), { recursive: true })) {
		const path = `${folder}/${name}`;
		// Written by hand for the engine where it deviates (DV-17, DV-18); no recorder makes these.
		if (path.startsWith("dialect/engine/")) continue;
		if (path.endsWith(".json") && !files.has(path)) unrecorded.push(path);
	}
}

for (const path of missing) console.log(`not committed: ${path}`);
for (const path of different) console.log(`different: ${path}`);
for (const path of unrecorded.sort()) console.log(`not recorded: ${path}`);
console.log(`dialect: ${files.size} files recorded, ${same} equal to the committed ones, ${different.length} different, ${missing.length} not committed, ${unrecorded.length} not recorded`);
if (check && (same !== files.size || unrecorded.length > 0)) process.exit(1);
