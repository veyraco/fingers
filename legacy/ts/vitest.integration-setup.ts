// Runs in every test worker before the test files load (see vitest.integration.ts).
import { integrationCredentialNames, integrationTestsEnabled } from "./vitest.integration.ts";

if (!integrationTestsEnabled) {
	for (const name of integrationCredentialNames(process.env)) delete process.env[name];
	process.env.FINGERS_NO_LOCAL_LLM = "1";
}
