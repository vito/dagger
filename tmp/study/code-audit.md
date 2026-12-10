# Agent-checkpoint branch: code audit

Subject: `vito/dagger @ tmp/agent-checkpoint-v2`, HEAD `66612db`, measured against base
`1b3cdb693b00cbe2408a0729f1ff2890fe3c3345`. ≈200 commits (`e603732` 2026-12-08 04:36 →
`66612db` 2026-12-10 03:34), 172 files, **+23,611 / −392**. All `file:line` references are
to HEAD. This document reports what exists; it proposes nothing.

Reading notes up front, because they colour everything below:

- The branch contains **three generations** of the same idea stacked on each other, none
  removed: (1) the `proto-journal` prototype (JSON conversation + engine handles +
  "rematerialize"), now unreachable; (2) the "battery"/"recording checkpoint" format
  (portable, keyless-recording-model only, hard-pinned tool modules), still reachable
  through an env-gated test seam; (3) the "local automatic agent checkpoint" that the CLI
  actually uses, which reuses (2)'s codecs with a context flag that relaxes them.
- The product path is **engine-local only**: a private directory on the engine's state
  volume, one head per trace ID. Nothing in product code pushes to a registry, a remote,
  or Cloud. All "remote/OCI/registry" transport exists only in integration tests.
- `core/agent_checkpoint.go:21`: *"This branch assumes a dedicated engine: its main
  clients share a store. A trace ID is a locator, not an access-control credential."*

## 1. File inventory

### 1.1 Totals (verified: rows sum to +23,611 / −392)

| Subsystem | Non-test +/− | Go test + |
|---|---:|---:|
| `core/checkpoint_*` (23 source, 14 test files) | 7,605 / 0 | 2,745 |
| `core/agent*` | 760 / 4 | 351 |
| `core/` other (git, llm, modfunc, credential, prototype leftovers, workspace) | 1,560 / 28 | 324 |
| `core/schema` | 389 / 33 | 334 |
| `core/integration` (tests only) | — | 2,335 |
| `dagql/` (excluding idtui) | 989 / 12 | 403 |
| `dagql/idtui` (TUI) | 118 / 2 | 40 |
| `engine/` (excluding generated) | 997 / 20 | 455 |
| `engine/session/git/git.pb.go` (generated) | 555 / 140 | — |
| `internal/cmd/dagger` (CLI) | 1,205 / 147 | 499 |
| `hack/*.py` (dogfood/acceptance harness) | 1,169 | — |
| `handoff/proto-journal/` (194 md notes + 581 scripts) | 775 | — |
| `.dagger/modules/dagger-dev/main.dang` | 3 / 1 | — |

Split: **non-test product code 14,181** (555 generated protobuf, ≈1,056 unreachable
prototype §6.4; ≈12,570 otherwise); **Go tests 7,486**; harness scripts 1,750; notes 194.

### 1.2 `core/checkpoint_*` (all new; 7,605)

| File | + | Purpose |
|---|---:|---|
| `checkpoint_manifest.go` | 492 | Top-level save/load (`saveCheckpointSnapshot`, `loadCheckpointSnapshot`), `checkpointImage` manifest, writer `edge()` / reader `value()` type switches, payload registration |
| `checkpoint_receipt.go` | 318 | `OpenCheckpointStore`; `verifyCheckpointManifest`: full structural + byte verification of a revision, run on every Commit and Load |
| `checkpoint_value.go` | 225 | `frozen[P]` generic wrapper, `snapshotEdge`, registration of each payload as a dagql `PersistedObjectFamily`, strict JSON decode |
| `checkpoint_snapshot.go` | 72 | `CheckpointSnapshotWriter` / `Reader` structs; `checkpointAttach` (install a reconstructed value under a random synthetic call frame) |
| `checkpoint_agents.go` | 532 | Roster: `checkpointRoster/Agent/Message/Subscription`; atomic registry cut; quiescence refusals; `restoreCheckpointAgents` (rebuild runtimes, mailboxes, subscriptions, peer refs) |
| `checkpoint_conversation.go` | 378 | `checkpointConversation`: messages, model handling (live vs recording), tools, skills, expertise, workspace edge |
| `checkpoint_workspace.go` | 357 | `checkpointWorkspace`: Git-base vs Directory-base, overlay, metadata; refusals for host/client routes and user config |
| `checkpoint_workspace_image.go` | 585 | Git workspace as a hand-built OCI image: base layer + delta layers, incremental "independent edit" appends, view metadata, restore |
| `checkpoint_filesystem_image.go` | 392 | OCI manifest/config writer+verifier ("closed profile"), tar walker/validator, append-profile limits, `maxWorkspaceImageLayers = 8` |
| `checkpoint_filesystem.go` | 469 | `checkpointFilesystem` leaf: copy a File/Directory selection into a parentless snapshot, export as single-layer `ValueBundle`; portability checks; import |
| `checkpoint_selection.go` | 162 | `checkpointSelection`: replayable `subdirectory`/`file` selection against an already-saved parent Directory |
| `checkpoint_changeset.go` | 59 | `checkpointChangeset` = before/after Directory edges |
| `checkpoint_git.go` | 356 | `checkpointGitRef`: full-history pack of the pinned commit as a File leaf; strict import into a bare repo; gitlink image |
| `checkpoint_opening_checkout.go` | 223 | `checkpointCheckoutMatch`: fingerprint of the *destination client's* HEAD checkout; resolve/compare; writer side is test-only (§6.4) |
| `checkpoint_opening_delta.go` | 332 | `openingCheckoutDelta`: one tar layer of edits over the opening checkout; submodule/hardlink/xattr refusals |
| `checkpoint_module.go` | 403 | `checkpointDangModule/Object`; hard-coded pins for `editor`, `committer`, `staff`; module-object freeze/thaw; credential slot install |
| `checkpoint_module_fields.go` | 331 | Hard-coded private field layouts of those three modules; Committer workspace edges; Staff agent-handle peers |
| `checkpoint_dang_source.go` | 73 | Inventory check of a pinned Dang module dir; hand-built "inert" `ModuleSource` |
| `checkpoint_installed_module.go` | 410 | "Installed" descriptor (identity digest); re-discovery at destination; verification of local config/source paths against HEAD; plain-JSON state filter |
| `checkpoint_captured_module.go` | 486 | "Captured" descriptor: source closure of a builtin-Dang module saved as Directories; definition witness digest; rebuild via `asModule` |
| `checkpoint_expertise.go` | 263 | `checkpointExpertise`: module + role URI + identity; rebuild `Expertise` from a `ModTree` |
| `checkpoint_credential_slot.go` | 554 | Symbolic Secret "slot" for exactly one module (`contributor`), scope matching against user config, lazy re-resolution at dispatch |
| `checkpoint_memo.go` | 133 | Per-registry memo of the previous save's projections (pack, base layer, image chain) to avoid re-exporting |

Tests (2,745, 14 files): largest are `_git` 458, `_workspace_image` 456, `_filesystem` 316,
`_filesystem_image` 275, `_conversation` 259, `_receipt` 181, `_module` 177.

### 1.3 `core/agent*` (760 / 4)

| File | +/− | Purpose |
|---|---:|---|
| `agent_checkpoint.go` (new) | 518 | Store location, writer goroutine, flush/exit/park/seal/rejoin entry points, logging |
| `agent_checkpoint_discovery.go` (new) | 95 | List checkpoint traces; "services idle" probe; list restored agents |
| `agent_workspace_sync.go` (new) | 53 | Server-side "synced workspace" (save baseline) + `ExportWorkspace` under an export latch |
| `agent.go` | 85 / 4 | Writer/memo fields on `AgentRuntimes`; `notifyCheckpoint()` hooks; `syncedWorkspace`, `exporting`, `unusedComposition`, `loopClientID`; `CompleteComposition(baseline)`; `ReloadWorkspace` |
| `agent_control.go` | 6 | Cancel writer at control close |
| `agents.go` | 3 | Skill-directory equality for `unavailable` slots |

Tests: `agent_checkpoint_test.go` 260, `agent_compose_test.go` +90, `agent_control_test.go` +1.

### 1.4 `core/` other (1,560 / 28)

| File | +/− | Purpose |
|---|---:|---|
| `module_credential.go` (new) | 195 | `ReadClientUserConfig`; `configuredSecretProof` / `constructorCredentialStamp`: an implicit-input "proof" that a constructor Secret came from a user-config setting |
| `modfunc.go` | 73 / 9 | Thread that proof through user-default resolution; inject restored credential at dispatch; `valueWorkspaceLock` implicit input |
| `workspace_context.go` | 46 | `ValueWorkspaceLock`: bind tool lock lookups to the conversation's value workspace |
| `git_local_gitlinks.go` (new) | 131 | `discardCheckoutGitDir`, `pinnedGitlinks`, `copyPinnedGitlinks` (submodule content from a saved tree) |
| `git.go`, `git_remote.go` | 42 / 3, 1 / 1 | `GitlinkSnapshot` persistence on local repos; `finishGitCheckoutWithSubmodules`; use `discardCheckoutGitDir` |
| `git_local.go` | 31 / 2 | `LocalGitRepository.Gitlinks`; alternate checkout path that copies gitlinks instead of fetching submodules |
| `llm_skills.go` | 40 / 5 | `ownedSkillDirectory.unavailable`, `unavailableSkillSource` |
| `llm.go` | 22 | `checkpointRecordingOnly`; recording-only short-circuits in `Route/Endpoint/SmallModelRoute`; `defaultLLMRoute` split |
| `mcp.go` | 8 | Apply `withValueWorkspaceLock` in `Tools` and `CallContent` |
| `object.go` | 8 / 1 | `ModuleObject.restoredSlot`; refuse to persist/convert an object holding one |
| `query.go` | 7 | `Server.AgentCheckpointDir()`, `Server.SecretOwnerMetadata()` |
| `workspace_export.go` | 18 | Refuse exporting edits below a gitlink |
| `stored_snapshot.go`, `persisted_visitors.go` | 3 / 7, 3 | Share guarded part opener; visit `gitlinkTree` ref |
| `llm_checkpoint.go` (new) | 312 | **Dead prototype**: `proto-journal/v1` JSON checkpoint with engine handles |
| `llm_journal.go` (new) | 238 | **Dead prototype**: JSONL journal under `/var/lib/dagger/proto-journal` |
| `rematerialize.go` (new) | 382 | **Dead prototype**: copy a value without its derivation chain |

Tests: `materialized_snapshot_test.go` 165, `module_credential_test.go` 134, small edits 25.

### 1.5 `core/schema` (389 / 33)

| File | +/− | Purpose |
|---|---:|---|
| `llm.go` | 177 / 2 | Registers 7 `__agentCheckpoint*`/`__agentPark*` Query fields, 2 env-gated `__recordingCheckpoint*`, `LLM.__spawnWithWorkspaceBaseline`; ≈90 lines of unregistered prototype handlers |
| `agent_checkpoint_discovery.go` (new) | 22 | 3 discovery Query fields |
| `agent_workspace_sync.go` (new) | 81 | `Agent.__agentWorkspaceBaseline`, `__exportWorkspace`, `__reloadWorkspace` |
| `workspace_checkpoint.go` | 67 | `openingGitBase` probe path inside `Workspace.snapshot` (reconstruct pristine HEAD from an unauthenticated HTTPS remote) |
| `git.go` | 17 | Gitlink snapshot in ref/commit digests; carry `Gitlinks` through `withContents` |
| `workspace_overlay_modules.go` | 8 / 4 | `requireKind: GIT` during checkpoint module discovery |
| `secret.go` | 7 / 1 | Random (non-content) handle for a restored-binding secret |
| `agent.go`, `container.go`, `git_commit_create.go` | 3 each | Field registration; lock scope; carry `Gitlinks` |
| `workspace_user_config.go` | 1 / 26 | Moved config reader to `core.ReadClientUserConfig` |

Tests: `checkpoint_agents_test.go` 297, others 37.

### 1.6 `dagql/` (989 / 12) and TUI (118 / 2)

| File | +/− | Purpose |
|---|---:|---|
| `cache_materialized_graph.go` (new) | 437 | `Export/Import/CheckMaterializedGraph`: a closed single-root graph of inert persisted objects as a `ValueBundle`, admitted by a policy callback |
| `cache_snapshot_value.go` (new) | 253 | `ExportSnapshotValue`, `ExportDetachedSnapshotValue`, `ImportSnapshotValue`, `CheckSnapshotValue`: one directory snapshot ⇄ standalone bundle + uncompressed layers |
| `session_resource_stage.go` (new) | 190 | `RequiredSessionResources`; `StageSessionResources` → `Commit`/`Abort` |
| `cache.go` | 32 / 12 | `bindSessionResourceLocked`, `staged` flag, batch handle add |
| `cache_debug.go` | 26 | `SyntheticOp` in debug snapshots; `DebugSessionResultInstallSets` |
| `cache_persistence_codec.go` | 10 | `PersistDecodeContext.graphRefs` (decode against a staged row set) |
| `operation_lease.go` | 7 | `WithFreshOperationLease` |
| `cache_proto_anchor.go` (new) | 34 | **Dead prototype**: `ProtoAnchor`/`ProtoUnanchor` |
| `idtui/checkpoint_history.go` (new) | 71 | Render restored messages as synthetic "Checkpoint:" rows |
| `idtui/frontend_pretty.go` | 47 / 2 | `checkpointConversation` prefix; exit guard hook |

Tests: `cache_materialized_graph_test.go` 291, `session_resource_stage_test.go` 83, others 69.

### 1.7 `engine/` (997 / 20, plus generated 555 / 140)

| File | +/− | Purpose |
|---|---:|---|
| `agentcheckpoint/store.go` (new) | 497 | Content-addressed local store: `blobs/`, `revisions/`, `heads/`, CAS commit, scoped verifying reader |
| `session/git/git_checkpoint_inputs.go` (new) | 204 | Client-side: compare selected paths to HEAD without index/filters (`checkpointInputsClean`) |
| `session/git/git_pack.go` | 76 / 3 | `CheckoutState` gains opening-base and verify-paths modes |
| `session/git/git.proto` (+ `git.pb.go`) | 12 | `CheckoutStateRequest{include_opening_base, verify_paths}`, response `{head_sha, remotes, upstream_remote, paths_match_head, opening_remote}` |
| `engineutil/client.go` | 33 / 10 | `GitOpeningBase`, `CheckGitModuleInputs` |
| `server/session.go` | 65 / 4 | `clientRuntime.valueWorkspaceLock`; lock lookups via value workspace; retirement log |
| `snapshots/fsdiff/compare*.go` | 72 | `CompareArchive`, `CompareGitTree`, `CompareCheckoutContent`, `SameArchiveEntry` |
| `server/secret_approval.go`, `approvals.go` | 15 / 2, 9 | `SecretOwnerMetadata`; approval kind `restored-tool-secret` attributed to the tool function |
| `server/server.go`, `client_scope.go`, `lifecycle_debug.go`, `session/git/git_capture.go` | 4, 2, 7, 1 | `AgentCheckpointDir()` = `<root>/agent-checkpoints`; plumbing; debug; `--ignore-submodules=none` |

Tests: `store_test.go` 341, `git_pack_test.go` +93, others 21.

### 1.8 CLI `internal/cmd/dagger` (1,205 / 147)

| File | +/− | Purpose |
|---|---:|---|
| `agent_checkpoint.go` (new) | 348 | GraphQL calls for start/flush/exit/park/restore/rejoin; exit guard; attach restored agents; history display; picker merge |
| `agent_park.go` | 354 / 65 | Parker gains checkpoint mode and turn-count "rotation"; two-phase prepare/seal; rejoin via checkpoint |
| `shell.go` | 91 / 8 | Exit admission (`inputMu`, `promptUsed`, `exitInProgress`), `/exit --force`, `flushBeforeExit` |
| `functions.go` | 71 / 4 | Start checkpoints at prompt start; baseline bootstrap; final flush on exit |
| `session_agent.go` | 59 / 6 | Server-side export/reload when baselines enabled; rotation work reservations |
| `session_agent_workspace.go` (new) | 81 | Raw queries for baseline/export/reload/spawn-with-baseline |
| `engine_reconnect.go` | 46 / 4 | `checkpointClientParams` (strip module loading on restore); fold-read gate during rotation |
| `shell_fs.go`, `shell_state.go`, `shell_commands.go`, `shell_exec.go` | 42/11, 13, 3, 3/1 | `useCheckpointShell` (core-only shell after rejoin), help text |
| `agent.go` | 37 / 13 | `_DAGGER_AGENT_ROTATE_TURNS`; picker uses checkpoints; help text |
| `llm.go` | 34 / 34 | `checkpointBaselines`; attach reads server baseline |
| `restore.go` | 23 / 1 | `resumeAgentTrace`: try checkpoint first, else trace-native |

Tests: `agent_checkpoint_test.go` 241, `agent_park_test.go` +216, others 42.

### 1.9 Tests, harness, notes

- `core/integration` (2,335): `agent_checkpoint_test.go` 430, `checkpoint_workspace_oci_test.go`
  600, `checkpoint_cost_test.go` 429, `checkpoint_remote_test.go` 344 (a test-only HTTP sync
  sidecar), `workspace_oci_test.go` 254, `workspace_registry_meter_test.go` 117,
  `checkpoint_captured_tool_test.go` 107, `checkpoint_dang_workspace_test.go` 54.
- `hack/agent-checkpoint-dogfood.py` 625: disposable-engine acceptance/benchmark (rotate vs
  control arms, RSS/heap). `hack/agent-checkpoint-credentials.py` 544: offline
  credential-resume matrix against the pinned Contributor module.
- `handoff/proto-journal/`: notes and scripts from the first prototype (M1 closure counts,
  M2 migration heap, journal, rematerialize kinds, "what broke").

## 2. End-to-end flow at HEAD

### 2a. What triggers a save

One writer goroutine per session agent registry, created by
`StartAgentCheckpoint` (`core/agent_checkpoint.go:100`) when the CLI calls
`__agentCheckpointStart(workspaceBaselines:true)` at prompt start
(`internal/cmd/dagger/functions.go:1584-1591`). It is skipped for nested sessions and when
the store is disabled. The writer holds a detached client-scope lease
(`engine.ClientLeaseAgent`, `agent_checkpoint.go:113`) and runs each save under its own
operation lease (`:129`).

Cut kinds (`checkpointRequest.cutKind`, `:302`):

| Kind | Trigger | Path |
|---|---|---|
| `automatic` | `ars.notifyCheckpoint()` (buffered wake, coalesced) from: wait edge released (`core/agent.go:499`), agent created (`:746`), subscription installed (`:1062`), event queue drained (`:1156`), any transition into `IDLE`/`PAUSED` (`:1442`), workspace export finished (`agent_workspace_sync.go:44`), roster restored (`checkpoint_agents.go:514`), writer start (`agent_checkpoint.go:153`) | writer loop `:362-433` |
| `flush` | CLI `__agentCheckpointFlush` — after a rejoin to claim the head (`agent_park.go:763`) and as the fallback exit path | `FlushAgentCheckpoint :161` |
| exit | CLI exit guard (`exit`, `/exit`, Ctrl+D) calls `__agentCheckpointExit`; **exit is refused if the cut fails** unless `/exit --force` (`agent_checkpoint.go` CLI `:65-93`, `shell.go:912-960`). Only exception: a "verified unused prompt" (`ExitAgentCheckpoint :168`, `unusedPrompt :196`) | |
| `park` | Idle timer (default 15 min, `--idle-disconnect`) → `__agentParkPrepare(rotation:false)` → `__agentParkFinish(seal:true)` → disconnect | `agent_park.go:346-456` |
| `rotation` | Same as park but triggered by a **turn counter**: default every 10 completed user turns (`agentRotateTurns`, `agent_park.go:99`; env `_DAGGER_AGENT_ROTATE_TURNS`), fired immediately when the session goes idle (`leave :329-339`); stricter cut | `PrepareAgentPark(true)` |

So: effectively "every time any agent in the roster settles to IDLE/PAUSED", plus
explicit flushes at exit/park/rotation. Not mid-turn, never while anything is in flight.
A cut is only taken if **the whole roster** is quiescent (`checkpointCutFor`,
`checkpoint_agents.go:114`): every runtime's mutex is `TryLock`ed (else
`errCheckpointBusy`, retried every 20 ms, `agent_checkpoint.go:459-474`); no waits in
flight; and per agent (`checkpointAgentLocked :151`) not exporting, closing, composing,
stepping, draining, with an open turn, with an edit, with lifecycle events queued, and in
state `IDLE` or `PAUSED`. A rotation cut additionally requires every agent `IDLE`, empty
mailbox, loop driven by the main client, and a recorded save baseline (`:138`).

Writer bookkeeping: it owns the CAS expectation (`prev`), "fences" itself permanently on
`ErrConflict` / `ErrIndeterminate` / `ErrCorruptHead` (`:425`), and supports a two-phase
`prepare` → `finish(seal|abandon)` protocol so the CLI can disconnect from exactly the
receipt it approved (`:374-397`).

### 2b. What is captured, per kind

The cut produces a `checkpointRoster` plus one "tip" (`rt.last` conversation) and
optional baseline workspace per agent. Each tip is walked by
`CheckpointSnapshotWriter.edge` (`checkpoint_manifest.go:242`), a closed type switch:
`LLM`, `Workspace`, `GitRef`, `Expertise`, `Changeset`, `Directory`/`File`, `ModuleObject`;
anything else → `unsupported checkpoint value` (`:331`). Before the switch, `edge` reads
`cache.RequiredSessionResources` for the value: any requirement other than an
`agent-reference:<incarnation>:<handle>` of this roster makes the value non-portable
(`errCheckpointSessionResource`, `:305-311`) unless it is the one recognised credential
slot. Cycles are rejected (`:266`).

| Kind | Captured as | Notes / code |
|---|---|---|
| **LLM messages** | `Messages []*LLMMessage` verbatim in JSON (all blocks incl. tool calls/results, thinking signatures, media) | `checkpoint_conversation.go:116`. Whole history rewritten in every cut; graph blob capped at 64 MiB (`checkpoint_manifest.go:28`) |
| **Model/provider** | *Not stored* for live models: `Live: true`, source route deliberately dropped; restore binds the **destination's default route** from its own config (`:227-269`). Recording models: name + effort stored | Save refuses if model/provider are both unset (`:122`) or a recording-shaped name is ambiguous (`:128`). Rotation refuses if any agent is not on the default route (`agent_park.go:497`) |
| **Tool bindings** | `[]checkpointTool{Value edge, Owner, Type, Except, Version}` | Lazy tool recipes refused unless already a handle (`:180`). Duplicate tool types rejected at verify (`checkpoint_receipt.go:194`) |
| **Module-object tool state** | `checkpointDangObject{Module, Type, Fields map[string]any, Workspaces, Credential}` | Three paths, §3 M9–M11. Fields are either a hard-coded layout (editor/committer/staff) or plain JSON only; any string that decodes as a call ID is refused (`checkpoint_installed_module.go:365-368`) |
| **Expertise** | `checkpointExpertise{Module, URI dag://<mod>/<role>, Identity, TypeDimension, Workspace|ContextWorkspace edge, Receiver edge}` | Only main-object roles, no collections/dimensions (`checkpoint_expertise.go:65-116`); rebuilt from a `ModTree` and identity-compared (`:234-263`) |
| **Skills** | `[]checkpointSkill{Value Directory edge, Owner, Unavailable}` | A skill directory with a pending producer or session resources becomes `Unavailable` (slot kept, content dropped; model is told) (`checkpoint_conversation.go:194-206`, `llm_skills.go`) |
| **Workspace** | `checkpointWorkspace` (§2c). Must already be a value workspace: no host path, ClientID, mounts, compat workspace, client modules (`checkpoint_workspace.go:198-203`) | Git base → `GitRef` edge + OCI image; Directory base → Directory edge + Changeset edge |
| **Git base** | `checkpointGitRef{SHA, Pack edge, GitlinkImage, DiscardGitDir}`: a **full-history pack** of the pinned commit, built in a scratch bare repo, `index-pack --strict` (`checkpoint_git.go:216-248`) | Restored as a local bare repo with **no remotes** (`:306-356`). Refuses authenticated/SSH/service-bound remotes (`:184`) |
| **Pending edits** | Git base: OCI image `[base tar, delta tar…]` ≤ 8 layers, restored as `Changeset(before, after)` (`checkpoint_workspace_image.go:145`, `:541`). Directory base: `checkpointChangeset{Before, After}` of two full Directory leaves | |
| **Save baseline** | `checkpointAgent.Baseline` → a second Workspace edge per agent (`rt.syncedWorkspace`) | New server-side state so "what Ctrl+S would save" survives the cut |
| **Secrets** | **Never.** Only a symbolic slot `{Setting, Field, Scope{Origin digest, Env digest}}` for one hard-coded module | §3 M12. Any other Secret reachable from the tip refuses the whole cut (`checkpoint_manifest.go:305-311`) |
| **Services** | **Never.** Service-bound Directory/File/workspace content is refused, except a *completed* output on a local agent save (`checkpoint_filesystem.go:63-67`, `:138-152`). Park/rotation refuse while any service is starting or running (`agent_checkpoint_discovery.go:44`, `agent_park.go:484`, `:518`) | |
| **MCP servers** | **Refused**: any `mcpServers`, `standalone`, `scopeBase`, continuation, `selfLLM`, `stateChanged`, `returned`, `lastResult` → `live or unsupported MCP state` (`checkpoint_conversation.go:113`) | |
| **Containers, CacheVolumes, Sockets, any other core type** | **Unsupported** (not in the `edge` switch) | The prototype's `rematerialize.go` handled Container; that code is dead |
| **Roster** | `checkpointAgent{Handle, Name, Parent, State, Held, IdleEventDue}` | `checkpoint_agents.go:31` |
| **Mailboxes** | Every message record ever enqueued, incl. resolved ones with replies: `checkpointMessage{Text, Content, Origin, Sender, Delivery, Consumed, Resolved, Reply}` | Unresolved records must be `Queued` on a `PAUSED` agent (`:283`); failed messages unsupported (`:186`) |
| **Subscriptions** | `map[subscriber]checkpointSubscription{States, Last}` | Reinstalled without firing (`:503-510`) |
| **Agent→agent references** (staff) | Logical handles in `frozen.Peers`; on restore each agent gets a synthetic `checkpoint_peer` Agent result carrying a fresh session-resource handle | `:399-434`, `checkpoint_module_fields.go:83-103` |

### 2c. On-disk format

Location: `<engine rootDir>/agent-checkpoints` (`engine/server/server.go:633`), overridable
or disabled (`""`) by `_DAGGER_AGENT_CHECKPOINT_DIR` (`core/agent_checkpoint.go:24-43`).
Layout (`engine/agentcheckpoint/store.go:91`): `blobs/<sha256>`, `revisions/<sha256>`,
`heads/<name>`, `write.lock`; mode 0700; staged as `.pending-*` then hard-linked; fsync of
file and directory. Head name is `trace-<traceID>`. **No garbage collection**
(`store.go:82`), no retention policy, no size accounting. Structs below: the first five
are verbatim; the rest are condensed (JSON tags and comments elided, fields grouped).

```go
// engine/agentcheckpoint/store.go:264 — the "revision"; its sha256 is the "receipt"
type revision struct {
	Version  int             `json:"version"`
	Name     string          `json:"name"`
	Previous digest.Digest   `json:"previous,omitempty"`
	Required []digest.Digest `json:"required,omitempty"` // every blob this revision may read
	Manifest []byte          `json:"manifest"`
}
// core/checkpoint_manifest.go:23 — the manifest inside a revision
type checkpointImage struct {
	Version int           `json:"version"` // must be 2
	Graph   digest.Digest `json:"graph"`   // blob: JSON dagql.ValueBundle, ≤ 64 MiB
}
// core/checkpoint_value.go:18,43 — one row of the graph
type snapshotEdge struct {
	Row   uint64 `json:"row,omitempty"` // ordinal in the bundle
	value dagql.AnyObjectResult
}
type frozen[P snapshotPayload] struct {
	State P        `json:"state"`
	Peers []string `json:"peers,omitempty"` // agent handles this row may reference
}
// core/checkpoint_agents.go:26
type checkpointRoster struct {
	Version int               `json:"version"`
	Agents  []checkpointAgent `json:"agents"`
}
type checkpointAgent struct {
	Handle, Name, Parent string
	Conversation  snapshotEdge
	Baseline      *snapshotEdge
	State         AgentState
	Held, IdleEventDue bool
	Subscriptions map[string]checkpointSubscription
	Messages      []checkpointMessage
}
// core/checkpoint_conversation.go:40
type checkpointConversation struct {
	Live                           bool
	Model, Provider, Effort, Owner string
	NoDefaultPrompt                bool
	MaxSteps                       int
	Messages                       []*LLMMessage
	Workspace                      snapshotEdge
	Tools                          []checkpointTool  // {Value, Owner, Type, Except, Version}
	Skills                         []checkpointSkill // {Value, Owner, Unavailable}
	Expertise                      []snapshotEdge
}
// core/checkpoint_workspace.go:21
type checkpointWorkspace struct {
	Opening   *checkpointCheckoutMatch // {Origin digest, SHA, State digest}; reader-only at HEAD
	Delta     *openingCheckoutDelta    // {Layer oci.Descriptor, Mtime, Result}
	Git, Directory, Changes snapshotEdge
	Image     *oci.Descriptor          // OCI manifest: base layer + ≤7 delta layers
	Overlay   bool
	Views     []workspaceImageView     // {Name, Mtime} of the selected dir
	Cwd, ConfigFile, LockFile, SelectedEnv string
	ModuleClients map[string][]string
}
// core/checkpoint_git.go:23, checkpoint_filesystem.go:30, checkpoint_selection.go:16
type checkpointGitRef struct { SHA string; Pack snapshotEdge; GitlinkImage *oci.Descriptor; DiscardGitDir bool }
type checkpointFilesystem struct { Kind, Name string; Bundle digest.Digest }
type checkpointSelection  struct { Parent snapshotEdge; Kind, Path string; Completed bool }
// core/checkpoint_module.go:28,44
type checkpointDangModule struct {
	Installed string                    // identity digest (local receipts)
	Captured  *checkpointCapturedModule // saved source closure
	Name, Commit string
	Manifest, Program snapshotEdge      // pinned path: dagger-module.toml, main.dang as Files
	Clone, Version, Ref string; Selector gitref.SelectorType
}
type checkpointDangObject struct {
	Module     *checkpointDangModule
	Type       string
	Fields     map[string]any
	Workspaces *checkpointCommitterWorkspaces // only module "committer"
	Credential *checkpointCredentialSlot      // only module "contributor"
}
```

How it is assembled (`saveCheckpointSnapshot`, `checkpoint_manifest.go:78-163`):

1. Create a **private scratch `dagql.Cache`** and a **private dagql server**
   ("frozen schema") in which each payload type is installed as a GraphQL object
   (`FrozenRoster`, `FrozenConversation`, `FrozenWorkspace`, `FrozenGitRef`,
   `FrozenChangeset`, `FrozenModuleObject`, `FrozenExpertise`, `FrozenFilesystem`,
   `FrozenSelection`; `:51-63`, `:482-492`).
2. Each projected payload is attached to that scratch cache under a random synthetic call
   frame (`freezePayload`, `checkpoint_value.go:188`); edges become cache dependencies.
3. `graph.ExportMaterializedGraph(root, snapshotPolicy)` serialises the closure as a
   `dagql.ValueBundle` (the existing cache-transfer wire type) with row ordinals.
4. JSON → `store.PutBlob`; manifest → `store.Commit(name, prev, manifest, required)`.
   `Commit` re-runs `verifyCheckpointManifest` over everything before moving the head.

Blob kinds in the store: the graph JSON; per filesystem leaf one `ValueBundle` JSON + one
**uncompressed tar layer**; per Git workspace an OCI image manifest + config (hand-written
JSON, `checkpoint_filesystem_image.go:31-72`) + uncompressed tar layers; per captured
module a definition-witness JSON. Layers are produced by copying the selection into a new
parentless snapshot and exporting its chain (`ExportDetachedSnapshotValue`), or by
`fsdiff.WalkChanges` + containerd's `archive.NewChangeWriter` for workspace deltas. So
"OCI" here means *OCI-shaped tarballs in a private directory*: the engine's content store,
image export, registry push and blob GC are not involved. Import goes through
`SnapshotManager.ImportChain` with a `content.Provider` adapter over the store
(`checkpoint_filesystem.go:344-379`).

### 2d. Restore / resume

CLI surface: no new flags or commands. `dagger agent -r <trace>` changes meaning ("latest
local checkpoint for a trace; traces without one use the archive, then Cloud",
`agent.go:306`); `-r` picker merges `__agentCheckpointTraces` into the archive list
(`agent_checkpoint.go` CLI `:313-348`); `/exit --force`; env `_DAGGER_AGENT_ROTATE_TURNS`.
On any restore the CLI strips module loading from its client params
(`checkpointClientParams`, `engine_reconnect.go:696`).

New/changed GraphQL fields (all private):

| Type | Field | Source |
|---|---|---|
| Query | `__agentCheckpointStart(workspaceBaselines: Boolean = false): Boolean!` | `core/schema/llm.go:27` |
| Query | `__agentCheckpointFlush: String!` (revision) | `:53` |
| Query | `__agentCheckpointExit: Boolean!` (saved?) | `:50` |
| Query | `__agentParkPrepare(rotation: Boolean!): String!` | `:38` |
| Query | `__agentParkFinish(revision: String!, seal: Boolean!): Boolean!` | `:41` |
| Query | `__agentCheckpointRestore(trace: String!): String!` | `:56` |
| Query | `__agentCheckpointRejoin(trace: String!, revision: String!): String!` | `:47` |
| Query | `__agentCheckpointTraces: [String!]!` | `agent_checkpoint_discovery.go:15` |
| Query | `__agentCheckpointAgents: [Agent!]!` | `:18` |
| Query | `__agentCheckpointServicesIdle: Boolean!` | `:12` |
| Query | `__recordingCheckpointSave(name: String!): String!`, `__recordingCheckpointLoad(name: String!): String!` — only when `_DAGGER_RECORDING_CHECKPOINT_DIR` is absolute | `llm.go:60-67` |
| LLM | `__spawnWithWorkspaceBaseline(name: String!, baseline: WorkspaceID): AgentID!` | `:357` |
| Agent | `__agentWorkspaceBaseline: Workspace` | `core/schema/agent.go:38` |
| Agent | `__exportWorkspace(path: String!): WorkspaceID!` | `:39` |
| Agent | `__reloadWorkspace(conversation: LLMID!): AgentID!` | `:40` |

Nothing changed in the public SDL. (The prototype's `LLM.__checkpoint`, `__journal`,
`__recipe`, `Query.__llmFromCheckpoint`, `__llmFromJournal` are not registered at HEAD.)

Resume path (`dagger agent -r`): `restoreFromTrace` → `resumeAgentTrace`
(`internal/cmd/dagger/restore.go:84`) → `__agentCheckpointRestore(trace)` →
`loadCheckpointSnapshot` (`checkpoint_manifest.go:172`):

1. `store.LoadScoped(name)`: read head → revision → run the verifier over the manifest
   and every required blob; return a reader scoped to exactly that revision's blobs.
2. `ImportMaterializedGraph` into a scratch cache + frozen schema; root must be a roster.
3. `restoreCheckpointAgents` (`checkpoint_agents.go:364`): registry must be empty; stage
   one session resource per agent (`StageSessionResources`); create synthetic peer Agent
   results; for each agent "thaw" its conversation; create an `AgentRuntime` with
   `restored=true`, restore mailbox and baseline; take a tombstone lease; then under the
   registry lock commit the stage, publish control records, install subscriptions, and
   swap in the entries with a new incarnation.
4. Thawing a conversation (`checkpoint_conversation.go:217`) rebuilds a fresh `*LLM` +
   `newMCP()`; binds model from destination config; thaws workspace, expertise, tools,
   skills; attaches under a random synthetic frame (**no recipe; restored values have no
   derivation**).
5. CLI: `attachCheckpointAgents` (adopt + focus) and `displayCheckpointHistory` (history
   comes from the restored messages, not telemetry; `-r --backfill` only prints a notice).
6. If there is **no head** for the trace, fall through to the pre-existing trace-native
   restore (`restore.go:103`). If there is a head but it fails to load, **no fallback**.

How things re-bind:

- **Tool modules**: (a) pinned: rebuild `editor`/`committer`/`staff` from the two saved
  files after hash check, via a hand-built `ModuleSource` + builtin Dang SDK loader +
  `asModule` (`checkpoint_module.go:196-254`); (b) installed (legacy): take the
  destination client's `currentWorkspace.withUserConfig.snapshot`, verify its config and
  module source paths equal HEAD via the new client RPC, `LoadWorkspaceModules`, and
  require an identical identity digest (`checkpoint_installed_module.go:123-192`);
  (c) captured (what local saves write now): rebuild `ModuleSource`s from saved Directory
  contexts, `asModule(legacyNameOverride, legacyDefaultPath, legacyWorkspaceConfigJson)`,
  require the engine's Dang SDK identity string to match and the re-derived typedef graph
  digest to equal the saved witness (`checkpoint_captured_module.go:392-486`).
  Tool objects are then re-created as `ModuleObject{Module, TypeDef, Fields}` under a
  synthetic `checkpointModuleObject` frame (`checkpoint_module.go:305-403`).
- **Secrets**: nothing is rebound at restore. For the one supported slot, the restored
  `ModuleObject` carries a `restoredCheckpointSlot`; when one of five named functions is
  dispatched, `DynamicInputsForCall` (`core/modfunc.go:711-727`) reads the **current
  owner's** user config, finds the `githubToken` setting for a workspace whose normalised
  origin hashes to the saved scope, resolves `secret(uri)` in a hostless client under
  `ContextWithRestoredBindingLoad` (so the normal approval prompt fires, attributed to
  the tool function), and injects it as field `token`
  (`checkpoint_credential_slot.go:490-554`).
- **Workspace**: Git base → local bare repo from the pack (no remote, no push route) +
  image tree compared against the pinned checkout (`checkGitBase`) + overlay Changeset.
- **Model credentials**: destination's own LLM config, lazily at first inference.

After any resume the CLI starts a writer again. Because the new process has a **new trace
ID**, `checkpointBase.expected` (`agent_checkpoint.go:56-66`) yields "create-only": a
resume **forks** a new head; only an in-process rejoin (same trace) advances the head it
consumed.

### 2e. Rotation / rejoin / park vs. the pre-existing mechanism

Pre-existing (base): `agentParker` closes the engine session after 15 idle minutes if
every agent is settled, nothing runs, no service, no queued input, and — crucially —
**nothing is unsaved** in any conversation's workspace; on next input it reconnects in
the same process/trace and re-hydrates agents **from telemetry the TUI still holds**
(`parkedAgents` → `executeRestoreGraph`: rebuild each agent's LLM call ID from recorded
call payloads, `LLM.spawn(handle,…)`, re-`notify` subscriptions). See §7.

What the branch does to it (`internal/cmd/dagger/agent_park.go`):

- The parker gets `checkpoints bool`; when the engine accepted `__agentCheckpointStart`,
  the park path becomes prepare → seal → disconnect (`:407-438`) and the rejoin path
  becomes connect (without modules) → `__agentCheckpointRejoin(trace, approvedRevision)`
  → `__agentCheckpointStart` → `__agentCheckpointFlush` ("claim") →
  `attachCheckpointAgents` (`:749-768`). The telemetry path stays as the `else` branch
  (`:769-782`) for engines without the fields. A parked checkpoint session **never falls
  back** to telemetry (`rejoinAgentCheckpoint`, CLI `agent_checkpoint.go:165`).
- "Rotation" is the same park, triggered by turn count instead of idleness, and allowed
  with a **dirty** workspace because the save baseline is in the cut
  (`unparkable :593-601`). Its stated purpose in the dogfood harness is bounding engine
  memory held by a long session's derivation chains (the M1/M2 measurements in
  `handoff/`). It adds: `checkRotationRoster` (`:462-502`), fold-read gating
  (`engine_reconnect.go` `foldSlot`, `rotationParked`), "rotation work reservations" on
  every async CLI goroutine (`reserveRotationWork`, `:317`), abort-revision recovery
  (`resolveParkAbort :252`).
- The engine's telemetry archive (`engine/server/archive*.go`, `engine/archive/`) is
  **not modified**. The two stores are unrelated: archive under `<root>/telemetry/…`
  (GC'd, TTL/quota), checkpoints under `<root>/agent-checkpoints` (never GC'd). The
  picker shows a head as state `checkpoint`, borrowing title/date from an archive
  manifest if one exists for the same trace.
- `hack/designs/trace-native-agent-resume.md` is unchanged and now describes only the
  fallback path. Its §3.2 non-guarantees (pending mailbox, crash recovery) are partly
  re-addressed by the checkpoint roster; its §7.1 rule ("restore must not load
  destination agent modules") is contradicted by the "installed module" path and upheld
  by the "captured" path.

## 3. Mechanism inventory

LOC are non-test, approximate. Last column: what the base tree already had nearby.

| # | Mechanism | Files (≈LOC) | Problem it solves | Assumption that made it necessary | Existing Dagger primitive doing similar work |
|---|---|---|---|---|---|
| M1 | **Checkpoint store** (blobs/revisions/heads, CAS, `Required` list, scoped verifying reader) | `engine/agentcheckpoint/store.go` (497) | Durable, atomic, engine-local publication of a cut | The checkpoint must be a self-contained artifact outside the dagql cache and outside telemetry | Engine content store + leases; dagql persisted cache (`dagql/cache_persistence_*.go`); telemetry archive manager (`engine/archive/manager.go`: manifests, atomic write, GC, TTL/quota) |
| M2 | **Receipt / revision / head** vocabulary; writer fencing; `ErrConflict/Indeterminate/CorruptHead` | store + `core/agent_checkpoint.go` (≈250 of 518) | Two sessions (or a stale one) must not overwrite a newer cut; a lost ack must not be assumed | Multiple writers per trace are possible (rejoin overlaps retirement of the old session) | Archive continuation claims (`engine/server/archive_continuation.go`) solve the same "old session still finishing" overlap for telemetry |
| M3 | **Manifest verifier** (`verifyCheckpointManifest`) | `core/checkpoint_receipt.go` (318) + tar walker in `checkpoint_filesystem_image.go` (≈200) | Treats the on-disk checkpoint as **untrusted input**: re-validates every edge type, every blob hash, tar member, OCI JSON canonical form, on every Commit *and* Load | Threat model: a checkpoint may be forged/tampered/transferred; strings in it must never be evaluated | Persisted-cache import validation (`cache_persistence_import.go`); archive `verify.go` |
| M4 | **Frozen typed value graph** (`frozen[P]`, `snapshotEdge`, private "frozen schema" server, scratch `dagql.Cache`) | `core/checkpoint_value.go` (225), `checkpoint_snapshot.go` (72), parts of `checkpoint_manifest.go` | Serialise a DAG of projected values with sharing | Decision to **not** store dagql IDs/recipes: "No producer ID is serialized" (`checkpoint_value.go:17`) | dagql call IDs/recipes (`dagql/call`); persisted object codecs each core type already implements (`EncodePersistedObject`/`DecodePersistedObject`) |
| M5 | **Materialized graph export/import** | `dagql/cache_materialized_graph.go` (437), `PersistDecodeContext.graphRefs` | Wire form + closure check for M4, using `ValueBundle` rows with no calls | Same as M4, pushed down into dagql | `dagql.ValueBundle` + `WithExportedValues` (`dagql/cache_value_capture.go:1279`), `cache_transfer_*.go` — the general cache transfer the bundle type comes from |
| M6 | **Standalone snapshot value** (`Export(Detached)SnapshotValue`, `ImportSnapshotValue`) | `dagql/cache_snapshot_value.go` (253) | Move one directory snapshot's bytes into/out of the checkpoint store as uncompressed layers | Filesystem bytes must live in M1, parentless, with no chain history | `Directory.export`, `Container.asTarball`/`publish`, `ExportImageBundle` (`dagql/cache_image_content.go:350`), snapshot `ExportChain`/`ImportChain`, engine cache export/import |
| M7 | **Filesystem leaf projection** (copy selection into a fresh parentless snapshot; portability rules) | `core/checkpoint_filesystem.go` (469) | Avoid archiving sibling paths/old versions living in a snapshot chain; ensure round-trip fidelity | "Exporting the source chain directly would also archive previous versions and sibling paths" (`:28`); checkpoint contents treated as a disclosure boundary | `Directory` content digest + snapshot export; `Directory.diff`/`Changeset` |
| M8 | **Workspace OCI image** (base + delta layers, "independent edit" append, compaction, views, append profile) | `core/checkpoint_workspace_image.go` (585), `checkpoint_filesystem_image.go` (392) | Incremental upload cost: only new edits per cut; bounded reopen cost (≤ 8 layers) | Checkpoints taken at every idle must be cheap; history must not leak via whiteouts ("An OCI whiteout hides bytes at mount time but keeps them in the receipt", `:337`) | `Changeset` (before/after + patch); `Workspace` overlay; snapshot diff layers (the snapshotter already has a layered chain, explicitly *not* used) |
| M9 | **Git history pack + gitlink image + `GitlinkSnapshot`** | `core/checkpoint_git.go` (356), `git_local_gitlinks.go` (131), edits in `git.go`, `git_local.go`, schema `git.go` | Carry the workspace's Git base offline, without remotes/credentials; make submodule content available without fetching | The restored session must not contact the origin; `.gitmodules` URLs must never be resolved | Workspace git bundles (`core/schema/workspace_checkpoint.go`, `Git.__bundleFile`, `__withBundleDirectory`); `GitRef` recipes; `Workspace.snapshot` already produces a pinned GitRef base + overlay |
| M10 | **Pinned module** (hard-coded commit + file hashes + private field layouts) | `core/checkpoint_module.go` (≈200), `checkpoint_module_fields.go` (331), `checkpoint_dang_source.go` (73) | Restore tool objects without evaluating any module ref from the checkpoint | "A checkpoint is input, not permission to evaluate a module recipe" (`checkpoint_module.go:16`); Dang `let` fields are not in the schema, so a layout table is needed | Module source pins (`dagger.lock`), `ModuleSource` digests, `ModuleObject` persisted codec (`core/object.go` `EncodePersistedObject`) |
| M11 | **Installed module** (identity digest + destination re-discovery + input verification RPC) | `core/checkpoint_installed_module.go` (≈300), `engine/session/git/git_checkpoint_inputs.go` (204), `git_pack.go`/proto, `engineutil/client.go` | Generalise beyond the three pins for the local path by trusting the destination checkout's installation if byte-identical | The destination CLI's checkout is the only trusted source of code | Normal `dagger agent` composition from `currentWorkspace`; `ModuleSource.SourceImplementationDigest` |
| M12 | **Captured module** (saved source closure + definition witness + SDK identity) | `core/checkpoint_captured_module.go` (486) | Make the receipt carry its own tool code so resume works away from the original checkout | M11 fails when the user resumes elsewhere or the checkout moved | Module source `ContextDirectory` (a Directory value); `asModule`; module function cache |
| M13 | **Credential slot + constructor proof + restored slot** | `core/checkpoint_credential_slot.go` (554), `module_credential.go` (195), `modfunc.go` (+73), `object.go`, `engine/server/approvals.go`, `secret_approval.go`, `schema/secret.go` | Let exactly one tool (`contributor`) that holds a Secret be checkpointed and regain its token on resume | Secrets are session resources; storing the URI was rejected ("never store its provider address", `checkpoint_workspace.go:205`), so provenance of the Secret has to be *proven* at construction and re-derived from the new owner's config | `Secret` URIs/providers (`secret(uri:)`), `AuthorizeSecret` approval with `IsRestoredBindingLoad` (`core/llm_object_tools.go:240-285`) — the trace-native path already re-asks for secrets by replaying the recipe |
| M14 | **Opening checkout match + delta** | `core/checkpoint_opening_checkout.go` (223), `checkpoint_opening_delta.go` (332), schema `workspace_checkpoint.go` (+67) | Avoid storing the base at all: depend on the resuming client's identical HEAD and store only one delta layer | Local resume normally happens in the same checkout | `Workspace.snapshot` of `currentWorkspace` (exactly what it calls) |
| M15 | **Selection** | `core/checkpoint_selection.go` (162) | Skill/tool Directories that are lazy `subdirectory`/`file` of an already-saved Directory | Lazy values may not be forced during save; replaying a recipe is banned | dagql recipe replay (a 1-selector recipe) |
| M16 | **Projection memo** | `core/checkpoint_memo.go` (133) | Don't re-pack Git history / re-tar the base on every idle cut | Saves are frequent and each is a full projection | dagql cache (content-addressed results; a pack/tar computed by a cached call would be reused automatically) |
| M17 | **Session resource staging** + `RequiredSessionResources` | `dagql/session_resource_stage.go` (190), `cache.go` edits | Atomically grant the restored roster its agent-reference capabilities; inspect a value's non-portable requirements | Agent references are modelled as session resources; restore must be all-or-nothing | `Cache.BindSessionResource` (non-atomic); normal `LLM.agent` / `__agentReference` |
| M18 | **Writer + cut protocol** (wake channel, busy retry, prepare/seal/abandon, fencing, leases) | `core/agent_checkpoint.go` (518), hooks in `agent.go` | Take a consistent cut of a live multi-agent registry without blocking it | Checkpoint = snapshot of *runtime* state (mailboxes, waits), not a property of committed conversation values | Agent control records published on every transition (`core/agent_control.go`, `engine/agentcontrol`) — the existing per-revision roster projection |
| M19 | **Roster/mailbox/subscription serialisation + peers** | `core/checkpoint_agents.go` (532) | Restore dormant agents incl. pending mail without replaying spawns | Trace-native resume explicitly excluded pending mailbox (design §3.2) | Agent control telemetry + `LLM.spawn(handle,state,parentHandle)` + `Agent.notify` |
| M20 | **Server-side save baseline** (`syncedWorkspace`, `__exportWorkspace`, `__reloadWorkspace`, `__spawnWithWorkspaceBaseline`, `exporting` latch) | `core/agent_workspace_sync.go` (53), schema (81+), CLI `session_agent_workspace.go` (81) + edits | Let a session park/rotate with unsaved work: the "what Ctrl+S exports from" boundary must be in the cut | Baseline previously lived only in the CLI process (`lastSyncedWorkspace`) | CLI-side baseline; `Workspace.export(from:)` |
| M21 | **Rotation** (turn-count park, roster preflight, fold gating, work reservations) | CLI `agent_park.go` (+354), `engine_reconnect.go` (+46), `session_agent.go` | Periodically drop the engine session to release memory held by long derivation chains | Memory growth measured in `handoff/proto-journal/m1/m2` is per-session and only a new session frees it | Idle-disconnect park/rejoin (base); `engine.localCache.prune` |
| M22 | **Exit guard / unused prompt** | CLI `agent_checkpoint.go`, `shell.go`; `core/agent_checkpoint.go:165-220`; `agent.go` `unusedComposition` | Don't lose work at exit; don't nag when nothing happened | Exit must produce a durable cut or be refused | Archive finalisation at session close |
| M23 | **Live-model rebinding / recording-only mode** | `core/checkpoint_conversation.go:14-66,217-276`, `llm.go` (+22) | Never carry provider routing/credentials; allow keyless offline tests | Model route is "destination state" | `LLM` recipe (`llm(model:)`, `withModel`), `LLMRouter` |
| M24 | **ValueWorkspaceLock** | `core/workspace_context.go` (+46), `engine/server/session.go` (+65), `modfunc.go`, `mcp.go`, schema `container.go` | Tool-side tag→digest lookups must resolve against the conversation's saved tree, not the (possibly different) client checkout | After a resume "away from the opening checkout" the client's `dagger.lock` is the wrong one | `CurrentWorkspaceLock` / remote workspace lock reading (`readRemoteWorkspaceLock`) |
| M25 | **Unavailable skill slot** | `core/llm_skills.go` (+40), `agents.go` | Keep composition shape when a skill dir can't be saved | Skill dirs can depend on Secrets/pending producers | — |
| M26 | **fsdiff comparison modes** | `engine/snapshots/fsdiff` (+72) | Diff semantics for archive layers, Git-tree equality across umasks, content-only checkout compare | Needed by M8/M9/M14 | `fsdiff` existing modes; `Directory.diff` |
| M27 | **Checkpoint history display** | `dagql/idtui/checkpoint_history.go` (71), `frontend_pretty.go` | Show scrollback when there is no telemetry for the restored session | Checkpoint is independent of the archive | Archive bootstrap + on-demand span/log import (the existing `-r` scrollback) |
| M28 | **Recording checkpoint seam** | `checkpoint_manifest.go:34-74,164-170`, schema `llm.go:60-67` | Run the codecs under test/bench with keyless recorded models | Test harness | `RecordedResponseProvider` |
| M29 | **Prototype: JSON checkpoint, journal, rematerialize, proto anchor** | `core/llm_checkpoint.go`, `llm_journal.go`, `rematerialize.go`, `dagql/cache_proto_anchor.go` (966) + schema (≈90) | First experiment; measured closure/heap | — (dead) | — |

## 4. Changes to generic layers (`dagql/`, `engine/`)

| Change | Generic, or agent-shaped? |
|---|---|
| `dagql.Cache.Export/ImportMaterializedGraph`, `CheckMaterializedGraph` | Presented as generic ("policy admits a codec family"), but its constraints are exactly the checkpoint's: one root, no calls, no outputs, no session resources, no expiry, random synthetic frames, deliberately "not mergeable as evidence that any call returned a value" (`cache_materialized_graph.go:27`). Only caller: `core/checkpoint_*`. It is a second serialisation path next to cache transfer, reusing `ValueBundle` as a container while forbidding most of its fields (`:46`, `:55-58`). |
| `ExportSnapshotValue` / `ExportDetachedSnapshotValue` / `ImportSnapshotValue` / `CheckSnapshotValue` | Generic-looking snapshot⇄blob transfer with a caller-supplied `put`. `ExportSnapshotValue` (attached form) is used **only by tests**; the detached form is the product path. Forces uncompressed layers so diffID == blob digest (a checkpoint-verifier requirement). |
| `PersistDecodeContext.graphRefs` | Hook so persisted-object decoders resolve refs against staged rows instead of the cache. Exists only for M5. |
| `RequiredSessionResources` | Generic read of cache metadata; arguably useful elsewhere. Used as the "is this portable?" oracle. |
| `StageSessionResources` / `Commit` / `Abort`, `staged` flag in `BindSessionResource` | Generic-shaped two-phase binding; its doc comment is a list of caveats for one caller ("for *private construction*, not general revocation"). Only caller: roster restore. |
| `WithFreshOperationLease` | Small, generic. |
| `cache_debug.go` `SyntheticOp`, `DebugSessionResultInstallSets`, `lifecycle_debug.go` | Measurement aids for the rotation benchmark. |
| `cache_proto_anchor.go` | Dead prototype; reuses the persisted-edge table for an unrelated ownership kind. |
| `engine/agentcheckpoint` | A new generic-looking CAS store, but named and scoped for agents; duplicates atomic-write/fsync/manifest logic that `engine/archive/manager.go` has (`atomicWrite`, `syncDir`). No GC. |
| `engine/session/git` `CheckoutState` extensions + `checkpointInputsClean` | Agent-shaped: a client attachable RPC whose only purpose is M11/M14 (prove the destination checkout equals HEAD for selected paths; pick an "opening remote"). Wire-level protocol change (new proto fields) for a "legacy" path. |
| `engine/snapshots/fsdiff` new modes | Generic code, checkpoint-specific semantics (`CompareGitTree` hard-codes the 0644/0666, 0755/0777 umask pairs, `compare_linux.go:130-150`). |
| `engine/server/session.go` value-workspace lock | Changes how **every** nested client resolves `CurrentWorkspaceLock` when a lock is in context; reaches into module-call cache keys via a session-scoped implicit input (`core/modfunc.go:901-907`). Behavioural change to generic module dispatch motivated by resume-away-from-checkout. |
| `engine/server/approvals.go`, `secret_approval.go` | New approval kind and requester attribution for M13 only. |
| `core/modfunc.go` user-default path | Generic constructor-default resolution now computes and stamps a "configured secret proof" on every main-object constructor call with a `Secret` arg (`:842-848`, `:885-892`) — generic-path cost for one module's benefit. |
| `core/object.go` `ModuleObject.restoredSlot` | A checkpoint-only field on the generic module object; makes such objects non-persistable and non-convertible (`:213`, `:1018`). |
| `core/git*.go` `GitlinkSnapshot` | Adds a third way for a local repo to populate submodules, threaded through persistence, digests, checkout and export. Reachable only from restored checkpoints. |

Summary: nearly every "generic" addition has exactly one caller in `core/checkpoint_*`
and carries that caller's threat model in its preconditions.

## 5. Failure / refusal surface

`grep '(errors\.New|fmt\.Errorf)\("' core/checkpoint_*.go` → **432 sites**, all in the 22
non-test source files (the tests use `require`). Grouped by cause, with representative
strings:

**Quiescence (save skipped, retried later)** — `checkpoint_agents.go:119-204`:
`checkpoint capture needs an open nonempty agent registry`; `busy; retry at quiescence`;
`agent waits are in flight`; `workspace export in progress`; `cannot checkpoint a closing
or terminal agent`; `not at a committed composition boundary`; `not at a committed turn
boundary`; `lifecycle event in flight`; `cannot checkpoint state %s` (anything but
IDLE/PAUSED, so a `FAILED`/`STOPPED` entry still in the registry **blocks the whole
roster**); `missing or unsuccessful message … is unsupported`; `unheld pending
conversation input is not a quiescent checkpoint cut`. Rotation: `agent … is not idle with
a verified main-client route and save boundary`; `rotation cannot verify a bound
conversation route` (nested LLM).

**Session resources / credentials** — `needs nonportable session resources`; `bound tool
%s retains a Secret`; `session-bound workspace image operand`; `session-bound opening
checkout edit`; `foreign agent resource`; all of `checkpoint_credential_slot.go`
(`unsupported contributor credential layout`, `ambiguous workspace credential scope`,
`credential binding requires an opening checkout`, `restored credential belongs to another
caller`, `restored credential denied or unavailable`, …). Net effect: **any Secret held by
any tool, skill or workspace other than `contributor.token` makes the session
uncheckpointable**; a skill directory is degraded to `Unavailable` instead.

**Models** — `pin source model and provider before capturing a default route`;
`ambiguous recording-shaped model`; `only keyless recording models without provider
overrides are supported` (portable path); `no destination model configured`; CLI rotation:
`agent uses a nondefault model, provider or reasoning effort`.

**MCP / composition state** — `live or unsupported MCP state` (any MCP server, standalone
`dagger mcp`, continuation, etc.); `composition still in progress`; `lazy tool recipe for
%s not portable`; `duplicate checkpoint tool binding type`.

**Value kinds** — `unsupported checkpoint value %s` (Container, Service, CacheVolume,
Socket, Secret, GitRepository, Env, nested unsupported objects…); `cyclic checkpoint
state`; `detached checkpoint value`.

**Modules** — pinned: `unrecognized pinned source for module`, `unsupported variant of
pinned module`, `pinned Dang file content mismatch`, `unrecognized tool class`,
`undeclared stored field`, `missing module state field`. Captured: `checkpoint requires
resolved builtin Dang sources and dependencies`; `module-provided checkpoint SDK
unsupported`; `checkpoint cannot capture module environment defaults`; `unsupported
checkpoint Git transport metadata`; `unbounded directory context`; `cannot capture
contextual default for %s.%s(%s)`; `cannot capture capability or unknown checkpoint
setting`; `cannot capture locator in checkpoint setting`; `captured Dang SDK unavailable
in this engine` (**any engine or Dang version change invalidates every checkpoint that has
tools**); `captured definition … does not match reloaded SDK definition`. Installed:
`installed module %q changed since checkpoint`; `cannot verify non-Git source`;
`checkpoint tools cannot verify an external config include`. State: `opaque object ID in
checkpoint module state`; `unsupported collection or artifact view`; `unsupported
checkpoint module state %T`.
**Supported tool kinds, concretely:** objects of modules written in the **builtin Dang
SDK** only (`src.SDK.Source == "dang"`, no module-provided SDK, no toolchains, blueprint,
entrypoint, config clients, env defaults), whose private state is plain JSON — plus
`Workspace`/`Agent` references only inside the three hard-coded layouts. Go/Python/TS
modules, and any Dang module holding a Container/Directory/Secret/arbitrary object in a
field, are not supported. Core `Directory`/`File` tools are supported; other core types
are not.

**Expertise** — `unsupported expertise scope|provenance|role|dimension`; `unsupported
collection expertise`; `expertise is not on its owner's main object`; `expertise identity
changed`.

**Workspace** — `checkpoint requires a frozen value workspace, not a host route`;
`does not support client routes, mounted content, compat workspaces or client modules`;
`unsupported private workspace environment override`; `unsupported private module source
override`; `unsupported private module settings`; `incomplete or host-backed checkpoint
workspace overlay`; `workspace directory is pending; sync before saving`; `raw Git
metadata in checkpoint workspace; use a GitRef base`; `bare Git storage in checkpoint
workspace`. Note the CLI falls back to the **live** (host-backed) workspace when
`Workspace.snapshot` fails at startup (`internal/cmd/dagger/agent.go:481-497`), which
this refuses.

**Git / submodules** — `checkpoint requires a pinned Git ref`; `cannot capture
credential- or service-bound Git history` (private repos over token/SSH/known-hosts);
`Git commit must be a full SHA-1`; `checkpoint Git trees with submodules are not
supported` (unless a gitlink image is present); `does not support edits to submodule`;
`adding or removing submodule markers`; `Git pack includes objects outside the pinned
commit`; opening checkout: `must have an unauthenticated HTTPS source`, `HEAD does not
match checkpoint`, `remote does not match`, `commit, content or configuration does not
match`.

**Filesystem fidelity** — `Directory not materialized (%T); sync before save`;
`service-bound Directory|File`; `symlink in selected path`; `nonportable symlink in
directory` (absolute or escaping); `nonportable snapshot xattrs`; `unsupported special
file`; `reserved whiteout name` (a file named `.wh.*`); `nonportable snapshot root
metadata` (root must be 0755 uid 0 gid 0, no xattrs); `opening checkout edit changes
project hardlinks`; `platform not representable`; `filesystem output changed during
capture`; `checkpoint graph exceeds 67108864 bytes`.

**Format / integrity (restore)** — ≈60 sites across `checkpoint_receipt.go`,
`checkpoint_filesystem_image.go`, `store.go`: version, digest, size, canonical-JSON,
tar-member, layer-count, edge-type, selection-parent, owner-mismatch checks; store:
`checkpoint head changed`, `corrupt checkpoint`, `corrupt checkpoint head`,
`checkpoint publication indeterminate`, `blob %s not in receipt`, `unreferenced required
blob`.

**Lifecycle (CLI/engine)** — `checkpoint restore requires an empty open registry`;
`agent registry changed or checkpoint writer started during checkpoint restore`;
`registry closed or writer already active for another trace`; `checkpoint writer sealed
for disconnect`; `park handoff requires a receipt`; `prepared checkpoint no longer
current`; `could not checkpoint; the session is still open … use /exit --force`;
`the engine has a starting or running service`; `agent has no authoritative workspace
save baseline`.

Failure policy is uniformly fail-closed and **whole-roster**: one unsupported value in any
agent's tip means no cut for anyone and (via the exit guard) no exit without `--force`.

## 6. Hard-coded, bespoke, leftover

### 6.1 Per-module special cases

- `checkpointDangPins` (`core/checkpoint_module.go:22-26`): `editor`
  (`github.com/vito/editor@9ced619d…`), `committer` and `staff`
  (`github.com/vito/agents@28d2e229…`), each with SHA-256 of `dagger-module.toml` and
  `main.dang`.
- `checkpointDangLayouts` (`checkpoint_module_fields.go:157-161`): private field tables —
  `Editor{todos: []TODO}`; `Staff{agents: map:Agent, plumbing, chiefPrompt, workerPrompt}`,
  `StaffPeers{me: Agent}`; `Committer{savedWorkspaces: map:Workspace, rebaseOrigin:
  ?Workspace, + 14 scalar fields}`; plus literal `TODO`/`TODOStatus` value types
  (`:257-265`).
- `storeState`/`loadState` special-case `p.Module.Name == "committer" && p.Type ==
  "Committer"` (`:19`, `:52`); `snapshotPeerHandles` special-cases `"staff"` (`:84`).
- `checkpointRole` (`checkpoint_expertise.go:16-31`): the five role URIs
  `dag://editor/agent`, `dag://committer/agent|readonly`, `dag://staff/agent|worker`.
- `contributor` (`checkpoint_credential_slot.go:131`, `:147`): repo
  `github.com/vito/agents`, commit `bdd7239241c9a9e3864f5dca970e67548ee2950c`, file hashes,
  setting `githubToken`, field `token`, kept fields `remote`/`readOnlyMode`
  (`checkpoint_module.go:292`), and the function allow-list `gh`, `reviewComments`,
  `comment`, `updateComment`, `gistSync` (`:442-448`). `verifyCheckpointContributor`
  constructs the real module with an inert Secret to compare receivers (`:160-199`).
- SDK identity string built from Go build info for `github.com/vito/dang/v2`
  (`checkpoint_captured_module.go:48-60`).
- Hard-coded engine version `v1.0.0-0` in `checkpointInertDangSource`
  (`checkpoint_dang_source.go:64`).

### 6.2 Env vars and test-only seams

- `_DAGGER_AGENT_CHECKPOINT_DIR` — engine: store dir; empty string disables.
- `_DAGGER_RECORDING_CHECKPOINT_DIR` — engine: enables `__recordingCheckpointSave/Load`,
  forces **every** LLM in the engine into recording-only routing
  (`core/llm.go:1200,1373,1398`), disables live conversations. Read in product code paths.
- `_DAGGER_AGENT_ROTATE_TURNS` — CLI: rotation interval (default **10**, i.e. rotation is
  on by default whenever checkpoints are).
- `_DAGGER_PROTO_JOURNAL_DIR` — dead prototype.
- `_DAGGER_TEST_CHECKPOINT_CONTEXT` — integration test.
- No `_DAGGER_BATTERY_DIR` and no "battery" identifier remains at HEAD; the name survives
  only in ≈30 commit subjects. The concept it named is the "recording checkpoint" seam.
- `Store.ImportRevision` (`store.go:317`) and `Cache.ExportSnapshotValue` are exercised
  only by tests (remote/OCI transfer experiments); product code never transfers one.
- `.dagger/modules/dagger-dev/main.dang`: dev shell unsets `TRACEPARENT` so two CLI runs
  don't share a trace ID — needed because the head name **is** the trace ID.

### 6.3 Naming drift

Three vocabularies coexist: *snapshot/frozen/thaw/edge/row* (value graph),
*checkpoint/receipt/revision/head/cut* (store), *park/rejoin/rotation/seal/handoff* (CLI).
GraphQL types are `Frozen*`, Go types `checkpoint*`, codec families
`core.checkpoint.<Frozen*>`; `checkpointDang*` types also serve the non-pinned paths.

### 6.4 Dead or half-migrated code

- **Prototype chain (≈1,056 LOC), unreachable:** `core/llm_checkpoint.go`,
  `core/llm_journal.go`, `core/rematerialize.go`, `dagql/cache_proto_anchor.go`, and four
  handlers in `core/schema/llm.go:440-530` (`checkpoint`, `llmFromCheckpoint`, `journal`,
  `llmFromJournal`) that are never registered as fields and select an unregistered
  `__llmFromCheckpoint`.
- **Opening-checkout writer:** `CheckpointSnapshotWriter.openingWorkspace`
  (`checkpoint_opening_checkout.go:195`) and `openingDelta` are called only from
  `checkpoint_git_test.go`. Production `workspace()` never emits `Opening`/`Delta`; the
  reader, verifier, credential-slot preparation, `openingGitBase` schema path, and the
  `CheckoutState` RPC extensions that serve them remain live for "legacy receipts"
  written earlier on this same branch.
- **Installed-module path** is labelled "legacy receipt only"
  (`checkpoint_installed_module.go:104`); `describeModule` now always writes pinned or
  captured descriptors when local (`checkpoint_module.go:105-123`). ≈300 LOC + the
  client-side verifier (204) kept for reading.
- **Legacy credential slots** (`restoredCheckpointSlot.legacy`, `addr`) likewise;
  `checkpointWorkspace.Changes` is commented "directory bases and legacy Git receipts";
  `RestoreCheckpointAgents`/`CaptureCheckpointAgents` are exported wrappers used by tests.
- Compatibility negotiation between versions of *this branch*: `__agentCheckpointStart`
  returns false unless `workspaceBaselines:true` ("Older clients advance their baseline
  only locally", `schema/llm.go:30`); CLI probes for missing fields
  (`missingCheckpointField`).

## 7. The pre-existing baseline (base commit)

Design doc: `hack/designs/trace-native-agent-resume.md` (and `resume-from-trace.md`).

**Session start.** `dagger agent` takes `currentWorkspace.snapshot` (`snapshotWorkspace`,
`internal/cmd/dagger/agent.go:486`). `Workspace.snapshot`
(`core/schema/workspace_checkpoint.go:24-91`) freezes a client-local checkout into a value
workspace: a pinned `GitRef` base (remote-backed when usable, otherwise git bundles /
`Host.__gitDir`) plus an overlay `Changeset` for tracked and approved untracked changes,
plus config metadata. Best-effort: on failure the session continues on the live workspace,
warning that "a trace resume may not reproduce it". Agents are composed from installed
modules' `@agent` roles (`Expertise`) via `withTools`/`withSkills`/`withWorkspace`.

**State model.** A conversation is an immutable `LLM` dagql value; every step appends to
its recipe (`withResponse`, `withToolResult`, state setters). `AgentRuntime`
(`core/agent.go`) commits `rt.last` at step boundaries and publishes versioned **agent
control records** (handle, name, parent, state, activity, committed-snapshot
`RecipeDigest`, subscription edges) through telemetry (`core/agent_control.go`,
`engine/agentcontrol`). Only the leaf digest is published; "ordinary call telemetry owns
individual frame delivery; consumers reconstruct the graph".

**Archive.** The engine keeps a per-trace telemetry archive on its state volume
(`engine/server/archive.go:38-77`: `<root>/telemetry/{clientdbs,archives}`;
`engine/archive/manager.go`: manifests, sealed/unsealed states, bootstrap file, TTL/quota
GC, survives engine restart). Graceful close seals it after verifying final roster
revisions and payload closure; unsealed archives restore best-effort; Cloud is fallback.

**`dagger agent -r <trace>`.** `restoreFromTrace` → `restoreTraceSources`
(`internal/cmd/dagger/restore.go`): import the archive bootstrap (control records + call
payloads) into the TUI's DB; `executeRestoreGraph` (`:118-234`): for each roster entry,
`resolveAnchor` rebuilds the encoded **dagql call ID** of the committed LLM from recorded
call frames (`EncodedIDForCallDigest`, `dagql/idtui/frontend_pretty.go:8914`); then
`Rehydrate` = `node(id:$llm){ ... on LLM { spawn(handle,name,state,error,parentHandle) } }`
(`:402-434`), which **loads the ID, i.e. replays the recipe in the new session** (cache
hits where the engine still has results; re-execution otherwise) and creates an inert
runtime; then `Agent.notify` reinstalls subscriptions (skipping the level check for
unactivated restored entries); then adopt + focus. Per-agent failures are skipped with a
warning. Scrollback is the original imported telemetry, loaded on demand.

**How tools, modules and secrets come back.** By recipe: the LLM's ID embeds the IDs of
its bound tool objects, module sources, workspace, skills, expertise. Loading a restored
agent's lazy tool binding goes through `LoadBoundObject`
(`core/llm_object_tools.go:240-270`): in a **host-less client** with
`ContextWithRestoredBindingLoad`, so `host.*` calls are denied and each `secret(uri)`
re-asks the owner via `AuthorizeSecret` (`engine/server/secret_approval.go`), never
"forever". Nothing is stored about secrets beyond the URI already present in the recipe.
The destination's modules are not loaded (`noModule`), and the client checkout is not an
input (design §7.1).

**Idle park / rejoin.** `agentParker` (`internal/cmd/dagger/agent_park.go`, 582 lines at
base): after `--idle-disconnect` (15 min) with all agents settled, no service, no queued
input and **no unsaved workspace changes**, close the engine session; on next input open
a new one under the same trace and re-hydrate from the telemetry the frontend already
holds, via the same `executeRestoreGraph`. The engine continues the same archive
(`engine/server/archive_continuation.go`).

**Known limits (from its own doc):** not crash-complete (only gracefully finalised
archives are trusted); pending mailbox messages/events not restored; `RUNNING` agents come
back `IDLE`; recipe closure can be large; "a complete, integrity-checked frame graph does
not prove independence from source client state, external content, or credentials"
(§7.2); live-workspace fallbacks are not portable; the save baseline lives only in the CLI
process, hence the "must be saved before parking" rule.

## 8. Honest read: what drove the complexity

Ranked by how much code and how many special cases each decision forced.

**1. "No recipes" — the checkpoint must not contain or evaluate dagql IDs.**
Evidence: `checkpoint_value.go:17` ("No producer ID is serialized"),
`checkpoint_module.go:16` ("A checkpoint is input, not permission to evaluate a module
recipe"), `checkpoint_installed_module.go:365-368` (strings that decode as IDs are
refused), `cache_materialized_graph.go:27`. Dagger's native way to say "this value" is an
ID; having banned it, every kind of value needed a bespoke *projection* (writer) and
*reconstruction* (reader): M4, M5, M7–M15 ≈ 6,000 LOC. The original motivation (M1/M2
notes: recipes keep O(history) results alive) was a memory/retention problem, but the
chosen remedy removed identity, laziness, cache reuse and module loading in one stroke,
and each had to be rebuilt by hand (selection = one-selector recipe; memo = cache; captured
module = module source pin).

**2. Treating the on-disk checkpoint as adversarial input.** Evidence: the verifier
(`checkpoint_receipt.go`) re-validates the whole closure on every Commit *and* Load;
canonical-JSON checks on self-written OCI metadata (`checkpoint_filesystem_image.go:82-107`);
tar terminator/padding checks (`:285-320`); `DisallowUnknownFields` everywhere; scoped
blob readers; "digest, never a locator" fingerprints (`checkpoint_opening_checkout.go:17-19`);
random synthetic frames "to prevent conflating distinct restores". Yet the store is a 0700
directory on a "dedicated engine" (`agent_checkpoint.go:21`) and nothing in product code
ever imports a foreign checkpoint. The threat model belongs to a transferable artifact
that was never shipped; it accounts for a large share of the 432 error sites.

**3. Secrets may be neither stored nor re-derived from a recipe, so provenance had to be
proven.** Evidence: M13 — 554 + 195 + ≈120 LOC across `modfunc.go`, `object.go`,
`approvals.go`, `secret.go`, plus a 544-line Python harness — ends up supporting one
field of one module at one commit with five named functions. The baseline already
re-asked for secrets by replaying `secret(uri)` under an approval prompt; that route was
closed by decision 1.

**4. Tool state as "Dang private fields", with code identity verified by hand.** Evidence:
three coexisting module mechanisms (pinned → installed → captured), each added when the
previous one hit a wall (commits "freeze pinned tools with declared edges" → "rebind local
checkpoint tool modules" → "save the selected Dang tool closure"), none removed. Result:
Dang-builtin-SDK only; hard-coded layouts; `captured Dang SDK unavailable in this engine`
on any upgrade; a client RPC extension to diff the checkout against HEAD.

**5. Checkpointing *runtime* state (roster, mailboxes, subscriptions, waits) with a
whole-roster atomic cut.** Evidence: `checkpoint_agents.go` + `agent_checkpoint.go` ≈
1,050 LOC of quiescence predicates, TryLock/busy loops, prepare/seal/abandon, fencing,
leases, incarnations, staged session resources. It makes the cut all-or-nothing: a single
`FAILED` worker, in-flight wait or unsupported tool on any agent blocks saving for all.
The baseline publishes per-agent control records continuously and treats each agent
independently.

**6. A second, parallel persistence stack instead of extending an existing one.**
Evidence: new CAS store with its own atomicity/fsync/locking and no GC (M1), beside the
dagql persisted cache, the engine content store, and the telemetry archive manager (which
already has manifests, atomic writes, GC, TTL/quota, restart survival). Consequences
visible in code: two sources of truth for "is this trace resumable" (picker merge,
`checkpointState`), two scrollback paths (`checkpoint_history.go` vs archive import),
explicit "never fall back" rules between them, and a trace-ID-as-key assumption that
required unsetting `TRACEPARENT` in the dev shell.

**7. Workspace bytes as hand-rolled OCI layers with privacy-motivated shape rules.**
Evidence: M6–M8 + M26 ≈ 1,800 LOC: parentless re-copies of every selection, uncompressed
tars, an 8-layer cap, "independent edit" analysis with hardlink bijections and 256-entry
limits, append profiles, view metadata sidecars, three new fsdiff modes — to avoid using
the snapshot chain the engine already has, because a chain "can contain unrelated
siblings and hidden file versions". The OCI form is never pushed or pulled by product
code; it is consumed only by the same engine's `ImportChain`.

**8. Carrying Git history inside the checkpoint with no remote.** Evidence: M9: a full
`rev-list` pack of the pinned commit per workspace (memoised only within one process),
strict import, and — because a pack cannot carry submodules — `GitlinkSnapshot` threaded
through core Git types, persistence, digests and export refusals. A restored workspace
has no origin or push route (`checkpoint_git.go:20-22`, `:351`), which then needed the
server-side save baseline (M20) and lock binding (M24) to keep export and tool lookups
working "away from the opening checkout".

**9. Coupling checkpointing to session rotation and exit.** Evidence: rotation defaults on
(every 10 turns) whenever checkpoints are available; exit is refused when a cut fails;
the CLI grew admission locks, generation counters, fold gates and "rotation work
reservations" on every async path (`agent_park.go`, `session_agent.go`,
`engine_reconnect.go`, `shell.go`: +550 CLI lines). A durability feature thereby became a
liveness dependency of the interactive prompt, which is why so many refusals in §5 are
user-visible.

**10. Never deleting a superseded approach.** Evidence: §6.4 — prototype (≈1,056 LOC),
opening-checkout writer (test-only) with its live reader/RPC, installed-module and legacy
credential paths kept to read receipts produced days earlier on the same unreleased
branch, plus a recording-only twin of the whole format. Roughly 2,300–2,500 non-test lines
exist only to serve earlier iterations of this branch.

Proportion check: of ≈12,570 live non-test lines, conversation + roster capture (the part
that is conceptually "the agent's state") is ≈1,400 (`checkpoint_conversation.go`,
`checkpoint_agents.go`, writer). The rest follows from decisions 1–4 and 6–8:
re-expressing modules, secrets, filesystems and Git — things the engine already models as
values with IDs — in a second, ID-free, defensively verified format.
