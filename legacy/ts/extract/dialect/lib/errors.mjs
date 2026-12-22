// Records the class of every error text: context overflow, worth a new attempt, or final.

import { isContextOverflow, isRecoverableLength } from "../../../packages/ai/src/utils/overflow.ts";
import { retryProviderRequest } from "../../../packages/ai/src/utils/provider-retry.ts";
import { isRetryableAssistantError, retryDelayMs } from "../../../packages/ai/src/utils/retry.ts";
import { ERROR_TEXTS, FINISHED_ANSWERS, HTTP_FAILURES, RETRY_DELAYS } from "../cases/errors.mjs";

function answer({ provider = "example", stopReason, errorMessage, input = 0, cacheRead = 0, output = 0 }) {
	return { role: "assistant", content: [], provider, stopReason, errorMessage, usage: { input, cacheRead, output, cacheWrite: 0 } };
}

function classify({ text, provider }) {
	const message = answer({ provider, stopReason: "error", errorMessage: text });
	const overflow = isContextOverflow(message);
	const retryable = isRetryableAssistantError(message);
	// Callers handle overflow first (packages/ai/src/utils/retry.ts, isRetryableAssistantError).
	return { class: overflow ? "overflow" : retryable ? "retry" : "final", overflow, retryable };
}

/** What the legacy code does after one failed request: a second one, or which error it reports. */
async function afterFailure({ status, headers, max_delay_ms }) {
	let requests = 0;
	let waited;
	const failure = Object.assign(new Error("failed"), { status, headers: new Headers(headers) });
	// The wait itself is not of interest: a timer that fires at once keeps its length.
	const { setTimeout: original } = globalThis;
	globalThis.setTimeout = (run, ms) => {
		waited = ms;
		return original(run, 0);
	};
	try {
		await retryProviderRequest(
			async () => {
				requests++;
				throw failure;
			},
			{ maxRetries: 1, maxRetryDelayMs: max_delay_ms },
		);
	} catch (error) {
		const asked = headers?.["retry-after"] !== undefined || headers?.["retry-after-ms"] !== undefined;
		return {
			retry: requests === 2,
			// Without a wish of the server the wait has a random part.
			...(requests === 2 && asked ? { wait_ms: waited } : {}),
			...(error === failure ? {} : { error: error.message }),
		};
	} finally {
		globalThis.setTimeout = original;
	}
	throw new Error("a request that always fails did not fail");
}

export async function recordErrors() {
	const seen = new Set();
	const texts = ERROR_TEXTS.map((item) => {
		const key = JSON.stringify([item.text, item.provider]);
		if (seen.has(key)) throw new Error(`the error text is there twice: ${item.text}`);
		seen.add(key);
		return { text: item.text, provider: item.provider, ...classify(item), source: item.source };
	});
	const finished = FINISHED_ANSWERS.map((item) => ({
		...item,
		overflow: isContextOverflow(answer(item), item.window),
		recoverable: item.wanted === undefined ? undefined : isRecoverableLength(answer(item), item.wanted),
	}));
	const http = [];
	for (const item of HTTP_FAILURES) http.push({ ...item, ...(await afterFailure(item)) });
	const delays = RETRY_DELAYS.map((item) => ({
		...item,
		delays_ms: Array.from({ length: item.attempts }, (_, index) =>
			retryDelayMs({ baseDelayMs: item.base_ms, maxAgentDelayMs: item.max_ms }, index + 1),
		),
	}));
	return [
		[
			"dialect/errors.json",
			{
				format: "fingers.dialect.errors.v1",
				source: [
					"legacy/ts/packages/ai/src/utils/overflow.ts",
					"legacy/ts/packages/ai/src/utils/retry.ts",
					"legacy/ts/packages/ai/src/utils/provider-retry.ts",
				],
				texts,
				finished_answers: finished,
				http_failures: http,
				retry_delays: delays,
			},
		],
	];
}
