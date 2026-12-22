// Makes the machine of the workflow ready: the programs the legacy tools start, and the generated model catalog that
// the compaction code imports. Both lie outside the corpus.

import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import { join } from "node:path";

/**
 * The versions the committed results were recorded with: the packages of Ubuntu 24.04. Another version may order or
 * decode differently, so it is an error, not a surprise in a vector.
 */
const PROGRAMS = [
	{ name: "ripgrep", commands: ["rg"], version: "ripgrep 14.1.0" },
	{ name: "fd-find", commands: ["fd", "fdfind"], version: "fdfind 9.0.0" },
];

function versionOf(command) {
	try {
		return execFileSync(command, ["--version"], { encoding: "utf8" }).split("\n")[0].trim();
	} catch {
		return undefined;
	}
}

function installPrograms() {
	const missing = PROGRAMS.filter(({ commands }) => !commands.some(versionOf)).map(({ name }) => name);
	if (missing.length > 0) {
		execFileSync("sudo", ["apt-get", "update", "-qq"], { stdio: "inherit" });
		execFileSync("sudo", ["apt-get", "install", "-y", "-qq", "--no-install-recommends", ...missing], {
			stdio: "inherit",
		});
	}
	for (const { name, commands, version } of PROGRAMS) {
		// The first command that exists is the one the legacy code starts.
		const found = commands.map(versionOf).find((text) => text !== undefined);
		console.log(`${name}: ${found}`);
		if (!found?.startsWith(version)) throw new Error(`the results were recorded with ${version}`);
	}
}

export function prepareMachine(legacy) {
	installPrograms();
	// Offline: it is generated from a file of the frozen tree, into a folder Git ignores.
	if (!existsSync(join(legacy, "packages/ai/src/providers/data"))) {
		execFileSync("npm", ["run", "--silent", "hydrate:model-data"], {
			cwd: legacy,
			stdio: ["ignore", "ignore", "inherit"],
		});
	}
}
