---
id: proto-thin-client/engine-retention-cause
kind: result
tags:
    - proto-thin-client
    - m3
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

The full snapshot read is not a cheap observation. In a fresh engine running one 200-step thin turn (tag t5), the CLI showed 402 messages after 83 fetches. `/debug/dagql/egraph` counted 135,719 results: 19,294 LLMMessage, 38,442 LLMContentBlock and 19,221 each of JSON, LLMContentBlockKind and LLMMessageRole. Engine HeapAlloc sampled around a GC request was 353,157,472 bytes. These counts support the diagnosis that reading the entire message list from successive snapshot receivers materializes older messages repeatedly. Telemetry suppression doesn't suppress these GraphQL results. Actual stack-by-stack attribution of retained bytes was not measured.

Recommendation: keep the handle-based controls and filtered roster, but return transcript **deltas** keyed by a stable step/message cursor, ideally outside the dagql result graph, with a reset marker on reseed and span IDs for tool calls. Returning fewer rows to the CLI alone is not enough: count engine result nodes and bytes in the next A/B. No delta reader was built or measured.

### 2026-12-08 follow-up: cursor pages vs. full snapshots

The last sentence above applies only to the first run. In `0596d5f`, reading at most 32 committed messages per page directly from the runtime avoided the full reader's engine heap growth on this workload.

| At idle after 600 tool calls (one run per mode) | Full snapshot | Cursor pages |
|---|---:|---:|
| Engine HeapAlloc after forced GC (bytes) | 2,418,031,112 | 50,701,272 |
| LLMMessage results / total egraph results | 136,260 / 955,732 | 0 / 3,105 |
| CLI sampled inuse_space (MiB; no forced GC) | 16.1 | 10.8 |
| Fetch count at final idle (step notifications coalesce) | 241 | 134 |

**Reproduce:** Build the CLI and engine from `0596d5f`. Start engine-lab and point tui-qa's `engineAddress` at its endpoint. In the empty `/tmp` workspace, run the following in separate sessions, restarting the engine between them and using its new endpoint. Use the usual configured agent startup environment; `proto-steps` generates a `recording/` model, so the workload makes no live model calls.

```sh
# Cursor run first; full-snapshot control second.
dagger --workdir /tmp agent --proto-thin --proto-delta --proto-model proto-steps:200:3:ab
dagger --workdir /tmp agent --proto-thin --proto-model proto-steps:200:3:ab
```

In each TUI submit `run ab-1`, `run ab-2`, then `run ab-3`, waiting for idle and 402, 804, then 1,206 displayed messages before proceeding. At final idle, request `GET /debug/gc` on the engine and wait for it to return; read `.memstats.HeapAlloc` from `/debug/vars`. Sample the CLI with `tuiQa.heapProfile` (alongside HeapAlloc in the full run, alongside the egraph count in the cursor run). Count `.results` and entries with `type_name == "LLMMessage"` in `/debug/dagql/egraph`. **Only after collecting heaps and counts**, enter `/verify-tail`: it invokes the original full query, which itself materializes message results. Both runs reported 1,206 rendered lines against 1,206 expected, with exact ordered equality (no missing or duplicated lines).
