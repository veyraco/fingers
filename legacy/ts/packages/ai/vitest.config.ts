import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";
import { integrationSetupFile } from "../../vitest.integration.ts";

const telemetrySrcIndex = fileURLToPath(new URL("../telemetry/src/index.ts", import.meta.url));

export default defineConfig({
	test: {
		globals: true,
		environment: "node",
		testTimeout: 30000, // 30 seconds for API calls
		reporters: process.env.GITHUB_ACTIONS ? ["dot", "github-actions"] : ["dot"],
		silent: "passed-only",
		// Live provider and local model server suites are off unless VEYRA_RUN_INTEGRATION=1.
		setupFiles: [integrationSetupFile],
	},
	resolve: {
		alias: [{ find: /^@veyraco\/fingers-telemetry$/, replacement: telemetrySrcIndex }],
		// Workspace packages without a build (fingers-schema) resolve to their source.
		conditions: ["source"],
	},
	ssr: { resolve: { conditions: ["source"] } },
});