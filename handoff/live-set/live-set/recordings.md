---
id: live-set/recordings
kind: result
tags:
    - live-set
    - measurement
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

Run `GATED=1 sh recwork.sh heavy 200` (or `floor`) inside `dagger run` with the engine-lab CLI/debug service and the patched engine. Driver creates a git-initialized tiny Go project. In gated mode, the desired outputs are `{rows,finaltypes,finalfields,end.json}` in the printed RESULT_DIR inside that driver, and the release audit on stdout. **W3 first on fresh engine, then W2 on the same engine without a prune.** The scripts use a `recording/` model with unique per-step tool calls; a terminal `lastReply=done` is not proof the calls worked. Confirm `withWorkspace`, `withExec`, file/changeset fields and their counts. No live model calls. Unlike W1 there is no CLI agent runtime; one logical conversation. At each exact 25-step boundary the driver pauses (requests nested `LLM.step` returning `id`, rather than `loop`), decodes the returned handle, and takes the snapshot before asking for another step. Not a different conversation at each checkpoint. Step 201 = terminal text reply. For every measured fraction, both model and counterfactual checkpoint, see `live-set/checkpoints`.

**W2.** Each of 200 DangEval invocations updated `ws` with a new file, called the actual go-cli module (`go test ./...` returning a Changeset), evaluated an independent Alpine `withExec`/stdout, and inspected the changeset. 200 new Workspace versions and 400 Container.withExec in Xp. End roots: the returned LLM leaf (no Agent), bound GoCli and current Workspace. L2=697; cut 37, absolute floor 3. 25→200 gained 28 S, 6 L1, 3 L2, 0 cut, 22 X (13 Xp, 9 Xf) per step averaged over each 25-step interval. Structural-subtotal slopes in the same order: 100.05/21.52/10.52/0/78.53 (46.50/32.02) KiB/step; no class-slot estimate. End S subtotal=31,640 KiB. Engine HeapAlloc 39.7 MiB after setup → 189.0 MiB at end (193.3 at 200); target records 3→603.

**Physical release check.** Before A closed, session B loaded just A's final leaf handle, reading lastReply. At A-close +90s heap=98.6 MiB. All 1,301 L1, all 5,239 Xp survived, only 2 of 1,914 Xf survived (B owned extra results while reading the leaf); after B-close +90s heap=88.6 MiB, **0** Xf remained. No prune; 495 L1 results also survived after B closed under persisted edges. This is not an Agent registry migration. A second uninterrupted `loop` run on an already schema-warm engine reached S=5,653, L1=1,225, Xp=2,621, Xf=1,807 at 201: the absolute S at setup depends on warmth. Don't use a fixed intercept for all engines.

**W3.** 200 unique `directory.withNewFile → file → contents` snippets, no workspace or bound tool; only the returned LLM leaf at end. Target records 1→201. 25→200: exactly **5 S = 2 LLM + 3 persisted-closure exhaust per step**. L2=L2'=1 throughout. S/L1/L2/L2cut/X/Xp/Xf estimated structural-subtotal slopes 18.04/7.50/0/0/10.54/10.54/0 KiB per step; 4,192 KiB subtotal at end. End S=403 LLM + 201 each Directory/File/String. L1=403 LLM; L2 and cut=one LLM. Xp=201 Directory, 201 File, 200 String; Xf=one terminal `lastReply` String. B explicitly read this String so **all** S survived while B held the leaf. After B closed: exactly 602 (Xp) remained. Engine HeapAlloc 14.2→31.3 MiB end; after holding only B +90s, 30.6 MiB; no sessions except observer +90s, 24.1 MiB. Live heap varied between adjacent GCs. A single such difference is not bytes per result.
