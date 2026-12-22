import { fileURLToPath } from "node:url";

/**
 * Integration tests are off by default, locally and in CI: only build, typecheck, lint and unit tests run.
 * VEYRA_RUN_INTEGRATION=1 turns them back on.
 *
 * An integration test reaches outside the repository: a real model or provider (credentials from the environment or
 * from ~/.fingers/agent/auth.json), a local model server (Ollama, LM Studio, llama.cpp) or a real browser. Those
 * suites already skip themselves when their credential, server or browser is missing; with integration off,
 * `integrationSetupFile` runs in every test worker before the test files load and takes those away, so the suites
 * report skipped even on a machine that has keys. The real-browser suites check VEYRA_RUN_INTEGRATION themselves.
 */
export const integrationTestsEnabled = process.env.VEYRA_RUN_INTEGRATION === "1";

/** Vitest setup file that turns the integration tests off unless VEYRA_RUN_INTEGRATION=1. */
export const integrationSetupFile = fileURLToPath(new URL("./vitest.integration-setup.ts", import.meta.url));

// Provider credentials that turn a live suite on (packages/ai/src/env-api-keys.ts and the test credential helpers).
const credentialSuffix = /(_API_KEY|_AUTH_TOKEN|_OAUTH_TOKEN|_GITHUB_TOKEN)$/;
const credentialNames = new Set([
	"HF_TOKEN",
	"GH_TOKEN",
	"GITHUB_TOKEN",
	"ANTHROPIC_IDENTITY_TOKEN_FILE",
	"ANTHROPIC_FEDERATION_RULE_ID",
	"ANTHROPIC_SERVICE_ACCOUNT_ID",
	"ANTHROPIC_VERTEX_PROJECT_ID",
	"AWS_PROFILE",
	"AWS_ACCESS_KEY_ID",
	"AWS_SECRET_ACCESS_KEY",
	"AWS_SESSION_TOKEN",
	"AWS_BEARER_TOKEN_BEDROCK",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
	"AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_WEB_IDENTITY_TOKEN_FILE",
	"AZURE_OPENAI_BASE_URL",
	"AZURE_OPENAI_RESOURCE_NAME",
	"CLOUDFLARE_ACCOUNT_ID",
	"CLOUDFLARE_GATEWAY_ID",
	"GOOGLE_APPLICATION_CREDENTIALS",
	"GOOGLE_CLOUD_PROJECT",
	"GCLOUD_PROJECT",
	"GOOGLE_CLOUD_LOCATION",
]);

/** Names in `env` that would let a test reach a real model or provider. */
export function integrationCredentialNames(env: NodeJS.ProcessEnv): string[] {
	return Object.keys(env).filter((name) => credentialSuffix.test(name) || credentialNames.has(name));
}
