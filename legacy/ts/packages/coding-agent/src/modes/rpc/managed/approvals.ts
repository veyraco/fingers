/**
 * Approvals in managed mode: which tool calls need a decision (`tools.approval`, one policy or rules per kind and
 * per built-in tool; an MCP server's `approval`), the `approval_request` sent to the host, and the host's
 * `approval_response`.
 */
import { randomBytes } from "node:crypto";
import { commandAllowPattern, commandMatchesPattern, commandShellOf } from "../../../core/command-allow-list.ts";

export type ApprovalMode = "never" | "write_tools" | "always";
type BuiltinApprovalKind = "command" | "file_write" | "network" | "other";
/**
 * `configure.tools.approval`: one policy for every built-in tool, or rules (`approval_rules` capability). A built-in
 * call's policy is `tools[name]`, else `kinds[kind]`, else `default` (`write_tools`). The object form never enables or
 * disables a tool.
 */
export type BuiltinApproval =
	| ApprovalMode
	| {
			default?: ApprovalMode;
			kinds?: Partial<Record<BuiltinApprovalKind, "never" | "always">>;
			tools?: Record<string, ApprovalMode>;
	  };
type ApprovalKind = "command" | "file_write" | "mcp_tool" | "network" | "other";
type ApprovalDecision = "allow_once" | "allow_always" | "deny" | "expired" | "cancelled";

interface ManagedToolDescriptor {
	/** `builtin` or the MCP server name from `configure.mcp_servers`. */
	server: string;
	name: string;
	kind: ApprovalKind;
}

interface ApprovalOutcome {
	decision: ApprovalDecision;
	reason?: string;
	editedArguments?: Record<string, unknown>;
	decidedBy?: { type: string; id?: string };
}

const COMMAND_TOOLS = new Set(["bash", "powershell"]);
const FILE_WRITE_TOOLS = new Set(["edit", "write"]);
/** Browser actions that can reach the network (navigate, or page script a click, typing or evaluate runs). */
const BROWSER_NETWORK_ACTIONS = new Set(["navigate", "click", "type", "evaluate"]);

function mcpPrefix(server: string): string {
	return `mcp__${server.replace(/[^A-Za-z0-9_]/g, "_")}__`;
}

export function describeManagedTool(
	toolName: string,
	mcpServers: readonly string[],
	args: Record<string, unknown> = {},
): ManagedToolDescriptor {
	if (COMMAND_TOOLS.has(toolName)) return { server: "builtin", name: toolName, kind: "command" };
	if (toolName === "browser") {
		const network = BROWSER_NETWORK_ACTIONS.has(String(args.action));
		return { server: "builtin", name: toolName, kind: network ? "network" : "other" };
	}
	if (FILE_WRITE_TOOLS.has(toolName)) return { server: "builtin", name: toolName, kind: "file_write" };
	if (toolName.startsWith("mcp__")) {
		const server = [...mcpServers]
			.sort((a, b) => b.length - a.length)
			.find((name) => toolName.startsWith(mcpPrefix(name)));
		if (server) return { server, name: toolName.slice(mcpPrefix(server).length), kind: "mcp_tool" };
	}
	return { server: "builtin", name: toolName, kind: "other" };
}

export function approvalNeed(tool: ManagedToolDescriptor, mode: ApprovalMode): { required: boolean; reason: string } {
	if (mode === "never") return { required: false, reason: "" };
	if (mode === "always") return { required: true, reason: "Every tool call needs approval" };
	switch (tool.kind) {
		case "command":
			return { required: true, reason: "Not in your allow list" };
		case "file_write":
		case "mcp_tool":
			return { required: true, reason: "Write tool" };
		case "network":
			return { required: true, reason: "Network access" };
		default:
			return { required: false, reason: "" };
	}
}

/** Why a call of this kind asks when a `kinds` rule says `always`. */
const KIND_RULE_REASONS: Record<BuiltinApprovalKind, string> = {
	command: "Commands need approval",
	file_write: "File writes need approval",
	network: "Network access needs approval",
	other: "This tool needs approval",
};

/** The policy of `tools.approval` for calls no rule covers, and for an MCP server without its own `approval`. */
export function defaultApprovalMode(approval: BuiltinApproval | undefined): ApprovalMode {
	return typeof approval === "object" ? (approval.default ?? "write_tools") : (approval ?? "write_tools");
}

/**
 * Whether a tool call needs approval: an MCP tool by its server's `approval` (else the default policy), a built-in
 * tool by `tools[name]`, else `kinds[kind]`, else the default policy.
 */
export function toolApprovalNeed(
	tool: ManagedToolDescriptor,
	approval: BuiltinApproval | undefined,
	serverMode: ApprovalMode | undefined,
): { required: boolean; reason: string } {
	if (tool.kind === "mcp_tool") return approvalNeed(tool, serverMode ?? defaultApprovalMode(approval));
	if (typeof approval !== "object") return approvalNeed(tool, approval ?? "write_tools");
	const toolMode = approval.tools && Object.hasOwn(approval.tools, tool.name) ? approval.tools[tool.name] : undefined;
	if (toolMode === "always") return { required: true, reason: "This tool needs approval" };
	if (toolMode) return approvalNeed(tool, toolMode);
	const kindMode = approval.kinds?.[tool.kind];
	if (kindMode === "always") return { required: true, reason: KIND_RULE_REASONS[tool.kind] };
	if (kindMode === "never") return { required: false, reason: "" };
	return approvalNeed(tool, approval.default ?? "write_tools");
}

function commandOf(args: Record<string, unknown>): string {
	return typeof args.command === "string" ? args.command : "";
}

function firstLabel(args: Record<string, unknown>): string | undefined {
	for (const value of Object.values(args)) {
		if (typeof value === "string" && value.trim() && value.length <= 80) return value.trim();
	}
	return undefined;
}

function truncate(text: string, max: number): string {
	return text.length <= max ? text : `${text.slice(0, max - 1)}…`;
}

export function approvalSummary(tool: ManagedToolDescriptor, args: Record<string, unknown>): string {
	switch (tool.kind) {
		case "command":
			return truncate(typeof args.command === "string" ? args.command : tool.name, 400);
		case "file_write":
			return truncate(`${tool.name} ${typeof args.path === "string" ? args.path : ""}`.trim(), 400);
		case "mcp_tool": {
			const label = firstLabel(args);
			return truncate(`${tool.server}: ${tool.name}${label ? ` ${label}` : ""}`, 400);
		}
		case "network":
			return truncate(browserSummary(tool.name, args), 400);
		default:
			return truncate(tool.name, 400);
	}
}

function browserSummary(name: string, args: Record<string, unknown>): string {
	const action = typeof args.action === "string" ? args.action : "";
	const text = (key: string) => (typeof args[key] === "string" ? (args[key] as string) : "");
	switch (action) {
		case "navigate":
			return `${name} navigate ${text("url")}`;
		case "click":
			return `${name} click ${text("selector")}`;
		case "type":
			return `${name} type ${text("selector")}: ${text("text")}${args.submit === true ? " (Enter)" : ""}`;
		case "evaluate":
			return `${name} evaluate ${text("expression")}`;
		default:
			return `${name} ${action}`.trim();
	}
}

/** The host of a navigation URL for `allow_always` (any path and port on that host). */
function urlHost(value: unknown): string {
	try {
		return new URL(String(value)).hostname.toLowerCase();
	} catch {
		return "";
	}
}

/** What `allow_always` adds to the allow list, so matching calls run without asking. */
export function allowAlwaysPattern(tool: ManagedToolDescriptor, args: Record<string, unknown>): string {
	switch (tool.kind) {
		case "command":
			return commandAllowPattern(commandOf(args)) || tool.name;
		case "file_write":
			return `${tool.name}:${typeof args.path === "string" ? args.path : ""}`;
		case "mcp_tool":
			return `${tool.server}/${tool.name}`;
		case "network":
			return args.action === "navigate"
				? `${tool.name} navigate ${urlHost(args.url)}`
				: `${tool.name} ${String(args.action ?? "")}`.trim();
		default:
			return tool.name;
	}
}

function patternMatches(
	pattern: string,
	tool: ManagedToolDescriptor,
	args: Record<string, unknown>,
	shellPath: string | undefined,
): boolean {
	if (tool.kind !== "command") return pattern === allowAlwaysPattern(tool, args);
	// A chained or redirected command (or PowerShell code in an argument) could run anything after an
	// allowed prefix, and a shell that quotes unlike bash (shellPath) is not parsed: always ask.
	return commandMatchesPattern(pattern, commandOf(args), commandShellOf(tool.name, shellPath));
}

interface PendingApproval {
	resolve: (outcome: ApprovalOutcome) => void;
	timer: ReturnType<typeof setTimeout>;
	/** The sub-agent that asks; undefined for the main agent. */
	agentId?: string;
	/** Detach from the asker's abort signal. */
	release?: () => void;
}

interface ApprovalBrokerOptions {
	emit: (record: Record<string, unknown>) => void;
	timeoutMs: number;
	newId?: () => string;
	now?: () => number;
	warn?: (msg: string, fields?: Record<string, unknown>) => void;
	/** The `shellPath` setting the bash tool runs commands with; a non-POSIX shell matches no allow pattern. */
	shellPath?: () => string | undefined;
}

export class ApprovalBroker {
	private readonly options: ApprovalBrokerOptions;
	private readonly pending = new Map<string, PendingApproval>();
	private readonly allowList: Array<{ server: string; kind: ApprovalKind; pattern: string }> = [];

	constructor(options: ApprovalBrokerOptions) {
		this.options = options;
	}

	get pendingCount(): number {
		return this.pending.size;
	}

	isAllowed(tool: ManagedToolDescriptor, args: Record<string, unknown>): boolean {
		const shellPath = this.options.shellPath?.();
		return this.allowList.some(
			(entry) =>
				entry.server === tool.server &&
				entry.kind === tool.kind &&
				patternMatches(entry.pattern, tool, args, shellPath),
		);
	}

	request(input: {
		toolCallId: string;
		tool: ManagedToolDescriptor;
		args: Record<string, unknown>;
		reason: string;
		agentId?: string;
		/** Aborted when the asker stops (a sub-agent stopped or rolled back): the request resolves `cancelled`. */
		signal?: AbortSignal;
	}): Promise<ApprovalOutcome> {
		const id = this.options.newId?.() ?? `apr_${randomBytes(6).toString("hex")}`;
		const now = this.options.now?.() ?? Date.now();
		const pattern = allowAlwaysPattern(input.tool, input.args);
		if (input.signal?.aborted) return Promise.resolve({ decision: "cancelled" });
		return new Promise<ApprovalOutcome>((resolve) => {
			const timer = setTimeout(() => this.settle(id, { decision: "expired" }), this.options.timeoutMs);
			timer.unref?.();
			const onAbort = () => this.settle(id, { decision: "cancelled" });
			input.signal?.addEventListener("abort", onAbort, { once: true });
			this.pending.set(id, {
				timer,
				agentId: input.agentId,
				release: () => input.signal?.removeEventListener("abort", onAbort),
				resolve: (outcome) => {
					if (outcome.decision === "allow_always") {
						this.allowList.push({ server: input.tool.server, kind: input.tool.kind, pattern });
					}
					resolve(outcome);
				},
			});
			this.options.emit({
				type: "approval_request",
				...(input.agentId ? { agent_id: input.agentId } : {}),
				id,
				tool_call_id: input.toolCallId,
				tool: { server: input.tool.server, name: input.tool.name, arguments: input.args },
				kind: input.tool.kind,
				summary: approvalSummary(input.tool, input.args),
				reason: input.reason,
				allow_always_pattern: pattern,
				expires_at: new Date(now + this.options.timeoutMs).toISOString(),
			});
		});
	}

	/** Apply an `approval_response`. False (and a warning) for an unknown or already answered id. */
	respond(message: {
		id: string;
		decision: "allow_once" | "allow_always" | "deny";
		reason?: string;
		edited_arguments?: Record<string, unknown>;
		decided_by?: { type: string; id?: string };
		type?: string;
	}): boolean {
		if (!this.pending.has(message.id)) {
			this.options.warn?.("approval response ignored: no pending request", { approval_id: message.id });
			return false;
		}
		this.settle(message.id, {
			decision: message.decision,
			reason: message.reason,
			editedArguments: message.edited_arguments,
			decidedBy: message.decided_by,
		});
		return true;
	}

	/** Resolve every pending request as `cancelled` (an `abort`, a limit stop, shutdown). */
	cancelAll(): void {
		for (const id of [...this.pending.keys()]) this.settle(id, { decision: "cancelled" });
	}

	/** Resolve the pending requests of one sub-agent as `cancelled` (an `abort` with its `agent_id`). */
	cancelAgent(agentId: string): void {
		for (const [id, pending] of [...this.pending]) {
			if (pending.agentId === agentId) this.settle(id, { decision: "cancelled" });
		}
	}

	private settle(id: string, outcome: ApprovalOutcome): void {
		const pending = this.pending.get(id);
		if (!pending) return;
		this.pending.delete(id);
		clearTimeout(pending.timer);
		pending.release?.();
		this.options.emit({
			type: "approval_resolved",
			...(pending.agentId ? { agent_id: pending.agentId } : {}),
			id,
			decision: outcome.decision,
		});
		pending.resolve(outcome);
	}
}
