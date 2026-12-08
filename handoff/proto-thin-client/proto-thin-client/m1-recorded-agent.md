---
id: proto-thin-client/m1-recorded-agent
kind: result
tags:
    - proto-thin-client
    - m1
    - measurement
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M1 — actual agent conversation.** Same CLI build in both modes; tui-qa pointed at engine-lab, empty `/tmp` workspace, three 200-step turns on ONE runtime, distinct tags to avoid caching the generated files. Not three independent agents. Hidden `--proto-model proto-steps:200:3:<tag>` generates a recording/ model. Type `run <tag>-1`, `run <tag>-2`, `run <tag>-3`, waiting each time for tool 199's result, `done`, and idle. Each tool runs a distinct `directory.withNewFile→file→contents` chain. This exercises the UI including the thin runtime snapshot reads, unlike demo 15229.

| Sampled CLI inuse_space (MiB) | Before first prompt | After 600 tool calls / 1,206 messages, still connected | Fresh-engine repeat, live |
|---|---:|---:|---:|
| Fold-on normal | 14.4 | 54.3 | 49.9 |
| Thin | 10.6 | 12.6 | 16.7 |

`tuiQa.heapProfile` uses `/debug/pprof/heap`, **not** `?gc=1` like memory-cake. No recorded-run after-close sample. These are not estimates of process RSS. The first thin run made 235 snapshot queries. Last read of 402 messages took 13 ms; of 1,206, 44 ms. Full-list reads can transfer quadratic bytes across successive steps; thin retains rendered lines for the entire focused conversation, not O(1) memory. Changing focus releases the previous lines. In the normal run the TUI reported 4,994 loaded spans beneath the command; top heap sites included DB.newSpan, wazero memory, midterm screens and log views.
