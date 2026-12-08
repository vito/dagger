---
id: proto-thin-client/m3-engine-heap
kind: result
tags:
    - proto-thin-client
    - measurement
    - m3
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M3 — engine heap, recorded agent workload (3×200 DangEval steps, `--workdir /tmp`), fresh engine-lab engine per mode (restart between), sampled `/debug/vars` HeapAlloc in the same sampling round as `GET /debug/gc` (not a guaranteed quiescent heap profile), with the TUI still attached.**

| mode | engine HeapAlloc before 1st prompt | after 600 steps (post-GC) | CLI inuse heap after |
|---|---:|---:|---:|
| thin | 17.8 MiB | **2,328 MiB** (HeapInuse 3.2 GiB) | 16.7 MiB |
| normal | — | **62.0 MiB** (HeapInuse 101 MiB) | 49.9 MiB |

**The thin prototype moves the memory problem into the engine, ~37×.** Cause (diagnosis in proto-thin-client/engine-retention-cause): its read strategy — re-reading `llm.agent(handle).snapshot.messages{…}` whole on every step (249 fetches over 600 steps, each over a NEW snapshot object). The normal CLI never asks the engine for message lists; it gets the same information from the span push it already holds. Telemetry suppression does not help: it suppresses spans, not result retention.

Spangen workload (no agent, so no snapshot reads; proto-thin-client/m1-spangen): thin engine heap 45–78 MiB LOWER than normal (no indexed presence push / reads).
