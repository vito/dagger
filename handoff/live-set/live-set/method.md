---
id: live-set/method
kind: note
tags:
    - live-set
    - method
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

Engine v1.0.0-beta.32+1b3cdb69.dirty. Only `scripts/liveset_debug.patch` was applied to product files for the experiment; apply it before starting engine-lab. It exposes `AgentRuntime.self/seed/last` result IDs via `/debug/agents` and `sharedResult.payloadBytes` in the cache snapshot. `scripts/validate_expA.sh` over the two-session EXP-A fixture found leaf closure **29** (LLM 13, Workspace 6, Container 5, Directory 3, Changeset 2). Exact current state roots ws2 and c2 gave 13 results plus one LLM; the spawned runtime's seed was also its current conversation. Our S was 101, not necessarily the original 98: the validated invariant is the leaf closure.

All sets below count unique engine result IDs, intersected with the target session's `shared_result_ids`. Walk *all* `explicit_dep_ids`, not only receiver frames. L1 roots = every agent's `last` and `self` including idle workers; no arbitrarily selected newest Agent/LLM. For the synthetic loops there is no runtime or Agent; gated runs use the actual returned LLM handle decoded at each boundary. For W1 scopes are per session, not per client. Agent and cache debug snapshots and heap reads are sequential, not atomic; intermediate real checkpoints can include in-flight work.

**L2 root selection matters.** `core/llm.go:1270` attaches workspace, each tool receiver AND its class module, expertise and skill directories. The 55-step W1 retained every non-LLM direct dependency as current executable environment. This L2 is an *upper bound*, not the narrower state-only L2 in the request. The strict W1 repeat included only the configured tool types + Workspace (aggregate counts in `data/strict-*.json`), excluding Module, Expertise and skill Directory roots; one LLM per runtime is counted without traversing its receiver. If a tool itself references an LLM, that dependency still counts. W2 gates explicitly select Workspace + GoCli, W3 neither. L2' (`L2cut`) is a proxy: recursively omit edges between results of the same type within those closures; this cuts known derivation chains but can cut genuine same-type inputs or retain cross-type history. A second, absolute count floor (`L2r`) keeps only terminal roots and one LLM per agent. Neither proves those values can be rematerialized or migrated.

X = S − L1. Xp = X intersect closure of EVERY persisted-edge result in the engine, including transitive dependencies with no persisted edge of their own. Xf = the rest (eligible for immediate release, *if* no other owner). Xp is not bytes returned at rotation. Prune eligibility still depends on other live roots, unpruneable edges, policy/leases; we did not measure how many Xp could actually be evicted. Release/hold checks in W2 and W3 distinguish the two empirically.

At a checkpoint we took `/debug/dagql/cache`, forced GC (`pprof/heap?gc=1`, or `/debug/gc` in gated recordings), read `/debug/vars` HeapAlloc, `/debug/client-lifecycle` target session records. HeapAlloc is whole-engine MiB, not RSS or per-set bytes. Structural subtotal in KiB: `(3072 R + 512 distinct associated terms + reported payload)/1024`, omitting the engine-wide high-water class slots which cannot be allocated to these sets; terms may be shared. The alternative `4.7 kB/result` is a coarse borrowed calibration, not measured bytes for each type. Every reported count, fraction and heap sample is from these runs. See `live-set/checkpoints` and `scripts/report.py` for proportions and slopes.
