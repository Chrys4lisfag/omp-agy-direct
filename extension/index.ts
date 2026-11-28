/**
 * agy-direct: Google's Antigravity backend (Gemini, Claude, GPT-OSS) for
 * oh-my-pi, through the local `agynative` relay.
 *
 * Requests use OMP's built-in `google-generative-ai` transport; a provider
 * `stream` hook starts the relay on first use and points that transport at
 * it. Sign-in, refresh, model list and quota go to the relay directly.
 */
import type { ExtensionAPI } from "@oh-my-pi/pi-coding-agent";
import { PROVIDER_ID, PROVIDER_NAME } from "./constants";
import { fetchRelayModels, STATIC_MODELS } from "./models";
import { getApiKey, login, refreshToken } from "./oauth";
import { streamViaRelay } from "./transport";
import { usageProvider } from "./usage";

export default function agyDirect(pi: ExtensionAPI): void {
	pi.registerProvider(PROVIDER_ID, {
		// Placeholder: the stream hook replaces it with the running relay's address.
		baseUrl: "http://127.0.0.1/agy-direct-relay/v1beta",
		api: "google-generative-ai",
		models: STATIC_MODELS,
		fetchDynamicModels: fetchRelayModels,
		stream: streamViaRelay,
		rules: {
			// agy echoes each tool call's id on its result.
			"supports-function-part-id": true,
			// The relay sends agy's fixed maxOutputTokens per model.
			"preserves-max-output-tokens": false,
			// Plan quota covers every request; the zero rate card is not "free".
			"pricing-status": "included",
		},
		usage: usageProvider,
		oauth: {
			name: PROVIDER_NAME,
			login,
			refreshToken,
			getApiKey,
		},
	});
}
