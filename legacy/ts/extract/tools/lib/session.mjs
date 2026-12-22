// conformance/session: session files of versions 1 to 3, what opening them writes back, and what the model is given.
//
// Each case is a folder. case.json (what the case shows, and the leaves to project) and session.jsonl are written by
// hand; opened.jsonl and expect.json are recorded.

import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { convertToLlm } from "../../../packages/coding-agent/src/core/messages.ts";
import { buildSessionProjection, SessionManager } from "../../../packages/coding-agent/src/core/session-manager.ts";
import { outcome, plain } from "./files.mjs";
import { toText } from "./text.mjs";
import { buildTree, WORKSPACE } from "./workspace.mjs";

/**
 * Version 1 has no entry ids; opening the file gives each entry a random one. They are replaced by 00000001,
 * 00000002, ... in the order of the file, so the links between entries stay visible.
 */
function withFixedIds(opened, source) {
	const known = new Set([...source.matchAll(/"id":"([^"]*)"/g)].map(([, id]) => id));
	let text = opened;
	let next = 1;
	for (const line of opened.split("\n")) {
		if (line === "") continue;
		let entry;
		try {
			entry = JSON.parse(line);
		} catch {
			// Opening a current file leaves a damaged line where it is.
			continue;
		}
		const { type, id } = entry;
		if (type === "session" || typeof id !== "string" || known.has(id)) continue;
		text = text.split(id).join(String(next++).padStart(8, "0"));
	}
	return text;
}

function projection(manager, leaf) {
	const branch = buildSessionProjection(manager.getEntries(), leaf);
	return {
		leaf: leaf ?? null,
		thinking_level: branch.thinkingLevel,
		model: plain(branch.model),
		entries: branch.entries.map(({ sourceEntry, messages }) => ({ id: sourceEntry.id, messages: messages.length })),
		messages: plain(branch.messages),
		model_messages: plain(convertToLlm(branch.messages)),
	};
}

export async function recordSession(folder) {
	const files = [];
	const cases = readdirSync(folder, { withFileTypes: true })
		.filter((entry) => entry.isDirectory())
		.map((entry) => entry.name)
		.sort();
	for (const name of cases) {
		const { leaves } = JSON.parse(readFileSync(join(folder, name, "case.json"), "utf8"));
		const source = readFileSync(join(folder, name, "session.jsonl"), "utf8");
		buildTree({ "session.jsonl": source });
		const path = join(WORKSPACE, "session.jsonl");
		const opened = await outcome(() => {
			SessionManager.open(path);
		});
		if (opened.error !== undefined) {
			files.push({ path: `${name}/expect.json`, value: { error: opened.error }, count: 1 });
			continue;
		}
		const text = withFixedIds(readFileSync(path, "utf8"), source);
		files.push({ path: `${name}/opened.jsonl`, value: text, count: 0 });
		// Read the file with the fixed ids again: the projection then names them too.
		writeFileSync(path, text);
		const manager = SessionManager.open(path);
		const expected = {
			session_id: manager.getSessionId(),
			cwd: manager.getCwd(),
			leaf: manager.getLeafId(),
			name: manager.getSessionName() ?? null,
			projections: [undefined, ...(leaves ?? [])].map((leaf) => projection(manager, leaf)),
		};
		files.push({ path: `${name}/expect.json`, value: expected, count: 1 });
	}
	return files;
}
