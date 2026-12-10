---
id: proto-journal/m1-closure
kind: result
tags:
    - proto-journal
    - measured
    - m1
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M1 — dependency closure of one result (count by type), measured.** From-source engine (engine-lab, HEAD e603732 = megamerge 1b3cdb6 + prototype), run 2026-12-08, script `handoff/proto-journal/scripts/run.sh` (VARIANT=b STEPS=600 MILESTONES='10 100 300 600') → `build.sh` in session A. Closure = transitive `explicit_dep_ids` over `/debug/dagql/cache`.

Workload per step i (selectors `LLM.step` records): exhaust `directory.withNewFile(x.txt).file.contents`; `ws_i = ws_{i-1}.withNewFile(notes/f_i)` on a value workspace (`directory.withNewFile(README).asWorkspace`); `c_i = c_{i-1}.withExec(echo i >> /state)` on an alpine container; `L = L.withResponse([TOOL_CALL]).withToolResult.withTools(c_i).withWorkspace(ws_i)`. Leaf ends with `withResponse([TEXT done])`.

| N | today's leaf | reopened (a) state by handle | reopened (b) re-materialized | current state alone (ws_N ∪ c_N) |
|---|---|---|---|---|
| 10 | 91 (LLM 44, Workspace 11, Changeset 10, Directory 12, Container 14) | 48 (LLM 1 + 47) | **6** | 47 |
| 100 | 811 (LLM 404, Ws 101, Cs 100, Dir 102, Ctr 104) | 408 | **6** | 407 |
| 300 | 2411 (LLM 1204, …) | 1208 | **6** | 1207 |
| 600 | 4812 (LLM 2405, Ws 601, Cs 600, Dir 602, Ctr 604) | 2408 (LLM 1, Ws 601, Cs 600, Dir 602, Ctr 604) | **6** (LLM 1, Workspace 1, Changeset 1, Directory 2, Container 1) | 2407 |

Reading: (a) removes the LLM chain (4 LLM results/step → 1) but keeps ≈4 results/step because the CURRENT state's own derivation chain is O(history) (ws_N → ws_{N-1} …; c_N → c_{N-1} …). (b) is constant: 6 for every N. **PASS for (b), FAIL for (a)** on "closure stops growing with N". Messages of the leaf and of both reopened conversations hashed identical at every milestone (n=21/201/601/1202 messages).
