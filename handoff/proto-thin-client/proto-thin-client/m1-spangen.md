---
id: proto-thin-client/m1-spangen
kind: result
tags:
    - proto-thin-client
    - measurement
    - m1
    - m3
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M1 (spangen) — CLI inuse heap, normal vs thin, same build (a64810e = megamerge 1b3cdb6 + prototype), measured.**
How: `memoryCake.measureWorkload(cli: true, src: ws.directory("."), workload: handoff/proto-thin-client/scripts/cli-thin, env: [SPANS=N, EXPORTS=10] (+ DAGGER_AGENT_THIN=1, THIN=1 for thin))` — memory-cake got a `src` arg to build engine+CLI from the unpushed workspace. Same spangen stream as demo 15229 (synthetic agent-shaped spans + 42k/85k logs + 16k metric points), `dagger run` CLI with headless pretty TUI; heap = `/debug/pprof/heap?gc=1` inuse. Thin variant of the fixture skips the drain wait (the thin CLI never receives the spans; console showed 48 local spans). Script: scripts/measure-spangen.dang. One run each.

| run | baseline | live (session open) | after close | live − baseline | total alloc |
|---|---:|---:|---:|---:|---:|
| normal 100k | 10.3 MiB | **200.5 MiB** | 199.4 MiB | +190.2 | 5.6 GB |
| thin 100k | 11.3 MiB | **17.0 MiB** | 11.3 MiB | +5.7 | 125 MB |
| normal 200k | 9.0 MiB | **404.5 MiB** | 399.5 MiB | +395.5 | 14.8 GB |
| thin 200k | 11.1 MiB | **14.1 MiB** | 12.1 MiB | +3.1 | 148 MB |

- Measured two-point slope (200k minus 100k, per 100k spans): **normal +204.0 MiB live / +200.1 MiB after close; thin −2.9 MiB live / +0.8 MiB after close**. The thin differences are within run-to-run heap variation, not evidence that adding spans saves memory. Normal dagui focus: 175→371 MiB; `DB.newSpan` 107, `Fold.keepCall` 87, `spanWalker.info` 18 MiB at 200k. Total allocation column is approximate; raw alloc_space values from heapstat in MiB, in row order: 5558.2, 124.7, 14771.8, 148.0.
- Caveat: `dagger run` + spangen exercises only the INGEST side; in thin mode the CLI renders nothing of it. The agent-conversation side is measured separately (proto-thin-client/m1-recorded-agent).

**M3 (engine heap, same runs, `/debug/vars` HeapAlloc at end of the workload, single samples):** normal 100k 175 MiB vs thin 129 MiB; normal 200k 217 MiB vs thin 139 MiB → the engine holds **~45–78 MiB less** with a non-reading main client. Inferred cause (not profiled): the normal CLI's `display=presence` log push is served `indexed: true` (builds the store's log/span indexes) plus its span-query/log-query reads; the thin `display=control` stream is a plain range scan and nothing else reads. The engine still WRITES every row to the root client's store (route fan-out is unchanged: `telemetryUnread` exists only for nested clients), so not reading the push does not eliminate the main store. Store file sizes and index growth were not measured.
