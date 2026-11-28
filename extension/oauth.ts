/**
 * Sign-in and token refresh. The token exchange and every refresh run inside
 * the relay, so Google's OAuth endpoints see the Antigravity CLI's client.
 */
import type { OAuthCredentials, OAuthLoginCallbacks } from "@oh-my-pi/pi-ai";
import { apiKeyFor, relayJson } from "./relay";

const LOGIN_TIMEOUT_MS = 10 * 60_000;

interface TokenSet {
	accessToken: string;
	refreshToken: string;
	expiresAt: number;
	email?: string;
	projectId?: string;
}

function readTokenSet(payload: unknown): TokenSet {
	if (typeof payload === "object" && payload !== null) {
		const t = payload as Record<string, unknown>;
		if (typeof t.accessToken === "string" && typeof t.refreshToken === "string" && typeof t.expiresAt === "number") {
			return {
				accessToken: t.accessToken,
				refreshToken: t.refreshToken,
				expiresAt: t.expiresAt,
				...(typeof t.email === "string" && t.email ? { email: t.email } : {}),
				...(typeof t.projectId === "string" && t.projectId ? { projectId: t.projectId } : {}),
			};
		}
	}
	throw new Error("agy-direct: the relay returned an incomplete token set");
}

export async function login(callbacks: OAuthLoginCallbacks): Promise<OAuthCredentials> {
	callbacks.onProgress?.("Starting the Antigravity relay...");
	const deadline = AbortSignal.timeout(LOGIN_TIMEOUT_MS);
	const signal = callbacks.signal ? AbortSignal.any([callbacks.signal, deadline]) : deadline;
	const started = await relayJson("/agy/oauth/start", {}, { signal });
	if (
		typeof started !== "object" ||
		started === null ||
		!("id" in started) ||
		!("url" in started) ||
		typeof started.id !== "string" ||
		typeof started.url !== "string"
	) {
		throw new Error("agy-direct: the relay returned no sign-in URL");
	}
	// Like the Antigravity CLI, Google redirects to a page that shows the code; nothing listens locally.
	callbacks.onAuth({
		url: started.url,
		instructions: "Sign in with Google, then paste the authorization code (or the whole callback URL).",
	});
	const code = callbacks.onManualCodeInput
		? await callbacks.onManualCodeInput(signal)
		: await callbacks.onPrompt({ message: "Paste the authorization code (or callback URL)" });
	if (!code.trim()) throw new Error("agy-direct: no authorization code entered");
	const tokens = readTokenSet(await relayJson("/agy/oauth/finish", { id: started.id, code: code.trim() }, { signal }));
	return {
		access: tokens.accessToken,
		refresh: tokens.refreshToken,
		expires: tokens.expiresAt,
		...(tokens.email ? { email: tokens.email, accountId: tokens.email } : {}),
		...(tokens.projectId ? { projectId: tokens.projectId } : {}),
	};
}

export async function refreshToken(credentials: OAuthCredentials): Promise<OAuthCredentials> {
	const tokens = readTokenSet(
		await relayJson("/agy/oauth/refresh", { refreshToken: credentials.refresh }, { signal: AbortSignal.timeout(60_000) }),
	);
	return {
		...credentials,
		access: tokens.accessToken,
		refresh: tokens.refreshToken || credentials.refresh,
		expires: tokens.expiresAt,
		...(tokens.projectId && !credentials.projectId ? { projectId: tokens.projectId } : {}),
	};
}

/** Contract credential form 2: sent by the stock Google transport as `x-goog-api-key`. */
export function getApiKey(credentials: OAuthCredentials): string {
	return apiKeyFor(credentials.access, credentials.projectId);
}
