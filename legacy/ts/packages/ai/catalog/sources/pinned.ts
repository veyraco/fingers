import { readFileSync, writeFileSync } from "node:fs";

/**
 * The upstream catalog responses pinned in the repository (`catalog/upstream.json`), so a build, the typecheck and the
 * tests produce the same model data on every machine and never depend on a live catalog. Only the explicit refresh
 * (`npm run refresh:models`, also run by the release scripts) downloads the upstream catalogs again and rewrites the
 * pinned file.
 */
export type PinnedSources = { mode: "replay"; path: string } | { mode: "record"; path: string };

type PinnedResponses = Record<string, unknown>;

/** Which top-level keys of a recorded object response the generator read; `all` once it listed the keys. */
interface KeyUse {
	all: boolean;
	keys: Set<string>;
}

export interface PinnedLoad<T> {
	value: T;
	/**
	 * Record mode: write the responses to the pinned file. Top-level entries of an object response that the generator
	 * never read (models.dev lists hundreds of providers Fingers does not ship) are left out. Call it after the catalog
	 * is built, so every read counts. Replay mode: nothing to do.
	 */
	save(): void;
}

function requestUrl(input: Parameters<typeof fetch>[0]): string {
	if (typeof input === "string") return input;
	if (input instanceof URL) return input.href;
	return input.url;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** Wrap an object response so the top-level keys the generator reads are recorded. */
function trackKeys(body: Record<string, unknown>, use: KeyUse): Record<string, unknown> {
	return new Proxy(body, {
		get(target, key, receiver) {
			if (typeof key === "string") use.keys.add(key);
			return Reflect.get(target, key, receiver);
		},
		has(target, key) {
			if (typeof key === "string") use.keys.add(key);
			return Reflect.has(target, key);
		},
		getOwnPropertyDescriptor(target, key) {
			if (typeof key === "string") use.keys.add(key);
			return Reflect.getOwnPropertyDescriptor(target, key);
		},
		ownKeys(target) {
			use.all = true;
			return Reflect.ownKeys(target);
		},
	});
}

/** Run `load` with `fetch` answered from the pinned file (replay) or with every response recorded (record). */
export async function loadPinned<T>(pinned: PinnedSources, load: () => Promise<T>): Promise<PinnedLoad<T>> {
	const liveFetch = globalThis.fetch;
	const recorded = new Map<string, { body: unknown; use: KeyUse }>();

	if (pinned.mode === "replay") {
		const responses = JSON.parse(readFileSync(pinned.path, "utf8")) as PinnedResponses;
		console.log(`Reading the upstream catalogs pinned in ${pinned.path} (no network)`);
		globalThis.fetch = async (input) => {
			const url = requestUrl(input);
			if (!Object.hasOwn(responses, url)) {
				throw new Error(`${url} is not in ${pinned.path}; run \`npm run refresh:models\` to download it`);
			}
			return Response.json(responses[url]);
		};
	} else {
		globalThis.fetch = async (input, init) => {
			const response = await liveFetch(input, init);
			if (!response.ok) return response;
			const body: unknown = await response.json();
			const use: KeyUse = { all: !isPlainObject(body) || "data" in body, keys: new Set() };
			recorded.set(requestUrl(input), { body, use });
			const value = isPlainObject(body) && !use.all ? trackKeys(body, use) : body;
			return { ok: true, status: response.status, json: async () => value } as Response;
		};
	}

	let value: T;
	try {
		value = await load();
	} finally {
		globalThis.fetch = liveFetch;
	}

	return {
		value,
		save() {
			if (pinned.mode !== "record") return;
			const responses: PinnedResponses = {};
			for (const url of [...recorded.keys()].sort()) {
				const { body, use } = recorded.get(url)!;
				responses[url] =
					use.all || !isPlainObject(body)
						? body
						: Object.fromEntries(Object.entries(body).filter(([key]) => use.keys.has(key)));
			}
			writeFileSync(pinned.path, `${JSON.stringify(responses, null, "\t")}\n`);
			console.log(`Pinned ${recorded.size} upstream responses in ${pinned.path}`);
		},
	};
}
