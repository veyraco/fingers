// The folders a vector runs in: /workspace is the working directory of the tools, /outside holds what lies outside
// of it, and /outside/home is the home folder. Real, fixed paths, because tool results and error messages name them.
//
// Invariants: createRoots() refuses to touch a folder that already exists, and only roots it created are emptied or
// removed. Every vector starts from empty roots.

import { execFileSync } from "node:child_process";
import {
	chmodSync,
	existsSync,
	lstatSync,
	mkdirSync,
	readdirSync,
	readFileSync,
	readlinkSync,
	rmSync,
	symlinkSync,
	writeFileSync,
} from "node:fs";
import { userInfo } from "node:os";
import { dirname, join, resolve } from "node:path";
import { foldBytes, unfold } from "./text.mjs";

export const WORKSPACE = "/workspace";
const OUTSIDE = "/outside";
const HOME = "/outside/home";
const ROOTS = [WORKSPACE, OUTSIDE];

export function createRoots() {
	for (const root of ROOTS) {
		if (existsSync(root)) throw new Error(`${root} exists already; the recorder needs a machine of its own`);
	}
	const { uid, gid } = userInfo();
	for (const root of ROOTS) {
		execFileSync("sudo", ["mkdir", root]);
		execFileSync("sudo", ["chown", `${uid}:${gid}`, root]);
	}
}

export function removeRoots() {
	execFileSync("sudo", ["rm", "-rf", "--one-file-system", ...ROOTS]);
}

function emptyRoots() {
	execFileSync("chmod", ["-R", "u+rwX", ...ROOTS]);
	for (const root of ROOTS) {
		for (const name of readdirSync(root)) rmSync(join(root, name), { recursive: true, force: true });
	}
	mkdirSync(HOME);
}

function writeEntry(name, value) {
	const path = resolve(WORKSPACE, name);
	mkdirSync(dirname(path), { recursive: true });
	if (typeof value === "string" || Buffer.isBuffer(value)) {
		writeFileSync(path, value);
		return;
	}
	if (value !== null && value.symlink !== undefined) {
		symlinkSync(value.symlink, path);
		return;
	}
	if (name.endsWith("/")) mkdirSync(path, { recursive: true });
	else writeFileSync(path, value.content ?? "");
	return value?.mode === undefined ? undefined : () => chmodSync(path, Number.parseInt(value.mode, 8));
}

/** Empties the roots and creates the entries of a vector's "tree" (conformance/tools/README.md, "Tree"). */
export function buildTree(tree = {}) {
	emptyRoots();
	const modes = [];
	for (const [name, written] of Object.entries(tree)) {
		const value = unfold(written);
		if (value !== null && typeof value === "object" && value.from !== undefined) {
			for (let n = value.from; n <= value.to; n++) {
				writeEntry(name.split("{n}").join(String(n)), value.content.split("{n}").join(String(n)));
			}
			continue;
		}
		const setMode = writeEntry(name, value);
		if (setMode) modes.push(setMode);
	}
	// Last, so that a folder without write permission can still be filled.
	for (const setMode of modes) setMode();
}

/** Path to content of every file and link below the roots, paths inside /workspace relative to it. */
export function readTree() {
	const found = new Map();
	const visit = (folder) => {
		let names;
		try {
			names = readdirSync(folder);
		} catch {
			return;
		}
		for (const name of names.sort()) {
			const path = join(folder, name);
			const shown = path.startsWith(`${WORKSPACE}/`) ? path.slice(WORKSPACE.length + 1) : path;
			const stat = lstatSync(path);
			if (stat.isDirectory()) visit(path);
			else if (stat.isSymbolicLink()) found.set(shown, { symlink: readlinkSync(path) });
			else {
				try {
					found.set(shown, foldBytes(readFileSync(path)));
				} catch {
					found.set(shown, { unreadable: true });
				}
			}
		}
	};
	for (const root of ROOTS) visit(root);
	return found;
}

/** What changed between two readTree() results: path to new content, null for a file that is gone. */
export function changes(before, after) {
	const changed = {};
	for (const path of [...new Set([...before.keys(), ...after.keys()])].sort()) {
		if (JSON.stringify(before.get(path)) === JSON.stringify(after.get(path))) continue;
		changed[path] = after.get(path) ?? null;
	}
	return changed;
}
