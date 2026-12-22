// conformance/context: where a conversation is compacted, what the summary call is asked, and the token
// saving steps before it.

import { readFileSync, rmSync } from "node:fs";
import { convertToLlm } from "../../../packages/coding-agent/src/core/messages.ts";
import {
	compact,
	DEFAULT_COMPACTION_SETTINGS,
	estimateContextTokens,
	estimateTokens,
	findCutPoint,
	prepareCompaction,
} from "../../../packages/coding-agent/src/core/compaction/compaction.ts";
import {
	generateBranchSummary,
	prepareBranchEntries,
} from "../../../packages/coding-agent/src/core/compaction/branch-summarization.ts";
import { computeFileLists, serializeConversation } from "../../../packages/coding-agent/src/core/compaction/utils.ts";
import * as saving from "../../../ee/src/token-saving/context.ts";
import { ReadCache } from "../../../ee/src/token-saving/read-cache.ts";
import { blendedPrice, routeModel, routingLine, routingSaving } from "../../../ee/src/token-saving/routing.ts";
import { isErrorLine, trimToolOutput } from "../../../ee/src/token-saving/trim.ts";
import { outcome, plain, recordFolder } from "./files.mjs";
import { fold, foldBytes, unfold } from "./text.mjs";
import { withoutRandomNames } from "./tools.mjs";

const MODEL = {
	id: "test-model",
	name: "Test model",
	api: "anthropic-messages",
	provider: "anthropic",
	baseUrl: "https://api.example.com",
	reasoning: true,
	input: ["text"],
	cost: { input: 1, output: 1, cacheRead: 1, cacheWrite: 1 },
	contextWindow: 200000,
	maxTokens: 32000,
};

const USAGE = {
	input: 100,
	output: 10,
	cacheRead: 0,
	cacheWrite: 0,
	totalTokens: 110,
	cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
};

const settingsOf = (settings) => ({ ...DEFAULT_COMPACTION_SETTINGS, ...settings });

/** The text a summary call would be given for these messages. */
const asSummaryInput = (messages) => fold(serializeConversation(convertToLlm(messages)));

/** estimates.json: tokens per message and of the whole context. */
function recordEstimate({ messages }) {
	const given = unfold(messages);
	return { messages: given.map(estimateTokens), context: plain(estimateContextTokens(given)) };
}

function preparation(entries, settings) {
	const prepared = prepareCompaction(entries, settingsOf(settings));
	if (prepared === undefined) return null;
	return {
		first_kept_entry_id: prepared.firstKeptEntryId,
		is_split_turn: prepared.isSplitTurn,
		tokens_before: prepared.tokensBefore,
		previous_summary: prepared.previousSummary ?? null,
		summarized: asSummaryInput(prepared.messagesToSummarize),
		turn_prefix: asSummaryInput(prepared.turnPrefixMessages),
		files: plain(computeFileLists(prepared.fileOps)),
	};
}

/** cut-points.json: where a branch of a session is cut, on its raw entries and as a prepared compaction. */
function recordCutPoint({ entries, settings, range }) {
	const given = unfold(entries);
	const [start, end] = range ?? [0, given.length];
	return {
		cut: plain(findCutPoint(given, start, end, settingsOf(settings).keepRecentTokens)),
		preparation: preparation(given, settings),
	};
}

/** A provider that notes each request and answers with the next reply of the vector. */
function scripted(replies, requests) {
	const left = [...replies];
	return async (_model, context, options) => {
		const message = (part) => (typeof part === "string" ? part : part.map((block) => block.text).join("\n"));
		requests.push({
			messages: context.messages.map(({ role, content }) => ({ role, text: fold(message(content)) })),
			cache_retention: options.cacheRetention,
			reasoning: options.reasoning ?? null,
		});
		const reply = left.shift();
		if (reply === undefined) throw new Error("the vector has no reply left");
		const { text, tool_call: toolCall, stop_reason: stopReason, error } = reply;
		return {
			result: async () => ({
				role: "assistant",
				content: toolCall
					? [{ type: "toolCall", id: "call-1", name: toolCall, arguments: {} }]
					: [{ type: "text", text: text ?? "" }],
				api: MODEL.api,
				provider: MODEL.provider,
				model: MODEL.id,
				usage: USAGE,
				stopReason: stopReason ?? "stop",
				...(error ? { errorMessage: error } : {}),
				timestamp: 0,
			}),
		};
	};
}

/** summaries.json: the requests of a compaction or of a left branch, and the summary that is stored. */
async function recordSummary({ kind, entries, settings, instructions, replace_instructions: replace, thinking, replies }) {
	const given = unfold(entries);
	const requests = [];
	const streamFn = scripted(replies, requests);
	const prepared = kind === "compaction" ? prepareCompaction(given, settingsOf(settings)) : undefined;
	if (kind === "compaction" && prepared === undefined) throw new Error("there is nothing to compact");
	const result = await outcome(async () => {
		if (kind === "branch") {
			const { usage: _usage, ...summary } = await generateBranchSummary(given, {
				model: { ...MODEL, contextWindow: settings?.contextWindow ?? MODEL.contextWindow },
				signal: new AbortController().signal,
				customInstructions: instructions,
				replaceInstructions: replace,
				thinkingLevel: thinking,
				streamFn,
			});
			return summary;
		}
		const { usage: _usage, ...summary } = await compact(
			prepared,
			MODEL,
			undefined,
			undefined,
			instructions,
			undefined,
			thinking,
			streamFn,
		);
		return summary;
	});
	return { requests, ...result };
}

/** branches.json: which entries of a left branch fit the budget of its summary. */
function recordBranch({ entries, budget }) {
	const { messages, fileOps, totalTokens } = prepareBranchEntries(unfold(entries), budget);
	return {
		messages: messages.length,
		total_tokens: totalTokens,
		summarized: asSummaryInput(messages),
		files: plain(computeFileLists(fileOps)),
	};
}

/** prune.json: the old tool results replaced by a note at the end of a turn. */
function recordPrune({ view }) {
	const given = unfold(view);
	const limit = saving.compactionLimit(given);
	return {
		limit,
		minimum_batch: saving.minimumBatchTokens(limit),
		pruned: saving.planPrune(given).map(({ edit, savedTokens }) => ({
			target_id: edit.targetId,
			note: edit.content[0].text,
			saved_tokens: savedTokens,
		})),
	};
}

/** savings.json: what a compaction is expected to save, and the lines shown before and after it. */
function recordSaving({ preview, outcome: measured }) {
	const estimate = preview && saving.estimateCompactionSaving(preview);
	const expected = {};
	if (preview) {
		expected.summary_tokens = saving.expectedSummaryTokens(preview);
		expected.saving = estimate;
		expected.before = saving.compactionEstimateLine(preview);
	}
	if (measured) expected.after = saving.compactionOutcomeLine(measured, estimate);
	return expected;
}

/** trim.json: a long shell output cut to its error lines and its tail. */
function recordTrim({ result }) {
	const given = unfold(result);
	const trimmed = trimToolOutput({ toolCallId: "call-1", input: {}, isError: false, cwd: "/workspace", nested: false, ...given });
	if (trimmed === undefined) return null;
	const expected = {
		text: fold(withoutRandomNames(trimmed.change.content[0].text)),
		saved_tokens: trimmed.savedTokens,
		kept_lines: trimmed.keptLines,
		total_lines: trimmed.totalLines,
	};
	if (given.details?.fullOutputPath === undefined) {
		expected.full_output = foldBytes(readFileSync(trimmed.fullOutputPath));
		rmSync(trimmed.fullOutputPath);
	}
	return expected;
}

/** error-lines.json: which lines of a shell output count as a report of a problem. */
function recordErrorLine({ line }) {
	return isErrorLine(line);
}

/** read-cache.json: a sequence of reads and changes; for every read the note that replaces it, or null. */
async function recordReadCache({ steps }) {
	let stat;
	const cache = new ReadCache({
		stat: async () => {
			if (stat === null) throw new Error("no such file");
			return { mtimeMs: stat.mtime_ms, size: stat.size, isFile: () => stat.is_file ?? true };
		},
	});
	const answers = [];
	for (const step of steps) {
		if (step.forget !== undefined) cache.forgetFile(step.forget);
		else if (step.clear) cache.clear();
		else {
			stat = step.stat;
			const { path, input, text, content, is_error: isError, nested } = unfold(step.read);
			const hit = await cache.onRead({
				toolName: "read",
				toolCallId: "call",
				nested: nested ?? false,
				input,
				content: content ?? [{ type: "text", text }],
				isError: isError ?? false,
				cwd: "/workspace",
				path,
			});
			answers.push(hit === undefined ? null : { note: hit.change.content[0].text, saved_tokens: hit.savedTokens });
		}
	}
	return answers;
}

/** routing.json: the cheaper model a sub-task runs on, or the line that reports one. */
function recordRoute({ request, outcome: routed }) {
	if (routed) return { saving: routingSaving(routed), line: routingLine(routed) };
	return { price: blendedPrice(request.current), choice: plain(routeModel(request)) };
}

export function recordContext(folder) {
	return recordFolder(folder, {
		"branches.json": recordBranch,
		"cut-points.json": recordCutPoint,
		"error-lines.json": recordErrorLine,
		"estimates.json": recordEstimate,
		"prune.json": recordPrune,
		"read-cache.json": recordReadCache,
		"routing.json": recordRoute,
		"savings.json": recordSaving,
		"summaries.json": recordSummary,
		"trim.json": recordTrim,
	});
}
