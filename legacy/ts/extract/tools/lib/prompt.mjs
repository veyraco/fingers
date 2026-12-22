// conformance/prompt: the system prompt for fixed inputs, and the patches that change it in a running conversation.

import { getSystemMessageText, renderSystemMessageUpdate } from "@veyraco/fingers-ai";
import * as tools from "../../../packages/coding-agent/src/core/tools/index.ts";
import {
	buildSystemPrompt,
	buildSystemPromptState,
	diffSystemPromptSections,
} from "../../../packages/coding-agent/src/core/system-prompt.ts";
import { outcome, plain, recordFolder } from "./files.mjs";
import { unfold } from "./text.mjs";

/** The options of a vector; "builtin_tools" stands for the snippets and guidelines the tools contribute themselves. */
function optionsOf({ builtin_tools: builtin, ...options }) {
	if (!builtin) return options;
	const definitions = tools.createAllToolDefinitions(options.cwd);
	const toolSnippets = { ...options.toolSnippets };
	const toolGuidelines = { ...options.toolGuidelines };
	for (const name of options.selectedTools) {
		const definition = definitions[name];
		if (definition?.promptSnippet) toolSnippets[name] = definition.promptSnippet;
		if (definition?.promptGuidelines) toolGuidelines[name] = definition.promptGuidelines;
	}
	return { ...options, toolSnippets, toolGuidelines };
}

/** system-prompt.json: the sections in order and the text a provider gets. */
async function recordSystemPrompt({ options }) {
	const given = optionsOf(unfold(options));
	const state = await outcome(() => buildSystemPromptState(given));
	if (state.error !== undefined) return state;
	return { ...state.result, text: plain(buildSystemPrompt(given)) };
}

/**
 * patches.json: the sections that differ between two prompts (null removes one) and the message that tells the model.
 * "previous" and "current" are prompt options, or sections written out.
 */
function recordPatch({ previous, current }) {
	const sectionsOf = (side) => side.sections_only ?? buildSystemPromptState(optionsOf(side)).sections;
	const patch = diffSystemPromptSections(sectionsOf(unfold(previous)), sectionsOf(unfold(current)));
	if (patch === undefined) return null;
	const message = { role: "system", content: "", sections: patch, timestamp: 0 };
	return {
		sections: plain(patch),
		update: plain(renderSystemMessageUpdate(message)),
		leading: plain(getSystemMessageText(message)),
	};
}

/** tools.json: what each built-in tool tells the model about itself. */
function recordToolText({ tool }) {
	const { name, description, parameters, promptSnippet, promptGuidelines } =
		tools.createAllToolDefinitions("/workspace")[tool];
	return plain({ name, description, parameters, snippet: promptSnippet, guidelines: promptGuidelines ?? [] });
}

export function recordPrompt(folder) {
	return recordFolder(folder, {
		"patches.json": recordPatch,
		"system-prompt.json": recordSystemPrompt,
		"tools.json": recordToolText,
	});
}
