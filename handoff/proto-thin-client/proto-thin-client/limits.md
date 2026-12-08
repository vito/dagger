---
id: proto-thin-client/limits
kind: note
tags:
    - proto-thin-client
    - audit
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

Use `dagger agent --proto-thin` on the matching prototype engine, in the pretty TUI. Use `DAGGER_AGENT_THIN=1` only for the process being measured: this env gate intentionally also reaches the top-level `dagger run` used in memory-cake. Unset it for normal (even `0` enables it). No `dagger.lock` changes published.

Boundaries of the evidence:
- Directly exercised prompt entry, real provider + filesync, slow and failed DangEval execs, pause/resume, child discovery, live approval and focus return, tab switch to the child's transcript. Not exercised end-to-end: every approval kind, /compact, save/reload, branch, park/rejoin, desktop notifications, collector or Cloud; their audit rows describe code paths or candidate recovery, not measurements. Costs reconstructed from tokenUsage would be focused-agent estimates, not session-wide totals. No tool span expansion built: the tool call ID in a committed message isn't a telemetry span ID.
- `display=control` is a log reader, not absence of all readers. It scans the main client's log rows and crudely prefilters encoded attributes; a false positive goes over the wire but is dropped by the client. No bytes-on-disk or index sizes measured. No indexed read is REQUIRED by thin, but another session participant can trigger one. The spangen engine HeapAlloc samples are unforced and not retained byte deltas; the extra agent-workload engine GC probe and egraph counts are stronger evidence.
- `snapshot.messages` enumerates ALL messages. The step count coalescing does not bound the full-list cost. CLI holds all rendered lines of current focus, and local traces still feed its DB; this is not a constant-space process. No after-close heap for the recorded workload. No production OOM trace replay. Startup uses CLI package init → readiness mark, not execve → first keystroke; workspace caches and engine warmup matter.
- Prototype limitations from code review: session subscriptions can deliver control records before the controller is installed (children created at composition may be missed); focus and sends aren't serialized across simultaneous keys; equal-length reseeds can leave stale text. A prior engine lacks the server filter; don't measure with one. Plain mode was not validated and scanner/approval can contend for stdin; use the pretty TUI. No escaping guard for arbitrary terminal control sequences in plain transcript text: don't use with untrusted tool output. Recording mode still expects configured agent startup; use a trusted alphanumeric workload tag. No attempt to harden or merge this prototype.
