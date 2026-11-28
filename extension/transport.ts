/**
 * Request path: OMP's own `google-generative-ai` transport, pointed at the
 * relay once it is running. The relay reshapes the system prompt, adds the
 * thought-signature sentinel and picks the per-effort upstream id from
 * `thinkingLevel`; nothing here touches the request body.
 */
import {
	type Api,
	type AssistantMessage,
	AssistantMessageEventStream,
	type Context,
	type Model,
	type StreamOptions,
} from "@oh-my-pi/pi-ai";
import { streamGoogle } from "@oh-my-pi/pi-ai/providers/google";
import { ensureRelay } from "./relay";

function errorMessage(model: Model<Api>, error: unknown): AssistantMessage {
	return {
		role: "assistant",
		content: [],
		api: model.api,
		provider: model.provider,
		model: model.id,
		usage: {
			input: 0,
			output: 0,
			cacheRead: 0,
			cacheWrite: 0,
			totalTokens: 0,
			cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
		},
		stopReason: "error",
		errorMessage: error instanceof Error ? error.message : String(error),
		timestamp: Date.now(),
	};
}

/**
 * Provider `stream` hook: receives the prepared model and options already
 * mapped for `google-generative-ai` (incl. the thinking level and the
 * provider key), starts the relay on first use, then forwards the built-in
 * transport's events.
 */
export function streamViaRelay(model: Model<Api>, context: Context, options: StreamOptions): AssistantMessageEventStream {
	const outer = new AssistantMessageEventStream();
	void (async () => {
		try {
			const endpoint = await ensureRelay();
			const relayModel = {
				...model,
				baseUrl: `${endpoint.url}/v1beta`,
				headers: { ...model.headers, "X-Agy-Secret": endpoint.secret },
			} as Model<"google-generative-ai">;
			const inner = streamGoogle(relayModel, context, options);
			outer.forwardLocalWorkFrom(inner);
			for await (const event of inner) outer.push(event);
			if (!outer.done) outer.end(await inner.result());
		} catch (error) {
			if (!outer.done) {
				const aborted = options.signal?.aborted === true;
				const message = errorMessage(model, error);
				if (aborted) message.stopReason = "aborted";
				outer.push({ type: "error", reason: aborted ? "aborted" : "error", error: message });
			}
		} finally {
			outer.forwardLocalWorkFrom(undefined);
		}
	})();
	return outer;
}
