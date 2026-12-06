# agy 1.5.25: static notes on the generation request

Notes from a static read of the Antigravity CLI `1.5.25` `windows_amd64` build
(281,153,824 bytes, sha256 `c6b97f2e…e954`, Go `1.28-20261102-RC01`, changelist
`1036773067`). The binary is stripped and `go tool nm` / GoReSym find no pclntab, so
this is embedded strings and the request schema, not decompiled code. Treat it as
observed behaviour to re-check, not a byte-exact spec.

## System instruction

`agy` sends a Go template with two branches selected by the
`generic-system-prompt` experiment (file offset `0x5475514`).

Experiment on (this is the prompt the relay sends):

```
You are Antigravity, a powerful agentic AI assistant designed by the Google Deepmind team.
You are working with a USER to solve their task.
```

Experiment off (ordinary coding):

```
You are Antigravity, a powerful agentic AI coding assistant designed by the Google Deepmind team working on Advanced Agentic Coding.
You are pair programming with a USER to solve their coding task. The task may require creating a new codebase, modifying or debugging an existing codebase, or simply answering a question.
```

Both branches share the `<USER_REQUEST>` paragraph; in autonomous mode the text adds
`The USER is not available... Work autonomously.`

## Request assembly

Built by `genaisdk.buildGenerateContentRequest` (RVA `0x85e2689`) together with
`requestOptions.setContentIDs`. `NewPartFromFunctionCall`, `attachMessageThoughtSignature`
and `resolveThinkingLevel` sit next to it: `contents`, `tools` and thinking are assembled
by the GenAI SDK, not by hand.

Outer envelope fields: `project`, `requestId`, `request`, `model`, `userAgent`,
`requestType`. Inner request: `contents`, `systemInstruction`, `tools`, `labels`,
`generationConfig`, `sessionId`.

Label keys present in the binary: `cascade_id`, `root_cascade_id`, `trajectory_id`,
`trajectory_source=CORTEX_TRAJECTORY_SOURCE_CLI`, `request_id`, `last_step_index`,
`model_enum`, `used_claude`, `used_claude_conservative`, `used_non_gemini_model`,
`last_execution_id`. `parent_cascade_id` is present too, but without disassembly it is
not confirmed that it is sent as a generation label.

## Confirmed by the 2026-12-06 capture

A live `streamGenerateContent` body was captured from the same `1.5.25`
`windows_amd64` build through a local MITM proxy (the CLI trusts the proxy CA via
`SSL_CERT_FILE`, which Go 1.27+ honours on Windows; no root store change). The
account answers `403 PERMISSION_DENIED` for generation, but the request is sent
first, so the body is complete.

- Outer keys, in order: `project`, `requestId`, `request`, `model`, `userAgent`,
  `requestType`.
- Inner keys, in order: `contents`, `systemInstruction`, `tools`, `labels`,
  `generationConfig`, `sessionId`. There is **no `toolConfig` and no
  `safetySettings`**, even though both are in the schema.
- `labels` on the first prompt of a conversation, in order: `cascade_id`,
  `last_step_index`, `model_enum`, `request_id`, `root_cascade_id`,
  `trajectory_id`, `trajectory_source`, `used_claude`,
  `used_claude_conservative`, `used_non_gemini_model`. All values are strings
  (`"true"` / `"false"` included). `parent_cascade_id` is **not** a generation
  label: it only appears in the `BattleModeMetadata` protobuf. `last_execution_id`
  is absent from the first prompt.
- `generationConfig` for `gemini-4-neon-high`:
  `{"maxOutputTokens":262144,"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"HIGH"}}`.
- `requestId` is `agent/<cascade_id>/<unix_ms>/<trajectory_id>/<step>` with the
  step one ahead of `last_step_index`.
- `systemInstruction` is `{"role":"user","parts":[{"text":…}]}`. The captured
  text was the pair-programming branch plus `<artifacts>`, `<cli_overrides>` and
  `<user_information>` sections: the experiment refresh timed out during the
  capture, so the CLI fell back to that branch. The branch is account/experiment
  state, not a fixed request shape.

## How the relay compares

- Envelope: identical key set and order, identical label set/order and string
  types, identical `generationConfig`. `relay/cmd/agynative/envelope_125_test.go`
  pins this against `testdata/agy-1.5.25-envelope.json`.
- The relay never forwards client `toolConfig` or `safetySettings`, matching the
  capture; tool schemas are renamed from `parametersJsonSchema` to `parameters`.
- Prompt: the relay always sends the experiment-on identity and moves a client
  system prompt into the first user turn. A capture with the experiment
  unavailable sent the other branch, so branch parity depends on account state;
  the environment-specific `<artifacts>` / `<user_information>` sections are not
  reproduced.
- Telemetry (`play.googleapis.com/log`, clearcut, firebase, sentry) is separate
  from `streamGenerateContent` and is not mirrored.

## Prompt branch across accounts

A second live capture (`dmitiry630@gmail.com`, 2026-12-07) repeated the same
envelope and again sent the coding branch. That account answers
`403 … Verify your account to continue`, and its experiment refresh also timed
out, so both captures show agy's fallback, not the branch a healthy client picks.

`listExperiments` does carry named flags. Called directly with the captured
token it returned `experimentIds` plus a `flags` array of 730 entries, including:

```json
{"name": "generic-system-prompt", "boolValue": true}
```

So the server-side flag was **on** while the CLI fell back to coding because it
could not load the list. The relay now reads this flag from the bootstrap's
`listExperiments` answer and picks the same branch agy would: generic when the
flag is true, coding otherwise (agy's own fallback, also used when the list is
missing or unparseable). A live relay run on this machine hit
`context deadline exceeded` for `listExperiments` (the same endpoint the CLI
keeps timing out on here) and therefore sent the coding branch, matching the
CLI's own fallback.

## Verified end to end (2026-12-07)

On a verified account the CLI returned a normal answer and the relay (local
build, called directly with the same token) answered `200` with an SSE stream
for `gemini-4-neon-high`.

- Envelope, request key order, label set/order and `generationConfig` match the
  CLI capture; `project`, `model`, `userAgent`, `requestType`, `requestId` shape
  and the signed-int64 `sessionId` string match too.
- Tool declarations normalize to `name`, `description`, `parameters`, as in the
  capture.
- On that account `listExperiments` answered `generic-system-prompt: true`, so
  the relay sent the generic branch. The first CLI runs sent the coding branch
  because their experiment refresh timed out; once the experiment cache loaded,
  a later CLI run sent the generic branch too. Its `<identity>` prefix then
  matches `agyIdentity` byte for byte (295 bytes). The template at offset
  `0x5475514` selects the branch on `.ExperimentEnabled
  "generic-system-prompt"`.
- A second prompt in the same conversation adds `last_execution_id` directly
  after `cascade_id` on both sides (string UUID), with `last_step_index`
  advanced; the relay's second call was checked live as well.
- Harness note: a capturing proxy must close the upstream connection per
  request. A keep-alive response never reaches EOF, so a blind copy stalls the
  next request on the same connection and looks like an upstream timeout.

## Open items

1. `last_execution_id` was confirmed on the second prompt; deeper turns are
   assumed to follow the same rule the relay implements.
2. The CLI appends `<artifacts>` / `<user_information>` sections after the
   identity; they are environment-specific and are not reproduced by the relay.
