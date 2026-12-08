---
id: live-set/w1-raw
kind: note
tags:
    - live-set
    - w1
    - raw
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

W1 raw checkpoints (real `dagger agent`, repo root workspace, engine-lab restarted with the payload patch). steps = LLM.withResponse count in S (all agents).
| cp | steps | S | L1 | L2 | L2' | L2r | X | Xp | Xf | S persisted | heap MB (gc) | client records |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| s0 (idle prompt) | 0 | 23456 | 18969 | 18941 | 1096 | 40 | 4487 | 3594 | 893 | 1111 | 320.7 | 86 |
| c1 | 6 | 24069 | 19082 | 19034 | 1249 | 49 | 4987 | 3841 | 1146 | 1325 | 368.9 | 118 |
| c2 | 12 | 24717 | 19114 | 19048 | 1256 | 50 | 5603 | 4356 | 1247 | 1637 | 399.9 | 127 |
| c3 | 17 | 25123 | 19132 | 19052 | 1256 | 50 | 5991 | 4607 | 1384 | 1802 | 418.9 | 136 |
| c4 | 32 | 25980 | 19243 | 19099 | 1277 | 58 | 6737 | 4957 | 1780 | 2079 | 455.0 | 195 |
| c5 | 40 | 26768 | 19277 | 19109 | 1281 | 58 | 7491 | 5524 | 1967 | 2423 | 512.4 | 214 |
| c6 | 52 | 29729 | 19469 | 19237 | 1281 | 58 | 10260 | 6683 | 3577 | 3252 | 613.6 | 263 |
| end | 55 | 30057 | 19481 | 19240 | 1280 | 58 | 10576 | 6918 | 3658 | 3405 | 602.0 | 268 |
End: 137 tool results, 15 withWorkspace, 3 agents. NEW since s0 (ID above the setup high-water mark): S +6601, L1 +472 (LLM 269, Workspace/Changeset/Directory 43 each, File 36, Secret 14), L2 +259, L2' +55, X +6129 (Xp 3364, Xf 2765). New X labels: SearchResult.search[n] 1586 (Xf), Directory.withDirectory 1058, Directory.directory 602, ModuleSource.asModule 408, Workspace.moduleSource 324+54, ModuleSource._implementationScoped 336, Directory.exists 300, DiffStat.* ~300, LLM.contextTokens/contextWindow/provider/tokenUsage 48 each, Editor.read 38… Structural est: S_new 23.9 MB, X_new 22.1 MB (Xp 12.4, Xf 9.7), L1_new 1.8 MB. Heap (sampling-rate-adjusted pprof estimated 585.5 MiB; /debug/vars read after rendering this text profile was 654 MiB): dominated by schema construction allocs (ObjectResult.call 356 MB cum; SchemaIntrospectionJSONFile 172 MB; buildSchemaAST 121 MB; ForkObjectType 41 MB…).
s0 payload: S 22.5 MB (L1 14.5 MB, Xp 8.05 MB) — module schema JSON blobs. Agents: one principal and two staff workers in the same session.
