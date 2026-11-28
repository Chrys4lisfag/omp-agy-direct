/**
 * Installs and runs `agynative`, the local relay that speaks to Google in the
 * Antigravity CLI's wire protocol. Every upstream call of this provider
 * (sign-in, refresh, models, quota, generation) goes through it.
 *
 * One relay per omp process, started on first use. It exits when its stdin
 * closes, i.e. when this process exits.
 */
import * as fs from "node:fs/promises";
import * as os from "node:os";
import * as path from "node:path";
import { ProviderHttpError } from "@oh-my-pi/pi-ai/error";
import type { Subprocess } from "bun";

/** Relay release this extension talks to. */
const RELAY_VERSION = "0.2.1";
const RELEASE_BASE_URL = `https://github.com/Chrys4lisfag/sub2api/releases/download/agynative-v${RELAY_VERSION}`;

/** SHA-256 of each `agynative-v0.2.1` release asset, keyed by `<os>-<arch>`. */
const RELEASE_SHA256: Readonly<Record<string, string>> = {
	"darwin-amd64": "c129dd30ce93f92eb4ce327878826e79060b52b4cb4d22e275c44713c4a1189c",
	"darwin-arm64": "90a59ed72123b58151ec96ef08219ddedfa01bd945a00f18f2567e6ba7655407",
	"linux-amd64": "dc56d80f7f07cfeca3a359dad4751e34407e822d468b2d03f19466517e361032",
	"linux-arm64": "bfb87f10bec5bb98fa3575030dfa5f8949850823f5e5e9a3ac39a7a3dc6cf243",
	"windows-amd64": "f8442d7edb1ce1388ad5e474665095635444d62544250b86b8de30beea9f0f92",
	"windows-arm64": "ff38e83e8a1d30d5b716c90e152a1c1a57331e25d88e22870107c699bc680886",
};

const START_TIMEOUT_MS = 15_000;
/** Only silence aborts the download; a total deadline would exclude slow links. */
const DOWNLOAD_STALL_MS = 60_000;

export interface RelayEndpoint {
	/** `http://127.0.0.1:PORT` */
	url: string;
	secret: string;
}

/** `~/.omp/agy-direct`, or `AGY_DIRECT_HOME`. */
function homeDir(): string {
	const override = process.env.AGY_DIRECT_HOME;
	if (override) return override;
	return path.join(os.homedir(), process.env.PI_CONFIG_DIR || ".omp", "agy-direct");
}

/** `<os>-<arch>` of the relay build for this host. */
function relayPlatformKey(platform: NodeJS.Platform = process.platform, arch: string = process.arch): string {
	const goos = platform === "win32" ? "windows" : platform === "darwin" ? "darwin" : platform === "linux" ? "linux" : "";
	const goarch = arch === "x64" ? "amd64" : arch === "arm64" ? "arm64" : "";
	if (!goos || !goarch) throw new Error(`agy-direct: the relay has no build for ${platform}/${arch}`);
	return `${goos}-${goarch}`;
}

let installing: Promise<string> | null = null;

/** `AGY_DIRECT_RELAY_PATH`, or the pinned release, downloaded once. */
function resolveRelayBinary(): Promise<string> {
	const override = process.env.AGY_DIRECT_RELAY_PATH;
	if (override) return Promise.resolve(override);
	installing ??= install().finally(() => {
		installing = null;
	});
	return installing;
}

async function install(): Promise<string> {
	const key = relayPlatformKey();
	const suffix = key.startsWith("windows") ? ".exe" : "";
	const directory = path.join(homeDir(), "bin", RELAY_VERSION);
	const binary = path.join(directory, `agynative${suffix}`);
	if (await Bun.file(binary).exists()) return binary;
	const sha256 = RELEASE_SHA256[key];
	if (!sha256) {
		throw new Error(
			`agy-direct: no pinned relay checksum for ${key}; set AGY_DIRECT_RELAY_PATH to a local agynative binary`,
		);
	}
	await fs.mkdir(directory, { recursive: true });
	const asset = `agynative-${key}${suffix}`;
	const payload = await download(`${RELEASE_BASE_URL}/${asset}`, asset, sha256);
	const staging = `${binary}.${crypto.randomUUID()}.tmp`;
	try {
		await Bun.write(staging, payload);
		await fs.chmod(staging, 0o755);
		try {
			await fs.rename(staging, binary);
		} catch (error) {
			// Another omp process finished the same install first.
			if (!(await Bun.file(binary).exists())) throw error;
		}
	} finally {
		await fs.rm(staging, { force: true });
	}
	return binary;
}

async function download(url: string, asset: string, sha256: string): Promise<Uint8Array> {
	const stall = new AbortController();
	let timer = setTimeout(() => stall.abort(), DOWNLOAD_STALL_MS);
	try {
		const response = await fetch(url, { signal: stall.signal });
		if (!response.ok) throw new Error(`agy-direct: relay download ${asset} failed: HTTP ${response.status}`);
		if (!response.body) throw new Error(`agy-direct: relay download ${asset} returned no body`);
		const chunks: Uint8Array[] = [];
		let received = 0;
		for await (const chunk of response.body) {
			clearTimeout(timer);
			timer = setTimeout(() => stall.abort(), DOWNLOAD_STALL_MS);
			chunks.push(chunk);
			received += chunk.byteLength;
		}
		const payload = Buffer.concat(chunks, received);
		const digest = new Bun.CryptoHasher("sha256").update(payload).digest("hex");
		if (digest !== sha256) {
			throw new Error(`agy-direct: relay download ${asset} (${received} bytes) does not match its pinned SHA-256`);
		}
		return payload;
	} catch (error) {
		if (stall.signal.aborted) throw new Error(`agy-direct: relay download ${asset} stalled`);
		throw error;
	} finally {
		clearTimeout(timer);
	}
}

/**
 * Bun's fetch sends even loopback requests to `HTTP_PROXY`, which would hand
 * the account's token to that proxy, and offers no per-request opt-out.
 * `NO_PROXY` is read per request, so the relay's address is added to it.
 */
function exemptLoopbackFromProxy(): void {
	for (const name of ["NO_PROXY", "no_proxy"]) {
		const current = process.env[name];
		const hosts = current ? current.split(",").map(host => host.trim()) : [];
		if (hosts.includes("127.0.0.1") || hosts.includes("*")) continue;
		process.env[name] = [...hosts.filter(Boolean), "127.0.0.1"].join(",");
	}
}

let running: Promise<RelayEndpoint> | null = null;
/** Held so the relay's stdin pipe stays open for this process's lifetime. */
let child: Subprocess<"pipe", "pipe", "ignore"> | null = null;

/** Starts the relay once per process; a relay that died is started again on the next call. */
export function ensureRelay(): Promise<RelayEndpoint> {
	running ??= start().catch(error => {
		running = null;
		throw error;
	});
	return running;
}

async function start(): Promise<RelayEndpoint> {
	const binary = await resolveRelayBinary();
	exemptLoopbackFromProxy();
	const secret = crypto.randomUUID().replaceAll("-", "");
	const cache = path.join(homeDir(), "cache");
	await fs.mkdir(cache, { recursive: true });
	const proc: Subprocess<"pipe", "pipe", "ignore"> = Bun.spawn([binary, "serve", "--cache-dir", cache], {
		stdin: "pipe",
		stdout: "pipe",
		stderr: "ignore",
		env: { ...process.env, AGYNATIVE_SECRET: secret },
		windowsHide: true,
	});
	child = proc;
	void proc.exited.then(() => {
		if (child === proc) {
			child = null;
			running = null;
		}
	});
	const listen = await readReadyLine(proc);
	// Only now may the relay stop holding this process open: unref'ing before
	// the ready line is read leaves the stdout pipe unpolled.
	proc.unref();
	return { url: `http://${listen}`, secret };
}

/** Reads the one JSON line the relay prints once it is listening. */
async function readReadyLine(proc: Subprocess<"pipe", "pipe", "ignore">): Promise<string> {
	const reader = proc.stdout.getReader();
	const decoder = new TextDecoder();
	const { promise: expired, reject } = Promise.withResolvers<never>();
	const timer = setTimeout(() => reject(new Error("agy-direct: the relay did not start in time")), START_TIMEOUT_MS);
	// A losing race must not surface as an unhandled rejection after the timer fires.
	expired.catch(() => {});
	let text = "";
	try {
		while (!text.includes("\n")) {
			const { done, value } = await Promise.race([reader.read(), expired]);
			if (done) throw new Error("agy-direct: the relay exited before it was ready");
			text += decoder.decode(value, { stream: true });
		}
		const ready: unknown = JSON.parse(text.slice(0, text.indexOf("\n")));
		if (typeof ready === "object" && ready !== null && "listen" in ready && typeof ready.listen === "string") {
			return ready.listen;
		}
		throw new Error("agy-direct: the relay printed an unexpected ready line");
	} catch (error) {
		proc.kill();
		throw error;
	} finally {
		clearTimeout(timer);
		reader.releaseLock();
	}
}

/**
 * POSTs JSON to a relay path such as `/agy/models`. `apiKey` is the
 * provider key (contract credential form 2); omitted for sign-in calls.
 */
async function relayPost(
	pathname: string,
	body: unknown,
	options: { apiKey?: string; signal?: AbortSignal } = {},
): Promise<Response> {
	const endpoint = await ensureRelay();
	const headers: Record<string, string> = { "X-Agy-Secret": endpoint.secret, "Content-Type": "application/json" };
	if (options.apiKey) headers["x-goog-api-key"] = options.apiKey;
	return fetch(`${endpoint.url}${pathname}`, {
		method: "POST",
		headers,
		body: JSON.stringify(body ?? {}),
		signal: options.signal,
	});
}

/** POSTs and parses JSON; throws with the relay's error text on failure. */
export async function relayJson(
	pathname: string,
	body: unknown,
	options: { apiKey?: string; signal?: AbortSignal } = {},
): Promise<unknown> {
	const response = await relayPost(pathname, body, options);
	const payload: unknown = await response.json().catch(() => undefined);
	if (response.ok) return payload;
	const detail =
		typeof payload === "object" && payload !== null && "error" in payload
			? JSON.stringify(payload.error)
			: `HTTP ${response.status}`;
	// The host's class: AuthStorage treats a usage 401/403 as a bad credential only for it.
	throw new ProviderHttpError(`agy-direct: relay ${pathname} failed: ${detail}`, response.status);
}

/** Provider key: the access token plus project, as JSON (contract credential form 2). */
export function apiKeyFor(token: string, projectId: string | undefined): string {
	return JSON.stringify(projectId ? { token, projectId } : { token });
}
