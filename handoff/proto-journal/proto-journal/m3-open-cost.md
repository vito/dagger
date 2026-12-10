---
id: proto-journal/m3-open-cost
kind: result
tags:
    - proto-journal
    - measured
    - m3
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M3 — open/restore cost at 600 steps, measured** (same runs as proto-journal/m2-migration; wall clock from the client container's `/proc/uptime`, 10 ms resolution; "created" = results new in `/debug/dagql/cache` across the operation).

| operation | wall | what executes / is created |
|---|---:|---|
| `__checkpoint` (a) in A | 10–20 ms | nothing new; JSON 341 KB (of which ~155 KB is the `recording/<base64>` model name of this harness; messages ≈ 183 KB for 1202 messages) |
| `__checkpoint(rematerialize:true)` (b) in A | 20 ms @10, 160 ms @100, 620 ms @300, 1.4–4.0 s @600 steps | evaluates the bound workspace/container (here the 600-edit overlay was still lazy, so its first evaluation is history-sized) then reopens snapshots by ID; creates ~6 results |
| `__llmFromCheckpoint` (A live) | 20 ms, both a and b | M1 prewarms the exact root; the default M2 run is a cache hit on open. With `COLD_OPEN=1`, trailing whitespace changes the argument's cache key without changing the data. Both uncached B opens also took 20 ms; open + spawn created 3 results (reopened LLM, owner-stamped seed LLM, Agent), no historical selectors. |
| leaf by handle in B (`node(id:)`) | 20 ms | 0 new results; one direct edge on a leaf transitively retaining 4812 existing rows |
| full recipe replay in B after A ended (`node(id: <LLM.__recipe>)`, 1.12 MB recipe) — the engine half of trace-restore | 1.85–2.19 s (one non-fresh run: 4.6 s) | re-creates 2405 LLM results + the eager workspace chain (601 Workspace, 600 Changeset, 601 Directory) when B did not hold it; tool objects NOT evaluated (`withTools(object:)` is a LazyRef) so the 600-exec container chain would re-run on first tool use if pruned (not measured). Leaf variant: 40 ms, all hits (B held the chain) |

Trace-restore as a whole (CLI rebuilds the encoded recipe from call payloads, ships it, `spawn(handle:)`) was NOT timed; its engine-side work is the replay row above and is O(history): ~3.3 ms per step here, plus whatever the lazily bound tool chains cost on first use. Open does constant dagql work for this fixed binding set, NOT constant-time in general: it transfers/decodes the full history and may traverse a tool recipe to resolve its defining schema. Result count is bounded; serialized bytes and parse cost aren't.
