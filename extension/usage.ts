/**
 * Quota: the summary the Antigravity CLI shows, read through the relay's
 * `/agy/quota` and mapped to OMP's normalized usage report.
 */
import type {
	UsageAmount,
	UsageFetchContext,
	UsageFetchParams,
	UsageLimit,
	UsageProvider,
	UsageReport,
	UsageStatus,
	UsageWindow,
} from "@oh-my-pi/pi-ai";
import { ProviderHttpError } from "@oh-my-pi/pi-ai/error";
import { PROVIDER_ID } from "./constants";
import { apiKeyFor, relayJson } from "./relay";

const HOUR_MS = 3_600_000;
const WEEK_MS = 7 * 24 * HOUR_MS;

interface QuotaBucket {
	bucketId?: string;
	displayName?: string;
	window?: string;
	remainingFraction?: number;
	disabled?: boolean;
	resetTime?: string;
}

interface QuotaGroup {
	displayName?: string;
	buckets?: QuotaBucket[];
}

function parseTime(value: string | undefined): number | undefined {
	if (!value) return undefined;
	const ms = Date.parse(value);
	return Number.isFinite(ms) ? ms : undefined;
}

function bucketWindow(bucket: QuotaBucket): UsageWindow | undefined {
	const resetsAt = parseTime(bucket.resetTime);
	const reset = resetsAt !== undefined ? { resetsAt } : {};
	switch (bucket.window) {
		case "weekly":
			return { id: "weekly", label: "Weekly", durationMs: WEEK_MS, ...reset };
		case "5h":
			return { id: "5h", label: "5 Hour", durationMs: 5 * HOUR_MS, ...reset };
		case undefined:
			return resetsAt !== undefined ? { id: "default", label: "Default", resetsAt } : undefined;
		default:
			return { id: bucket.window, label: bucket.window, ...reset };
	}
}

function bucketAmount(bucket: QuotaBucket): UsageAmount {
	const fraction = bucket.remainingFraction;
	if (fraction === undefined || !Number.isFinite(fraction)) return { unit: "percent" };
	const remaining = Math.min(1, Math.max(0, fraction));
	return {
		unit: "percent",
		remainingFraction: remaining,
		usedFraction: 1 - remaining,
		remaining: remaining * 100,
		used: (1 - remaining) * 100,
		limit: 100,
	};
}

function amountStatus(amount: UsageAmount): UsageStatus {
	if (amount.remainingFraction === undefined) return "unknown";
	if (amount.remainingFraction <= 0) return "exhausted";
	return amount.remainingFraction <= 0.1 ? "warning" : "ok";
}

/** One limit per quota bucket, labelled by its group ("Gemini Models", "Claude and GPT Models"). */
function summaryLimits(summary: unknown, params: UsageFetchParams): UsageLimit[] {
	if (typeof summary !== "object" || summary === null || !("groups" in summary) || !Array.isArray(summary.groups)) {
		return [];
	}
	const groups: QuotaGroup[] = summary.groups;
	const limits: UsageLimit[] = [];
	for (const group of groups) {
		for (const bucket of group.buckets ?? []) {
			if (bucket.disabled === true) continue;
			const window = bucketWindow(bucket);
			const amount = bucketAmount(bucket);
			const windowId = window?.id ?? bucket.bucketId ?? "default";
			limits.push({
				id: `${PROVIDER_ID}:${bucket.bucketId ?? windowId}`,
				label: group.displayName ?? bucket.displayName ?? "Usage",
				scope: {
					provider: params.provider,
					accountId: params.credential.accountId,
					projectId: params.credential.projectId,
					windowId,
				},
				window,
				amount,
				status: amountStatus(amount),
			});
		}
	}
	return limits.sort((a, b) => (a.amount.remainingFraction ?? 1) - (b.amount.remainingFraction ?? 1));
}

async function fetchUsage(params: UsageFetchParams, ctx: UsageFetchContext): Promise<UsageReport | null> {
	const { credential } = params;
	const token = credential.accessToken;
	if (!token || (credential.expiresAt !== undefined && credential.expiresAt <= Date.now())) return null;

	let payload: unknown;
	try {
		payload = await relayJson("/agy/quota", {}, { apiKey: apiKeyFor(token, credential.projectId), signal: params.signal });
	} catch (error) {
		// 401/403 tell AuthStorage the credential is bad; anything else is a soft miss.
		if (error instanceof ProviderHttpError && (error.status === 401 || error.status === 403)) throw error;
		ctx.logger?.warn("agy-direct quota fetch failed", { error: String(error) });
		return null;
	}

	const summary = typeof payload === "object" && payload !== null && "summary" in payload ? payload.summary : undefined;
	const limits = summaryLimits(summary, params);
	if (limits.length === 0) return null;
	return {
		provider: params.provider,
		fetchedAt: Date.now(),
		limits,
		metadata: {
			projectId: credential.projectId,
			...(credential.email ? { email: credential.email } : {}),
			...(credential.accountId ? { accountId: credential.accountId } : {}),
		},
		raw: summary,
	};
}

export const usageProvider: UsageProvider = {
	id: PROVIDER_ID,
	fetchUsage,
	supports: params => params.provider === PROVIDER_ID && params.credential.type === "oauth",
};
