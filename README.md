# omp-agy-direct

An [oh-my-pi](https://github.com/can1357/oh-my-pi) (omp) extension that adds the provider
**`agy-direct` — Antigravity direct (Gemini, Claude, GPT-OSS)**: the models of Google's Antigravity
plan, used from a stock omp through the small local relay `agynative`.

The relay runs on `127.0.0.1` and talks to Google the way the Antigravity CLI does. The extension
downloads it on first use (`agynative` v0.2.3, checked against pinned SHA-256 values), starts one
copy per omp process and stops it when omp exits. The relay source lives in [`relay/`](relay).
The relay follows the CLI's own update manifest (at start and every 3 hours) and reads a new
release's build number with a few small range requests, never a full download.

## Risk

Signing in makes Google see the **Antigravity CLI**, not omp. Google does not sanction third-party
use of that sign-in, and an account used this way can be restricted or banned. Each user takes that
risk for their own account.

## Install

Needs omp **19.2.1 or newer** on `PATH`.

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/Chrys4lisfag/omp-agy-direct/main/install.ps1 | iex
```

macOS / Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/Chrys4lisfag/omp-agy-direct/main/install.sh | sh
```

The installer puts the extension in `~/.omp/agent/extensions/agy-direct` (honours
`PI_CODING_AGENT_DIR`; override with `-AgentDir <dir>` / `--agent-dir <dir>`). Run it again to update.
From a clone, `./install.ps1` or `./install.sh` copies the local `extension/` folder instead.

## Use

1. Restart omp.
2. `/login` → **Antigravity direct (Gemini, Claude, GPT-OSS)**.
3. Open the link, sign in with Google, copy the code Google shows and paste it into omp
   (the whole callback URL works too).
4. Pick a model: `/model agy-direct/gemini-4-neon`, or from the command line:

```sh
omp --model agy-direct/gemini-4-neon --thinking xhigh "explain this repo"
omp usage --provider agy-direct      # plan quota (5 hour / weekly)
omp models agy-direct                # models your account is offered
```

## Models and thinking levels

The list is refreshed from your account after sign-in; this is the built-in fallback.

| Model | Context | Max output | Images | Thinking levels | Default |
|---|---|---|---|---|---|
| `gemini-4-neon` | 1M | 262K | yes | low, medium, high, xhigh | high |
| `gemini-4-hydrogen` | 1M | 262K | yes | low, medium, high, xhigh | medium |
| `gemini-4-carbon` | 1M | 262K | yes | low, medium, high | medium |
| `claude-opus-5-5` | 1M | 128K | yes | low, medium, high | medium |
| `claude-sonnet-5-5` | 1M | 128K | yes | low, medium, high | medium |

Every Antigravity model always thinks: thinking `off` is sent as `low`, and a level above a model's
highest (e.g. `max`) is clamped to it. Requests are covered by the plan quota; omp shows no price.

Static notes on the agy 1.5.25 request (prompt branches, labels, what is still unconfirmed):
[`docs/agy-1.5.25-static-notes.md`](docs/agy-1.5.25-static-notes.md).

## Build the relay yourself

Needs Go 1.27.4 or newer (the Go version shapes the TLS handshake Google sees).

```sh
cd relay && go build ./cmd/agynative
```

Point the extension at the result with `AGY_DIRECT_RELAY_PATH=/path/to/agynative` (it then skips
the download and the checksum pin).

## Uninstall

1. In omp: `/logout` → Antigravity direct.
2. Delete `~/.omp/agent/extensions/agy-direct` (the extension) and `~/.omp/agy-direct`
   (relay binary and cache).

## Troubleshooting

- **Proxy.** Google traffic follows `HTTP_PROXY` / `HTTPS_PROXY` as usual. The extension adds
  `127.0.0.1` to `NO_PROXY` / `no_proxy` inside omp, because Bun would otherwise send the loopback
  hop to the relay (which carries your token) through the proxy. If you set `NO_PROXY` yourself,
  keep `127.0.0.1` in it.
- **Relay download fails.** The relay comes from
  `https://github.com/Chrys4lisfag/omp-agy-direct/releases/download/v0.2.3/`
  (`agynative-<os>-<arch>[.exe]`) into `~/.omp/agy-direct/bin/0.2.3/`. If GitHub is blocked or the
  checksum does not match, download the asset yourself and point the extension at it with
  `AGY_DIRECT_RELAY_PATH=/path/to/agynative`. `AGY_DIRECT_HOME` moves `~/.omp/agy-direct`.
- **`omp models` warns "agy-direct: not signed in".** Run `/login` first; until then the provider has
  no models.
- **Claude answers `SAFETY` / stops with a safety refusal.** Google's Claude endpoint refuses some
  prompts, notably exploit-style wording. That comes from the model and is not worked around here;
  rephrase or use a Gemini model.
- **Sign-in expired / 401.** omp refreshes the token through the relay; if it still fails, `/login`
  again.
