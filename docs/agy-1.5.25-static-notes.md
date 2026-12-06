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

## How the relay compares

- Structure and field set match 1.5.25.
- Prompt: the relay always sends the experiment-on branch; a client prompt other than
  that identity is moved into the first user turn (see `reshapeSystem`).
- `generationConfig` is fixed per SKU and includes `includeThoughts` and
  `thinkingLevel` / `thinkingBudget`; `sessionId` is a signed int64.
- The relay sends neither `toolConfig` nor `safetySettings`. Both exist in the 1.5.25
  schema; whether the agent path fills them is unconfirmed.
- CLI telemetry (`play.googleapis.com/log`, `RecordClientEvent`, clearcut, firebase,
  sentry) is separate from `streamGenerateContent` and is not mirrored.
- The byte-exact fixture in `wire_test.go` was captured from 1.5.19; there is no
  1.5.25 capture yet.

## Open items

1. Confirm whether the experiment-on branch is the only prompt variant the agent path
   can send, or whether a server experiment can flip it.
2. Confirm `toolConfig` / `safetySettings` values (if any) in the agent path.
3. Confirm `parent_cascade_id` placement; only `cascade_id` / `root_cascade_id` are
   verified as labels today.
4. Re-record the wire fixture against a 1.5.25 capture.
