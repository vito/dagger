---
id: proto-thin-client/m2-startup
kind: result
tags:
    - proto-thin-client
    - measurement
    - m2
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M2 — process start → first usable prompt, measured** with the prototype's mark: an internal span "proto: <mode> prompt ready +Nms" (N = time since the Go package init of the CLI; emitted at `runInteractive` just before `Frontend.Shell` in normal mode, after the thin client's first snapshot fetch in thin mode), read via tui-qa `spans`. engine-lab engine, tui-qa headless TUI, one run each.

| setting | normal | thin |
|---|---:|---:|
| repo root (8 expertise modules), workspace snapshot cold | 8416 ms (Workspace.snapshot 5.4 s) | — |
| repo root, warm (snapshot 2.0 s) | **3526 ms** | **3290 ms** |
| `--workdir /tmp` (no workspace, recorded model) | **2614 ms** | **25 ms** |

- Composition (workspace snapshot, artifact discovery, expertise, `llm.spawn`) is shared and dominates at the repo root, so thin saves only ~0.25 s there.
- What thin skips: the shell handler and `NewLLMSession` attach (`Agent.snapshot`, `loading type definitions`/module defs, a shell-side `Query.currentWorkspace` that took **2.54 s** in /tmp), live-logs and live-fold setup, the session-wide push (trace handshake and filtered control logs remain), the idle parker. It does one extra GraphQL round trip (first snapshot fetch, 1–2 ms).
- Caveat: thin's "ready" is after its first transcript fetch; normal's mark is just before the prompt is drawn — comparable, not identical points.
