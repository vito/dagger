---
id: proto-journal/m2-migration
kind: result
tags:
    - proto-journal
    - measured
    - m2
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M2 — migration scenario, measured** (engine-lab from-source engine, restarted fresh before each run; `run.sh` VARIANT=leaf|a|b STEPS=600; workload of proto-journal/m1-closure). Session A builds 600 steps; session B takes X (leaf by handle | `__llmFromCheckpoint(cp_a)` | `__llmFromCheckpoint(cp_b)`) and `spawn(handle: H)`s the agent; A ends (+15 s); then `engine.localCache.prune` from a third session (+5 s, +80 s). Heap = `/debug/vars` HeapAlloc right after `/debug/pprof/heap?gc=1`. Results from `/debug/dagql/cache`. Two fresh-engine runs per variant (run1 / run2); HeapAlloc noise ≈ ±4 MB.

| point | leaf | (a) handles | (b) re-materialized |
|---|---:|---:|---:|
| baseline after prune (h0) | 15.4 / 13.4 MB | 15.5 / 15.6 MB | 15.5 / 15.3 MB |
| A live (600 steps, 31.9k results), B holds X | 217.7 / 217.3 MB | 212.0 / 212.0 MB | 212.6 / 212.2 MB |
| A ended +15 s: engine results | 6622 | 4218 | 3022 |
| … of which LLM / Workspace / Changeset | 2406 / 601 / 600 | 2 / 601 / 600 | 2 / 1 / 1 |
| … HeapAlloc | 121.4 / 121.5 MB | 94.6 / 94.9 MB | 92.2 / 92.3 MB |
| closure(X) | 4812 | 2408 | **6** |
| results B's own session holds | 3 (Agent, LLM×2) | 5 | 5 |
| after prune: engine results | 4819 | 2415 | **14** |
| after prune +5 s HeapAlloc | 113.8 / 111.6 MB | 87.4 / 87.3 MB | 52.2 / 52.0 MB |
| after prune +80 s HeapAlloc (run2) | 111.8 MB | 85.4 MB | **48.1 MB** |

Reading: ending A releases every session edge on tool-call exhaust in all variants (the 2410 persisted exhaust/container results stay until a prune — by design). What B's one handle keeps afterwards is exactly closure(X): leaf = LLM chain (2405) + all state history; (a) = all state history of the current workspace/container (2407); (b) = 6 results. Only (b) lets a prune bring the engine back to ~baseline result count (14). Heap retained by what B holds, above (b): leaf +63.7 MB, (a) +37.3 MB at +80 s (≈ 26 MB for 2405 LLM values incl. their cloned message slices; ≈ 37 MB for 2407 workspace/changeset/directory/container results ≈ 15 KB/result incl. snapshot bookkeeping). (b) still sits at 48 MB vs 15 MB baseline: not explained by results (14); likely high-water capacity / lagging release seen by memory-evidence (+8.5 MB) plus per-session stores — not investigated. Compare: memory-evidence's one-session 600-step DangEval workload was 60.4 MB live; the workloads are not directly comparable: here A runs scripted selectors, edits a workspace and container every step, checkpoints and opens both variants, and expands 1202 messages for the verification queries. Its 31,870 direct result edges and ~212 MB live include that measurement overhead; this is not a reproduction of the three recorded DangEval loops or a per-step heap estimate.
