---
id: proto-thin-client/experience-audit
kind: note
tags:
    - proto-thin-client
    - m4
    - audit
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M4 — what thin mode loses, observed by driving both modes in tui-qa** (engine-lab engine; real model "claude-fable-5-2"; repo-root workspace with 8 expertise modules; turns: DangEval 6*7 + `staff_spawn` helper; a 15 s exec + a failing exec (`echo boom >&2; exit 3`); `sleep 120` then ctrl+c; a second `staff_spawn` with its "Use the LLM API?" approval; tab-focus to the worker). Classification: LOST = gone in thin; PULL = recoverable with an existing endpoint/API; NEW = needs a new engine API (named).

| Capability | Normal (observed) | Thin (observed) | Class / what it takes |
|---|---|---|---|
| Streaming model output | text streams as it is generated ("Both results are" mid-stream) | appears only when the step COMMITS (control record) | LOST at step granularity. NEW: a per-agent live tail — e.g. `Agent.events(after: cursor)` / `GET /v1/agents/<handle>/tail` streaming display deltas of that agent's message spans only |
| In-flight tool calls & their logs | tool row + live sparkline + exec stdout as it runs | NOTHING for 17.6 s (15 s exec) / 31 s (`sleep 120`) — the TOOL_CALL message itself only shows once the step commits or is interrupted | LOST. PULL is blocked: `POST /v1/logs/query` (follow) needs span IDs and snapshot messages carry none. NEW: `LLMContentBlock.spanId` on TOOL_CALL blocks (the engine holds callID→span in `displayPhases.toolCalls`, core/llm_display.go:315) or span-query by attribute |
| Tool failure detail | exec span shows stderr ("boom") + error-origin tree | only the tool result text (`exit code: 3`, 254 bytes); "boom" never visible | LOST; same NEW as above, then `log-query` on the span = PULL |
| Sub-agent visibility | roster `2 helper ▶/○`, inline worker events | roster from control records works: `2:helper2 running→idle`, worker events render as `⇠ helper2 #4: …`; **tab focus to the worker works by handle only**, previous agent's lines dropped and new one read whole | KEPT (control-record-only push) |
| Attention flags | roster `2 helper ◆ approval`, WAITING/FAILED bubbling | roster shows control-record state only (`running` while its approval waits) | PULL/local: control-record states + the frontend's approval `agentID` |
| Approvals / prompts | inline under the tool-call row, `alt+a` | first build: INVISIBLE (only keymap hint) and answering stole focus → fixed (commit a64810e): floating approval list in the view, `alt+a`, focus returns; works, but not anchored to the call | KEPT after fix (prompt handler is local; only anchoring needs spans) |
| Interrupt (ctrl+c) | yes | yes: `pause(interrupt:true)` → `paused`, interrupted call shown with its error | KEPT |
| Token / cost metrics | `↑14 ↓269 R62k W176k $0.029`, context `6.3%/1.0M` | `tokens in 20 out 719` from `snapshot.tokenUsage` only | PULL: `tokenUsage.cachedTokenReads/Writes`, `llm.contextTokens/contextWindow` exist; cost needs the model catalog client-side (metrics push not needed) |
| Error surfacing (agent) | error rows, `r` error origin | `agent.error` in the status line; tool errors as `✗` results | partial; span-level origins LOST (needs span IDs) |
| Branch / edit / rewind | rebuilds pre-prompt LLM ID from `db.Calls` | not available | NEW: a handle-based truncation, e.g. `LLM.withMessagesUntil(index:)` on `agent.snapshot`, then existing `agent.reseed` |
| /compact, auto-compact | `__beginEdit` → client-built chain → `__commitEdit` | not implemented | PULL: all handle/ID based (`__beginEdit` returns the snapshot), threshold from `llm.contextTokens/contextWindow` |
| Save / reload (Ctrl+S/U) | host export against seed baseline | not implemented | PULL: `agent.seed.workspace`, `llm.workspace`, `workspace.export` |
| Park / rejoin after idle | `--idle-disconnect`, rehydrate from DB control records + `db.Calls` anchors | disabled (thin session not reconnectable) | control records are live in thin; anchors need recipes → PULL via the archive `calls` closure endpoint once the parked session ended, else NEW (`llm.spawn(handle:, restoreFrom:)` that resolves the closure engine-side) |
| Desktop notifications | from DB state changes | none | PULL/local: derive from control-record transitions |
| Forwarding to user OTLP collector | CLI relays everything | LOST entirely (CLI receives nothing) | NEW: engine-side export per session (collector endpoint/headers in ClientMetadata) |
| Cloud traces | engine publishes itself when confirmed (`EngineCloudTelemetry`), else CLI relays | kept only when the engine publishes itself; relay path LOST | as above |
| Trace navigation (zoom/expand, `/` search, `L` logs, span terminal, `r`) | full | none | PULL for spans/logs by ID (span-query, log-query, log-search) once IDs are known; control records lack the loop span ID → NEW: add it |
| Thinking, images | thinking spans, kitty images | thinking clipped to one line; images as `[image]` | local rendering only |
| Session title, /model, /effort, /clear, @refs, queued-message edit, delivery STEERED/QUEUED | yes | not implemented | PULL (existing verbs: `__beginEdit/__commitEdit`, `message.delivery`, `setSessionTitle`) |

Evidence boundary: the startup workspace-change prompt, turn execution, control records, token display, interruption, worker approval and focus switch were driven. No separate collector, Cloud, desktop notification, park/rejoin or conversation-edit experiment was run. Statements about those features and richer reconstruction are from code; focused tokenUsage is not the same as the session-wide metrics total. Runtime log-query follow could recover streaming text if a separate discovery event delivered the span IDs early enough.
