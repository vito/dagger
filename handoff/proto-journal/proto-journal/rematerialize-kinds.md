---
id: proto-journal/rematerialize-kinds
kind: result
tags:
    - proto-journal
    - measured
    - rematerialize
    - variant-b
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**Which kinds of tool/workspace state can be referenced as data (re-materialized without derivation chain), measured** with `handoff/proto-journal/scripts/kinds.sh` (+ `kinds_a.sh`, module `scripts/notes/`) on the engine-lab engine, 2026-12-08. Each object gets K=5 steps of history in session A, is bound into a tiny conversation, checkpointed with `rematerialize:true`; B opens every checkpoint, A ends, B then uses each re-materialized object. Closure = result count of the object's dependency closure.

| kind | original closure | re-materialized closure | works in B after A ended? |
|---|---|---|---|
| value Workspace (directory-backed, 5 overlay edits) | 18 (Ws 6, Cs 5, Dir 7) | **4** (Ws 1, Cs 1, Dir 2) | yes: base + overlay files read |
| live Workspace (`currentWorkspace`, ClientID=A) + 5 edits | 17 | **4** | overlay files: yes. Host-backed reads: NOT exercised (the probe's host read failed with `stat … no such file` even inside A, as in engine-session's EXP-A) |
| Container, plain exec chain | N+4 (604 at N=600) | **1** | yes: 600 execs of state intact (`wc -l /state`=602 after 2 more), further `withExec` tool calls work |
| Container + cache volume mount + directory mount | 13 (Ctr 10, CacheVolume 1, Dir 2) | **2** (Ctr 1, CacheVolume 1) | yes: cache contents, mounted dir, rootfs state |
| Container + secret env (`setSecret`) | 10 (Ctr 9, Secret 1) | **2** (Ctr 1, Secret 1) | **only after B re-binds the secret**: opening in B fails `session … has not bound the session resources this result requires`; after B's own `setSecret(name, plaintext)` the same checkpoint opens and the exec sees the 12-char secret |
| Container + service binding | 11 (Ctr 10, Service 1) | **5** (Ctr 4, Service 1 — the Service keeps its own container chain) | yes: the service is started again in B on first exec (`wget http://web` → body). Not a live-process migration |
| Dang module object `Notes{count, tags, dir: Directory, box: Container}` after 5 `add`s | 124 (Notes 6, Ctr 7, Dir 7 + ~104 module/typedef results) | **108** (Notes 1, Ctr 1, Dir 2 + the same ~104 module results) | yes: `count/tags/summary` = `5|n5|5`; `add` from B → `6|inB|6`; a recorded `loop` on the reopened conversation called tools `add` then `summary` → `6|after|6` |

So: **as data/content (constant closure)** — Directory, File, Changeset, value and live Workspace overlays (engine-side content), Container rootfs/mounts/meta/config, module-object scalar/list fields and nested Directory/Container fields. **By handle only (constant, not history)** — the module itself (+ source, typedefs, ~100 results per module), CacheVolume, GitRef bases, Expertise, Service definitions (+ their own container chain). **Not carryable as data** — Secrets (session resources: the opener must re-bind them; the checkpoint carries only a reference), running services (restarted per session), host-backed live workspace reads (route through the owning client; untested here), MCP server sessions (per Dagger session; carried as a Service handle and re-dialed — code, not measured), Sockets (host-bound; code only). Kinds not implemented in the prototype (kept by handle with a note): File-list mounts, Volumes, any other object type (e.g. GitRef/GitRepository bound directly as a tool, Env, LLM-as-field).
