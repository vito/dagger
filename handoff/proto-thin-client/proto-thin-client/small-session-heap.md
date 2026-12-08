---
id: proto-thin-client/small-session-heap
kind: result
tags:
    - proto-thin-client
    - measurement
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**Small real-LLM session, CLI inuse heap (measured, tui-qa `heapProfile`, sampled inuse_space (/debug/pprof/heap without forced GC), engine-lab engine built from a64810e^/893944a, repo-root workspace, ~8 expertise system prompts).** Same prompt in both modes: "Use DangEval to compute 6*7, spawn a helper (staff_spawn) to compute 2+2, reply with both" → 1 root agent + 1 staff worker, 2 tool calls, 2 approvals ("Use the LLM API?" for the worker).
| mode | inuse heap after the turn settled |
|---|---|
| thin (`--proto-thin`) | **12.7 MiB** (= process baseline: OTel processors, init tables; no dagui DB) |
| normal (`--idle-disconnect 0`) | **33.2 MiB** (dagui DB/fold/call payloads, wazero 5 MiB, glamour/markdown, …) |
One run each; a few hundred spans — this only shows the fixed floor, not the slope (see the spangen / recorded-workload results).
