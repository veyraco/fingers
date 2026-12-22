// conformance/tools: the seven file and shell tools, and the pure functions below them.

import { readFileSync } from "node:fs";
import { stripAnsi, splitIncompleteAnsiSuffix } from "../../../packages/coding-agent/src/utils/ansi.ts";
import { createAllToolDefinitions } from "../../../packages/coding-agent/src/core/tools/index.ts";
import { OutputAccumulator } from "../../../packages/coding-agent/src/core/tools/output-accumulator.ts";
import { resolveReadPathAsync, resolveToCwd } from "../../../packages/coding-agent/src/core/tools/path-utils.ts";
import * as truncate from "../../../packages/coding-agent/src/core/tools/truncate.ts";
import {
	checkManagedToolPaths,
	preparePathPolicy,
} from "../../../packages/coding-agent/src/modes/rpc/managed/path-policy.ts";
import { outcome, plain, recordFolder } from "./files.mjs";
import { fold, foldBytes, unfold } from "./text.mjs";
import { buildTree, changes, readTree, WORKSPACE } from "./workspace.mjs";

/** The random name of a file that holds a full output. */
const FULL_OUTPUT = /\/[^\s\]]*\/fingers-(?:bash|output)-[0-9a-f-]+\.log/g;
const FULL_OUTPUT_NAME = "<full-output>";

export function withoutRandomNames(text) {
	return text.replace(FULL_OUTPUT, FULL_OUTPUT_NAME);
}

/** The counters of a truncation; its content is the text of the result already. */
function counters({ content: _content, ...rest }) {
	return rest;
}

/** The file a line of a grep result belongs to. */
function fileOfLine(line) {
	return /^(.*?)[:-]\d+[:-] /.exec(line)?.[1] ?? "";
}

/**
 * The text of a search result in the order the vector declares. ripgrep and fd work on several files at once, so the
 * order of the files in a result is free, and which of them a limit leaves out is free too:
 *
 * - "files": the lines of one file stay together and in order; recorded with the files sorted;
 * - "lines": every line is one file; recorded sorted;
 * - "any": a limit cuts the list; only the number of lines and the notice are recorded.
 *
 * A result with a free order whose vector does not say so would not reproduce, so that is an error.
 */
function ordered(name, text, order) {
	const cut = text.indexOf("\n\n[");
	const lines = (cut === -1 ? text : text.slice(0, cut)).split("\n");
	const notice = cut === -1 ? "" : text.slice(cut);
	if (order === "any") return { lines: lines.length, notice: notice.trimStart() };
	if (order === "lines") return { text: fold(lines.sort().join("\n") + notice) };
	if (order === "files") {
		// Array.sort is stable: the lines of one file keep their order.
		const byFile = lines
			.map((line) => ({ line, file: fileOfLine(line) }))
			.sort((a, b) => (a.file < b.file ? -1 : a.file > b.file ? 1 : 0));
		return { text: fold(byFile.map(({ line }) => line).join("\n") + notice) };
	}
	const several = name === "find" ? lines.length > 1 : name === "grep" && new Set(lines.map(fileOfLine)).size > 1;
	if (several) throw new Error("the result names several files: the vector needs an order");
	return { text: fold(text) };
}

async function recordTool(name, { tree, args, order, abort_after_ms: abortAfter }) {
	buildTree(tree);
	const before = readTree();
	const tool = createAllToolDefinitions(WORKSPACE)[name];
	const given = unfold(args);
	const prepared = tool.prepareArguments ? tool.prepareArguments(structuredClone(given)) : given;
	const signal = abortAfter === undefined ? undefined : AbortSignal.timeout(abortAfter);

	let result;
	try {
		result = await tool.execute("call", prepared, signal, undefined, undefined);
	} catch (error) {
		// What a tool throws becomes the text of an error result.
		result = { isError: true, content: [{ type: "text", text: error.message }] };
	}
	const texts = result.content.filter((block) => block.type === "text");
	if (texts.length !== 1) throw new Error("the result does not have one text block");

	const expected = {};
	if (JSON.stringify(prepared) !== JSON.stringify(given)) expected.prepared = plain(prepared);
	expected.is_error = result.isError === true;
	const text = withoutRandomNames(texts[0].text);
	Object.assign(expected, expected.is_error ? { text: fold(text) } : ordered(name, text, order));
	if (result.details) {
		const { truncation, fullOutputPath, ...rest } = result.details;
		expected.details = plain({ ...rest, truncation: truncation && counters(truncation) });
		if (fullOutputPath) expected.full_output = foldBytes(readFileSync(fullOutputPath));
	}
	const image = result.content.find((block) => block.type === "image");
	if (image) {
		const source = Object.values(tree).map(unfold).find(Buffer.isBuffer);
		expected.image = { mime_type: image.mimeType, same_bytes: source.equals(Buffer.from(image.data, "base64")) };
	}
	const changed = changes(before, readTree());
	if (Object.keys(changed).length > 0) expected.changes = changed;
	return expected;
}

/** truncate.json: pure functions of core/tools/truncate.ts, by name. */
function recordTruncate({ call, args }) {
	return outcome(() => truncate[call](...unfold(args)));
}

/** output.json: chunks of bytes in, the snapshot at the end out. */
async function recordOutput({ options, chunks, read_full: readFull }) {
	const output = new OutputAccumulator({
		maxLines: options?.max_lines,
		maxBytes: options?.max_bytes,
		tempFilePrefix: "fingers-output",
	});
	for (const chunk of unfold(chunks)) output.append(Buffer.from(chunk));
	output.finish();
	const snapshot = output.snapshot({ persistIfTruncated: true });
	await output.closeTempFile();
	const expected = {
		content: fold(snapshot.content),
		truncation: counters(snapshot.truncation),
		last_line_bytes: output.getLastLineBytes(),
		file_written: snapshot.fullOutputPath !== undefined,
	};
	if (readFull !== undefined) expected.full = plain(await output.readFullOutput(readFull));
	return expected;
}

/** ansi.json: escape sequences removed from a text, and the unfinished one held back at its end. */
function recordAnsi({ text }) {
	const given = unfold(text);
	return { stripped: plain(stripAnsi(given)), split: plain(splitIncompleteAnsiSuffix(given)) };
}

/** paths.json: what a path argument names, for every tool and for read with its file name fallbacks. */
async function recordPath({ tree, path, cwd }) {
	buildTree(tree);
	const from = cwd ?? WORKSPACE;
	return {
		tool: await outcome(() => resolveToCwd(path, from)),
		read: await outcome(() => resolveReadPathAsync(path, from)),
	};
}

/** policy.json: the gate of managed mode for the paths of a call. */
async function recordPolicy({ tree, policy, tool, input }) {
	buildTree(tree);
	const prepared = await outcome(() =>
		preparePathPolicy({ workspaceRoot: policy.workspace, protectedPaths: policy.protected }),
	);
	if (prepared.error !== undefined) return { policy_error: prepared.error };
	return { refusal: await checkManagedToolPaths(tool, input, prepared.result) };
}

export function recordTools(folder) {
	const recorders = {
		"ansi.json": recordAnsi,
		"output.json": recordOutput,
		"paths.json": recordPath,
		"policy.json": recordPolicy,
		"truncate.json": recordTruncate,
	};
	for (const name of ["bash", "edit", "find", "grep", "ls", "read", "write"]) {
		recorders[`${name}.json`] = (vector) => recordTool(name, vector);
	}
	return recordFolder(folder, recorders);
}
