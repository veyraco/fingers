import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { loadPinned } from "../catalog/sources/pinned.ts";

const directories: string[] = [];

function pinnedFile(contents?: unknown): string {
	const directory = mkdtempSync(join(tmpdir(), "fingers-pinned-sources-"));
	directories.push(directory);
	const path = join(directory, "upstream.json");
	if (contents !== undefined) writeFileSync(path, JSON.stringify(contents));
	return path;
}

afterEach(() => {
	vi.unstubAllGlobals();
	for (const directory of directories.splice(0)) rmSync(directory, { recursive: true, force: true });
});

async function readJson(url: string): Promise<any> {
	const response = await fetch(url);
	if (!response.ok) throw new Error(`${url} returned ${response.status}`);
	return response.json();
}

describe("pinned upstream catalog sources", () => {
	it("answers fetch from the pinned file without the network, then restores fetch", async () => {
		const live = vi.fn(async () => {
			throw new Error("network used");
		});
		vi.stubGlobal("fetch", live);
		const path = pinnedFile({ "https://catalog.test/a.json": { a: { id: "a" } } });

		const pinned = await loadPinned({ mode: "replay", path }, () => readJson("https://catalog.test/a.json"));
		pinned.save();

		expect(pinned.value).toEqual({ a: { id: "a" } });
		expect(live).not.toHaveBeenCalled();
		expect(globalThis.fetch).toBe(live);
		expect(JSON.parse(readFileSync(path, "utf8"))).toEqual({ "https://catalog.test/a.json": { a: { id: "a" } } });
	});

	it("fails on a URL that is not pinned", async () => {
		const path = pinnedFile({});
		await expect(loadPinned({ mode: "replay", path }, () => readJson("https://catalog.test/b.json"))).rejects.toThrow(
			/https:\/\/catalog\.test\/b\.json is not in .*refresh:models/,
		);
	});

	it("records the responses, keeping only the top-level entries that were read", async () => {
		const upstream: Record<string, unknown> = {
			"https://catalog.test/providers.json": { used: { models: 1 }, checked: { models: 2 }, unused: { models: 3 } },
			"https://catalog.test/list.json": { data: [{ id: "x" }, { id: "y" }] },
		};
		vi.stubGlobal("fetch", async (input: string) => Response.json(upstream[input]));
		const path = pinnedFile();

		const pinned = await loadPinned({ mode: "record", path }, async () => ({
			providers: await readJson("https://catalog.test/providers.json"),
			list: await readJson("https://catalog.test/list.json"),
		}));
		// Reads after the load (as the catalog build does) still count.
		expect(pinned.value.providers.used).toEqual({ models: 1 });
		expect("checked" in pinned.value.providers).toBe(true);
		expect(pinned.value.list.data).toHaveLength(2);
		pinned.save();

		expect(JSON.parse(readFileSync(path, "utf8"))).toEqual({
			"https://catalog.test/list.json": { data: [{ id: "x" }, { id: "y" }] },
			"https://catalog.test/providers.json": { used: { models: 1 }, checked: { models: 2 } },
		});
	});

	it("keeps every entry of a response whose keys were listed", async () => {
		vi.stubGlobal("fetch", async () => Response.json({ a: 1, b: 2 }));
		const path = pinnedFile();

		const pinned = await loadPinned({ mode: "record", path }, () => readJson("https://catalog.test/all.json"));
		expect(Object.keys(pinned.value)).toEqual(["a", "b"]);
		pinned.save();

		expect(JSON.parse(readFileSync(path, "utf8"))).toEqual({ "https://catalog.test/all.json": { a: 1, b: 2 } });
	});
});
