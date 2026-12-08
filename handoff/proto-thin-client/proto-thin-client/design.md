---
id: proto-thin-client/design
kind: fact
tags:
    - proto-thin-client
pin: true
supersedes: []
superseded_by: []
status: null
number: null
---

**What the thin prototype is (commits 580c33a engine, 893944a cli; branch of megamerge 1b3cdb6).** Enable with `DAGGER_AGENT_THIN=1` or hidden `dagger agent --proto-thin`; `--proto-model`/`DAGGER_AGENT_MODEL` sets the spawned agent's model in BOTH modes (for recorded workloads).
- Engine session (`client.Params.TelemetryThin`, set by `thinEngineParams` in `openEngineSession`, only for non-nested clients): trace subscription = handshake only (headers give features/ingest/store-base, body closed before any frame); no metrics subscription; `TelemetryBarrier` is a no-op; log push asks `GET /v1/logs?display=control` — NEW engine mode (`engine/server/telemetry.go` LogsSubscribeHandler) that range-scans the client store (no indexes) and keeps rows whose encoded attributes contain `dagger.io/agent.control.version`. Client sink `thinControlSink` decodes with `agentcontrol.Decode`, drops everything else (also covers an engine without the mode). No live logs, no live fold started.
- Still the MAIN client: same `client.Connect`, attachables, PromptHandler=Frontend, LLM config, `composeAgents` (workspace snapshot + expertise + spawn) unchanged.
- UI: a `CommandView` (`thinView`, internal/cmd/dagger/agent_thin.go) in the pretty frontend — plain renderer, so TUI console/tui-qa can drive it; stdin/stdout fallback when the frontend is not live. Shows roster line, tail of focused conversation that fits the screen, status (state, msg count, tokenUsage, fetch count/latency), input line. Keys: enter send, tab cycle focus, ctrl+c interrupt (`pause(interrupt:true)`), ctrl+d quit; `/focus <n|name>`, `/interrupt`, `/quit`.
- Conversation: `llm{agent(handle,name){state error snapshot{messages{role origin{kind agentName ref} content{kind text toolName arguments errored}} tokenUsage{...}}}}` under `ContextWithTelemetrySuppression`; whole list re-read per step (no pagination field exists), only the new suffix rendered. Trigger: control record for the focused handle whose Digest/State changed; fallback 2 s `state` poll. Send: `agent.send(message)` (returns AgentMessageID scalar) + `agent.resume`. All addressing by handle+name; no `db.Calls`.
- Roster: every control record (handle, name, parent, state, digest) → ordered list; focus switch drops the previous agent's rendered lines and re-reads the new one whole.
