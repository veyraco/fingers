/**
 * Open core: the MIT core and the ee gate. See types.ts for the contract with `ee/`.
 */
export {
	cachedEntitlement,
	EE_OFFLINE_GRACE_MS,
	type EntitlementSource,
	entitlementAfterLookup,
	resolveEntitlement,
} from "./entitlement.ts";
export { coreOnlyText, formatFeatureList, parseEeCommand } from "./features.ts";
export { EditionGate, eeFeatureState } from "./gate.ts";
export { eeModuleCandidates, loadEeModule } from "./loader.ts";
export { EditionToolHooks, editionToolHooks, savingsLedger } from "./tool-hooks.ts";
export {
	EE_API_VERSION,
	EE_FEATURE_IDS,
	type EeCompactionOutcome,
	type EeCompactionPreview,
	type EeContextEntry,
	type EeContextView,
	type EeEntitlement,
	type EeFeatureId,
	type EeFeatureState,
	type EeModule,
	type EeToolHooks,
	type EeToolResult,
	SIGNED_OUT,
	VEYRA_TIERS,
	type VeyraTier,
} from "./types.ts";
