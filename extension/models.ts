/**
 * Model roster. Each model is one Antigravity family; upstream only has
 * per-effort ids (`gemini-4-neon-high`) and the relay picks the id from the
 * request's `thinkingLevel`.
 */
import type { ProviderModelConfig } from "@oh-my-pi/pi-coding-agent";
import { relayJson } from "./relay";

const EFFORT_ORDER = ["minimal", "low", "medium", "high", "xhigh", "max"] as const;
type Effort = (typeof EFFORT_ORDER)[number];

const ZERO_COST = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 };

interface FamilySpec {
	id: string;
	name: string;
	contextWindow: number;
	maxTokens: number;
	images: boolean;
	efforts: readonly Effort[];
	defaultEffort: Effort;
}

/**
 * `google-level` makes OMP's stock Google transport send
 * `generationConfig.thinkingConfig.thinkingLevel` (`LOW`/`MEDIUM`/`HIGH`/`xhigh`),
 * which the relay maps to the family's per-effort id. `requiresEffort` because
 * every upstream id is a thinking tier: a thinking-off request is sent at the
 * lowest effort instead of omitting the level.
 */
function toModel(spec: FamilySpec): ProviderModelConfig {
	const thinking = {
		mode: "google-level",
		efforts: spec.efforts,
		defaultLevel: spec.defaultEffort,
		requiresEffort: true,
	} as unknown as ProviderModelConfig["thinking"];
	return {
		id: spec.id,
		name: spec.name,
		api: "google-generative-ai",
		reasoning: true,
		thinking,
		input: spec.images ? ["text", "image"] : ["text"],
		cost: ZERO_COST,
		contextWindow: spec.contextWindow,
		maxTokens: spec.maxTokens,
	};
}

const LMH: readonly Effort[] = ["low", "medium", "high"];
const LMHX: readonly Effort[] = ["low", "medium", "high", "xhigh"];
const M = 1_048_576;

/** Fallback roster: `fetchAvailableModels` as agy 1.5.19 receives it (2026-11-28). */
const FAMILIES: readonly FamilySpec[] = [
	{ id: "gemini-4-neon", name: "Gemini 4 Neon", contextWindow: M, maxTokens: 262_144, images: true, efforts: LMHX, defaultEffort: "high" },
	{ id: "gemini-4-carbon", name: "Gemini 4 Carbon", contextWindow: M, maxTokens: 262_144, images: true, efforts: LMH, defaultEffort: "medium" },
	{ id: "gemini-4-argon", name: "Gemini 4 Argon", contextWindow: M, maxTokens: 65_536, images: true, efforts: LMH, defaultEffort: "medium" },
	{ id: "gemini-4-hydrogen", name: "Gemini 4 Hydrogen", contextWindow: M, maxTokens: 262_144, images: true, efforts: LMHX, defaultEffort: "medium" },
	{ id: "gemini-3.8-flash", name: "Gemini 3.8 Flash", contextWindow: M, maxTokens: 65_536, images: true, efforts: LMH, defaultEffort: "medium" },
	{ id: "claude-opus-5-5", name: "Claude Opus 5.5", contextWindow: 1_000_000, maxTokens: 128_000, images: true, efforts: LMH, defaultEffort: "medium" },
	{ id: "claude-sonnet-5-5", name: "Claude Sonnet 5.5", contextWindow: 1_000_000, maxTokens: 128_000, images: true, efforts: LMH, defaultEffort: "medium" },
	{ id: "gpt-oss-120b", name: "GPT-OSS 120B", contextWindow: 131_072, maxTokens: 32_768, images: false, efforts: ["medium"], defaultEffort: "medium" },
];

export const STATIC_MODELS: ProviderModelConfig[] = FAMILIES.map(toModel);

interface RelayModel {
	id: string;
	name: string;
	efforts: string[];
	defaultEffort: string;
	contextWindow: number;
	maxOutputTokens: number;
	images: boolean;
}

function isRelayModel(value: unknown): value is RelayModel {
	if (typeof value !== "object" || value === null) return false;
	const m = value as Record<string, unknown>;
	return (
		typeof m.id === "string" &&
		typeof m.name === "string" &&
		Array.isArray(m.efforts) &&
		m.efforts.every(e => typeof e === "string") &&
		typeof m.defaultEffort === "string" &&
		typeof m.contextWindow === "number" &&
		typeof m.maxOutputTokens === "number" &&
		typeof m.images === "boolean"
	);
}

/**
 * The families the signed-in account is offered, from the relay's
 * `/agy/models`. Throws on any failure so OMP keeps its cached or static list.
 */
export async function fetchRelayModels(apiKey: string | undefined): Promise<ProviderModelConfig[]> {
	if (!apiKey) throw new Error("agy-direct: not signed in");
	const payload = await relayJson("/agy/models", {}, { apiKey, signal: AbortSignal.timeout(14_000) });
	const rows = typeof payload === "object" && payload !== null && "models" in payload ? payload.models : undefined;
	if (!Array.isArray(rows)) throw new Error("agy-direct: relay /agy/models returned no model list");
	const models: ProviderModelConfig[] = [];
	for (const row of rows) {
		if (!isRelayModel(row)) continue;
		const efforts = EFFORT_ORDER.filter(effort => row.efforts.includes(effort));
		if (efforts.length === 0) continue;
		const defaultEffort = efforts.find(effort => effort === row.defaultEffort) ?? efforts[0];
		models.push(
			toModel({
				id: row.id,
				name: row.name,
				contextWindow: row.contextWindow,
				maxTokens: row.maxOutputTokens,
				images: row.images,
				efforts,
				defaultEffort,
			}),
		);
	}
	if (models.length === 0) throw new Error("agy-direct: relay /agy/models listed no usable model");
	return models;
}
