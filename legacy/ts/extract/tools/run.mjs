// Records corpus C (conformance/tools, conformance/context, conformance/prompt, conformance/session) from the
// frozen TypeScript code.
//
//   node legacy/ts/extract/tools/run.mjs [--check] <output folder>
//
// See README.md in this folder. Invariants:
//
// - The committed files hold the inputs. The recorder writes what the legacy code does today and never edits an
//   input, so a file that comes back byte for byte equal proves all of its vectors.
// - It writes only to the output folder, to /workspace and to /outside. The last two are created here, on a machine
//   that is thrown away, and removed at the end. It never writes into the corpus.
// - Nothing that depends on the machine is recorded: no time, no random name, no path of the runner. A recorded file
//   that holds one makes the run fail.

import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repository = resolve(here, "../../../..");
const CHILD = "FINGERS_EXTRACT_CHILD";

const args = process.argv.slice(2);
const check = args.includes("--check");
const target = args.find((argument) => !argument.startsWith("--"));
if (target === undefined) {
	console.error("usage: run.mjs [--check] <output folder>");
	process.exit(2);
}

if (process.env[CHILD] === undefined) {
	// The recorder runs commands and creates folders at the root of the file system.
	if (process.env.GITHUB_ACTIONS !== "true") {
		console.error("this recorder runs only in the legacy-extract workflow");
		process.exit(2);
	}
	const output = resolve(target);
	if (`${output}/`.startsWith(`${repository}/`)) {
		console.error("the output folder must lie outside the repository");
		process.exit(2);
	}
	const { prepareMachine } = await import("./lib/machine.mjs");
	const { createRoots, removeRoots } = await import("./lib/workspace.mjs");
	prepareMachine(join(repository, "legacy/ts"));
	createRoots();
	const temporary = mkdtempSync(join(tmpdir(), "extract-"));
	let status;
	try {
		// A fixed environment: the shell tool passes it on, and the legacy code reads settings from it.
		const child = spawnSync(
			process.execPath,
			["--disable-warning=ExperimentalWarning", fileURLToPath(import.meta.url), ...args.filter((a) => a !== target), output],
			{
				stdio: "inherit",
				cwd: "/workspace",
				env: {
					[CHILD]: "1",
					PATH: process.env.PATH ?? "",
					HOME: "/outside/home",
					TMPDIR: temporary,
					LC_ALL: "C.UTF-8",
					TZ: "UTC",
					FINGERS_OFFLINE: "1",
					FINGERS_PACKAGE_DIR: "/opt/fingers",
				},
			},
		);
		status = child.status ?? 1;
	} finally {
		removeRoots();
		rmSync(temporary, { recursive: true, force: true });
	}
	process.exit(status);
}

// Applies the source aliases of the legacy workspace, so that nothing needs a build.
await import("../../packages/coding-agent/src/experimental/source-resolver.ts");
const { recordTools } = await import("./lib/tools.mjs");
const { recordContext } = await import("./lib/context.mjs");
const { recordPrompt } = await import("./lib/prompt.mjs");
const { recordSession } = await import("./lib/session.mjs");
const { failures } = await import("./lib/files.mjs");
const { toText } = await import("./lib/text.mjs");

const corpus = join(repository, "conformance");
const machineNames = [repository, process.env.TMPDIR, "/home/runner"];

let vectors = 0;
let toolVectors = 0;
let files = 0;
const different = [];
for (const [area, record] of [
	["tools", recordTools],
	["context", recordContext],
	["prompt", recordPrompt],
	["session", recordSession],
]) {
	let inArea = 0;
	for (const { path, value, count } of await record(join(corpus, area))) {
		const text = typeof value === "string" ? value : toText(value);
		for (const name of machineNames) {
			if (text.includes(name)) throw new Error(`${area}/${path} names a path of this machine`);
		}
		let committed;
		try {
			committed = readFileSync(join(corpus, area, path), "utf8");
		} catch {
			committed = undefined;
		}
		if (committed !== text) different.push(`${area}/${path}`);
		const output = join(resolve(target), area, path);
		mkdirSync(dirname(output), { recursive: true });
		writeFileSync(output, text);
		files++;
		inArea += count;
	}
	if (area === "tools") toolVectors = inArea;
	vectors += inArea;
	console.log(`${area}: ${inArea} vectors`);
}

for (const failure of failures) console.error(`failed: ${failure}`);
for (const path of different) console.log(`different: ${path}`);
console.log(
	`tools: ${vectors} vectors in ${files} files recorded (${toolVectors} tool vectors), ` +
		`${files - different.length} files equal to the committed ones, ${different.length} different, ${failures.length} vectors failed`,
);
process.exit(failures.length > 0 || (check && different.length > 0) ? 1 : 0);
