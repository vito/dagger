# dagql cache durability: what exists at the base, and what "pinned agent roots" would take

Code-reading study. Nothing was built or run. Base = `1b3cdb693b00` ("megamerge"); the
checkpoint experiment on top of it is ignored.

**Line numbers** are this checkout's HEAD. For everything cited here HEAD equals base, except:
`dagql/cache.go` (HEAD = base + 20 for lines past ~1090), `engine/server/server.go` (+4 past
line 632), `core/llm.go` (+1 past line 14, +4 past 146, +8..+22 further down),
`core/schema/llm.go` (+48 past line 24, +50 past 357), `core/object.go` (+3..+7 past 212). `core/agent.go`
lines are base lines (read with `fileAt`). `internal-docs/*`, `dagql/cache_persistence_*.go`,
`dagql/persistdb/*`, `engine/archive/*`, `engine/snapshots/*` (except `fsdiff`) are byte-identical
to base.

"Not determined" means I did not read enough code to assert it; those items are collected in §11.

---

## 0. Five facts that reshape the question

1. **Saves are already differential and already run at runtime, just not for the engine.**
   `Cache.Checkpoint` (`dagql/cache_persistence_worker.go:34-59`) saves "without closing: the
   same save as Close's, the closure of the stored roots in one transaction". It is gated to the
   Cloud's *blob-backed* cache (`:35`), which "never marks its store dirty" and "restores the last
   save however its process ended, a crash included" (`dagql/cache.go:600-606`, `687-698`). The
   stated reasons the engine cache is excluded: it has snapshots that "may no longer match" the
   store, and its save *encodes live values* whereas the Cloud "never decodes a value, so its save
   copies stored records as they are" (`worker.go:23-25`).
2. **Snapshot ownership is already written incrementally, at runtime, to containerd's bolt DB.**
   Every result that owns a snapshot gets a lease named `dagql/result/<resultID>/<role-path>`
   (`dagql/cache.go:2343-2357`) created by `syncResultSnapshotLeases` (`cache.go:2429-2537`) →
   `snapshotManager.AttachLease` (`engine/snapshots/persistent_metadata.go:283-410`), one bolt
   transaction per lease (`:412-431`). What is *not* written at runtime is the dagql side that
   gives those result IDs meaning.
3. **`LLM` and `Agent` cannot be persisted at all today**: no `EncodePersistedObject`, no family
   (`core/persisted_families.go:12-83`), and no `LLM` field is `IsPersistable`
   (`core/schema/llm.go:71-425`). Everything *under* an agent's state already can be (§3).
4. **"Look a result up by recipe digest, hit ⇒ no replay" already exists** as the first step of
   every recipe load: `recipeLoadState.loadRecipeVertex` calls `lookupCacheForDigests(id.Digest(),
   id.ExtraDigests())` before loading any input (`dagql/server.go:1672-1678`,
   `dagql/cache.go:7881-7966`).
5. **Merging a bundle of persisted records into a running/starting cache already exists** and is
   used at every engine start: `mergeImageEntries` → `MergeValues(ctx, ImageCacheID, bundle)` from a
   `bundle.json` plus blobs read in place (`engine/server/image_entries.go:27-101`,
   `server.go:600-609`). The bundle format relocates engine-local result IDs
   (`dagql/cache_transfer_types.go:71-107`).

---

## 1. Dirty start, step by step; why all-or-nothing

### 1.1 What happens

On-disk layout (`engine/server/server.go:637-657`, `767`):

| path under `<root>` (default `/var/lib/dagger`) | what | wiped on dirty start |
|---|---|---|
| `dagql-cache.db` (+`-wal`, `-shm`) | dagql persistence store (SQLite) | yes |
| `worker/snapshots/` + `metadata.db` | snapshotter data + its bolt metastore | yes |
| `worker/content/` | content store (blobs) | yes |
| `worker/containerdmeta.db` | containerd metadata bolt DB: leases, snapshot/content records, GC | yes |
| `worker/cachemounts/`, `worker/executor/`, `worker/contenthash/` | mount pool, runc state, content-hash tree files | yes |
| `worker/metadata_v2.db` | path is defined (`:126`, `:653`); I found no other reference | (in `worker/`) |
| `secret-salt` | 32-byte salt (`:659-692`) | no |
| `telemetry/clientdbs/`, `telemetry/archives/` | telemetry stores + archive manifests (`engine/server/archive.go:38-46`) | no |
| cache volume directory (if `cacheVolumes.dir` set) | must be outside `worker/` "which a local cache reset removes" (`cache_volume_dir.go:74-80`) | no |

Sequence:

1. `NewServer` → `initLocalCacheState` runs `initLocalCacheStateOnce` at most twice
   (`server.go:715-752`).
2. Attempt 1 opens everything as if state were good: both bolt DBs with `NoSync`, `NoFreelistSync`,
   `NoGrowSync` (`:958-1017`); snapshotter; blob store; containerd metadata DB `Init`; lease
   manager; snapshot manager (`:763-850`). A bolt open failure is itself a reset reason (`:770-772`).
3. `dagql.NewCache(dbPath, …)` (`dagql/cache.go:545`): open SQLite (`prepareCacheDBs`, `:2616`,
   WAL, `synchronous=OFF`); read `meta.schema_version` — mismatch ⇒ wipe DB files and reopen
   (`:589-598`); read `meta.clean_shutdown` — `found && != "1"` ⇒ `CachePersistenceResetUncleanShutdown`,
   wipe DB files (`wipeSQLiteFiles`, `:2696-2714`), reopen empty (`:607-623`, `687-689`). Import of
   the now-empty DB calls `reconcileEmptyOwnerLeases` (`cache_persistence_import.go:73-75`,
   `cache_snapshot_scope.go:149-157`), i.e. deletes every `dagql/result/` lease. Then it writes
   `schema_version` and `clean_shutdown=0` (`:656-667`).
4. Back in the server: `PersistenceResetReason() != None` ⇒ returns
   `"dagql_unclean_shutdown"` (`server.go:861-863`). The loop closes everything it just opened
   (`closeLocalCacheStateForReset`, `:879-919`, using `CloseDiscardingPersistence`), then
   `removeLocalCacheStateOnDisk` (`:921-938`): **rename `worker/` → `worker-trash-<nanos>`** (O(1),
   `trash.go:54-83`) and `RemoveCachePersistenceStore` (delete the SQLite files again).
5. Attempt 2 builds snapshotter, content store, containerd metadata, snapshot manager and dagql
   cache from empty directories. A second reset reason is fatal (`:733-738`).
6. Later in `NewServer`: `startLocalCacheTrashSweeper` deletes trash trees in the background with a
   20 % duty cycle, lazily unmounting leftover mounts first (`trash.go:145-195`, `295-314`);
   `mergeImageEntries` re-merges what the engine image ships (`:609`).

The same reset happens for a schema mismatch, an import error, or a dagql open failure
(`cache.go:536-543`, `server.go:859`). `import` failing only on owner-lease reconciliation is
returned as a hard error instead (`cache.go:625-627`).

Graceful path for contrast (`server.go:1095-1313`): stop remote cache integration → wait for GC →
remove sessions → close client DBs → prune → `engineCache.CloseWithShutdownError` (quiesce,
`persistCurrentState`, then `clean_shutdown=1`; `cache.go:6757-6817`) → close bolt DBs. **There is
deliberately no fsync/syncfs anywhere** (`server.go:1281-1295`): "a host crash before writeback,
even after a reported successful stop, can lose them … stale or partial state can go undetected."

### 1.2 Why it is all-or-nothing

Stated rationale: "those snapshots and content are only meaningful if the dagql graph that owns
them is trusted" (`internal-docs/cache_persistence.md:170-172`); "its snapshots may no longer match
it" (`cache.go:600-601`). Concretely, after a crash the SQLite file holds the cache **as of the
previous graceful stop** (nothing is written in between except `clean_shutdown=0`), while
containerd/snapshotter state is **as of the crash**. Inconsistencies, classified:

| # | inconsistency | real hazard or conservative? |
|---|---|---|
| a | DB rows whose results were pruned since the last save: their owner leases were deleted and containerd GC may have removed the snapshots/blobs | **Real but detectable.** `AttachLease` `Stat`s every snapshot of the chain before and after attaching and returns `errNotFound` (`persistent_metadata.go:300-317`, `397-407`). Today that fails the import ⇒ wipe; nothing drops just the affected root. |
| b | Leases named for result IDs allocated after the last save; `meta.next_result_id` is stale, so a restarted engine would reuse those numbers | **Already handled.** Import ends with `DeleteStaleDaggerOwnerLeases(keep)` (`import.go:736`, `persistent_metadata.go:576-593`) before any call is admitted, and `raiseNextResultID(max+1)` (`import.go:558`). Conservative. |
| c | Results created since the last save are simply absent from the DB | Not an inconsistency; it is the *loss* we want to avoid. Their snapshots become unowned and are collected by (b) + GC. |
| d | Three stores updated non-atomically: `containerdmeta.db`, `snapshots/metadata.db`, snapshot directories | After a **process** kill each bolt file is whole (a commit that did not reach its meta page is invisible; `NoSync` only matters if the kernel dies). Cross-store orphans are containerd's normal GC business. I did not read vendored containerd to confirm its cleanup of backend snapshots unknown to metadata. Conservative for process death; **real for host crash/power loss** — which is equally real after a graceful stop today (`server.go:1281-1295`). |
| e | Snapshots that were *active* (being written) at the crash | Results of immutable types reference snapshots committed at creation (`engine/snapshots/refs.go:713-730`). In-flight work is held by operation/transfer/pull leases, all deleted at start (`server.go:864-874`, `lease.go:43-83`). **Real only for mutable-backing owners** (`PersistedRefLocalBacking`, `cache_persistence_codec.go:378-380`): `CacheVolume`, `ClientFilesyncMirror`, `RemoteGitMirror` (`core/cache.go:196`, `core/client_filesync_mirror.go:54`, `core/git_remote_mirror.go:63`) can be torn at file level. |
| f | Snapshot-manager auxiliary metadata lives only in the dagql DB and is rewritten whole per save (`worker.go:460-484`): content-hash trees, snapshot→blob links, imported-layer indexes | **Real for content hashes.** "Imported hashes must survive a restart: rescanning uses a different file hash format" (`persistent_metadata.go:22-29`; doc `:504-513`): a host-imported directory whose XXH3 record is missing rehashes with SHA-256 and gets a different content digest than the e-graph recorded. Blob links are partly recoverable from snapshot labels (`persistent_metadata.go:482-505`); imported-layer indexes "are reuse hints and do not own resources" (doc `:553-554`). |
| g | Half-attached results, in-flight lazy evaluations, session-owned rows, unprepared merged payloads | Never reach disk: a save keeps only roots whose whole closure is cleanly attached (`cache_persistence_walk.go:296`, `910-961`). Only a hazard for a "write every mutation" design. |
| h | Leftover mounts/processes of the dead engine under `worker/` | The trash sweeper already copes for the trashed tree (`trash.go:175-183`). With the engine as PID 1 of its container the mount namespace dies with it. Needs care (not verified) if `worker/` were kept. |
| i | SQLite itself | WAL + `synchronous=OFF`: atomic across process death, corruptible across host crash. The blob-backed cache uses `NORMAL` for exactly that reason (`cache.go:2617-2626`). |

Net: for a **process** crash (crash, OOM-kill, `kill -9`, container kill) the stores are
individually coherent and the existing import already reconciles leases toward the dagql graph.
The wipe is forced by one thing only: **the dagql DB is stale by design**. (a) and (f) are the
genuine hazards, both scoped per root; (e) concerns types an agent's committed state does not need
to pin. Host crash is a separate, already-accepted exposure.

### 1.3 What already survives unclean shutdown

- **Telemetry archives** (`engine/archive/manager.go`): one JSON manifest per trace, every write
  is temp file → `fsync` → rename → directory `fsync` (`atomicWrite`, `:812-843`); state machine
  `active → finalizing → closed`. On load, `active`/`finalizing` become `interrupted` with a reason
  and are still served (`:226-232`); an unreadable manifest is indexed as corrupt and never fails the
  load (`:205-239`); TTL 7 d, quota 10 GiB, agent archives evicted last (`:24-27`, `:710-760`).
  The session title is persisted immediately "so an archive recovered after an engine crash keeps
  it" (`:572-575`). `initArchives`: "Telemetry archives survive worker cache resets and engine
  restart" (`engine/server/archive.go:39`), and a broken archive dir disables archives rather than
  the engine (`:60-70`). This is the store today's `dagger agent -r` resumes from
  (`manager.go:663-664`, `archive.go:501`; the sealed `Bootstrap` sidecar is the agent bootstrap).
  I did not read the restore path itself, nor `engine/clientdb`'s SQLite pragmas.
- **Secret salt**: plain `os.WriteFile`, regenerated when missing or short (`server.go:675-691`).
  Not crash-hardened, and a regenerated salt changes scoped SSH socket handles
  (`internal-docs/session_resources.md:296-300`).
- **Cache volume directory** (`engine/cachevolumedir/store.go:22`): "Every change a crash could
  interrupt is a rename or a temp-file-and-rename"; records the creating `EngineVersion` (`:103`,
  `:457`).

---

## 2. Persistable roots

- `Field.IsPersistable()` sets `FieldSpec.IsPersistable` (`dagql/objects.go:1816-1822`, `1116`),
  copied to `CallRequest.IsPersistable` with `TTL` (`objects.go:735-737`).
- The flag rides on the shared in-flight call (`cache.go:7684`, `7782`); when the result is
  published, or on a later hit (`cache_egraph.go:1423-1437`), the cache calls
  `upsertPersistedEdgeLocked` (`cache.go:2030-2068`): one `persistedEdge{resultID, createdAt,
  expiresAtUnix, unpruneable}` per result (`cache.go:196-201`), which takes one ownership count.
- A resolver can veto per result: `DeclinePersistence(ctx)` (sticky `persistDeclined`,
  `cache.go:3623-3628`) and `BindToSession(ctx)`, which also makes the value unusable by any other
  session, forever, including after restart (`dagql/cache_persist_decline.go:21-52`,
  `cache_persistence_self.go:50-55`).
- **What an edge retains**: the result plus its exact dependency closure (`sharedResult.deps`):
  `AttachDependencyResults` edges (`cache.go:8942-9036`), explicit dependencies, and the result
  references inside its recorded call frame — receiver and ID arguments ("`PersistedRefCall` …
  Nonzero refs keep their existing dependency ownership", `cache_persistence_codec.go:371-374`; a
  record whose call references a row that is not a direct dependency is refused,
  `cache_value_capture.go:1249-1252`). A save *requires* the whole closure:
  "a dependency is outside persisted root closure" is an error (`walk.go:990-993`).
- **Marked persistable at base** (non-test):
  - `Query`: `__schemaJSONFile`, `_remoteGitMirror`, `_clientFilesyncMirror` (`core/schema/query.go:33-55`); `cacheVolume` (`cache.go:22`); `_httpState`, `__httpFile`, `_resolve` (`http.go:35-52`); `Host.__gitDir` (`host.go:174`).
  - `Container`: `from`, `withFile`, `withoutFile(s)`, `withFiles`, `withNewFile`, `withDirectory`, `withoutDirectory`, `withExec`, `withSymlink`, `asTarball`, `withRun` (`container.go:94-1084`).
  - `Directory`: 30 fields (`directory.go:66-416`); `File`: `contents`, `withName`, `search`, `withReplaced`, `withTimestamps`, `chown`, `asGitBundle`, `extract` (`file.go:62-151`). I did not list the Directory names.
  - Git: 46 fields across the Git types (`git.go:98-575`; names not listed), `__gitSparseCovers`.
  - `Workspace.__pullDirectory`, `__pullRepository`; `WorkspaceGit.__checkout`, `.directory` (`workspace.go:150-151`, `651-659`).
  - `Module.runtime` (`module.go:412-416`); `_moduleDefinition`, `_moduleNamespacedDefinition`, `_moduleTypesDefinition` (`modulesource.go:3951-4352`).
  - **Every module function** unless its cache policy is `never` or `session` (`core/typedef.go:317-339`), plus module object state calls (`core/object.go:1478`, `object_state.go:290`, `object_reload.go:118`, `collection_state.go:25`).
  - **Not marked**: every `LLM`, `Agent`, `Changeset` field and the public `Workspace` fields. Many
    are still retained indirectly, as dependencies of a module function's result.
- `MakeResultUnpruneable` is the same edge with `unpruneable=true` and no expiry
  (`cache.go:2108-2128`); used for core typedefs.
- **Pruning** only ever cuts persisted edges (`removePrunedEdge`, `cache.go:2143-2187`) and lets
  ownership cascade. Candidates: has an edge, not unpruneable, not in any live session's closure,
  and (disk mode) not used within `KeepDuration` unless expired; order: expired first, then least
  recently used (`internal-docs/cache_pruning.md:537-575`). Default policies: local-source /
  cache-mount / git-checkout records kept 48 h within 512 MB; everything else kept 60 days within
  the disk budget; then "all" under pressure (`engine/server/gc.go:632-654`). A second, structural
  pass cuts edges regardless of age once the estimate exceeds 4 GiB, down to 3 GiB (doc `:436-443`).
  `last_used_at` is updated on every hit and saved in the `results` row.

---

## 3. Which object types can be persisted

A type is persistable when it implements `PersistedObject` + `PersistedObjectDecoder`
(`dagql/cache_persistence_self.go:108-123`; the signatures take `*PersistEncodeContext` /
`*PersistDecodeContext`, not what the doc shows) **and** is registered as a
`PersistedObjectFamily` with a reference `Visitor` (`cache_persistence_codec.go:576-619`). An
object result whose value is not an encoder fails with "type %q does not implement persisted
object encoding" (`self.go:268-271`).

| type | codec | snapshot links | notes |
|---|---|---|---|
| `Directory`, `File` | yes (`core/directory.go:264`, `448`; `core/file.go:238`, `413`) | yes (role `snapshot`) | snapshot form or lazy-recipe form (§4); `Transfer` codec too |
| `Container` | yes (`core/container_persistence.go:43`, `core/container.go:1887`) | yes, per part | per-part pending/absent/completed |
| `Changeset` | yes (`core/changeset.go:687-706`) | via its Directories | payload is just `{beforeResultID, afterResultID}` (`:607-610`) |
| `Workspace`, `WorkspaceGit` | yes (`core/workspace.go:881`, `936`, `1428`, `1448`) | via rootfs/mounts/source rows | payload carries **`ClientID`, `HostPath`, `ModuleClients`, `ClientModules`** of the session that made it (`:711-735`); a `clientLocal` source is persisted as a bare kind (`:759-760`) and cannot read a host after restart |
| `GitRepository`, `GitRef`, `GitCommit`, `GitBundle`, `GitRemoteHandle` | yes (`core/git.go:870`, `960`, `1065`, `1088`, `1118`, `1148`) | `GitRepository` yes (`git.go:545`) | which of its links are mutable local backing: not determined |
| `ModuleObject` | yes (`core/object.go:1014-1092`) | via referenced rows | fields encoded as `persistedModuleObjectValue` (null/scalar/array/object/`resultRef`/`callID`, `:1107-1141`); handle-form IDs in private fields are loaded and turned into tracked deps at attach time (`:953-992`); the `Module` is not in the payload — it comes from the decoding schema and is re-owned via `DecodedDependencyResults` (`:1094-1104`) |
| `Module`, `ModuleSource` | yes (`core/module.go:1204`, `1326`; `core/modulesource.go:900`, `1134`) | via rows | |
| `Secret`, `Socket` | yes (`core/secret.go:56-81`, `core/socket.go:80`, `92`) | no | **handle + name only**, never plaintext |
| `Service` | yes (`core/service.go:119-200`) | via container | the definition (container, args, host-socket handles); a *running* service is session state and is not persisted |
| `Expertise` | yes (`core/agents.go:212-215`) | via its `Artifact` | |
| `CacheVolume`, `Volume` | yes (`core/cache.go:352`, `444`; `core/volume.go:206`, `262`) | `CacheVolume`: local backing | |
| `LLMContent`, `LLMTokenUsage`, `LLMVariable`, `Prompt`, `JSONValue`, `Error`, typedefs, … | yes (leaf data families, `persisted_families.go:51-82`, `persisted_metadata.go:353-369`) | no | |
| **`LLM`** | **no** | — | see below |
| **`Agent`** | **no** | — | a runtime handle, not a value: `Seed`, `Handle`, `Name` (`core/agent.go:37-64`); references are gated on a per-incarnation session resource `agent-reference:<incarnation>:<handle>` (`:143-147`); `spawn` is `DoNotCache`+`Reevaluate` (`schema/llm.go:359-362`) |
| `LLMMessage`, `LLMContentBlock` | no family | — | plain structs with JSON tags (`core/llm.go:895-913`) |

**`LLM` state** (`core/llm.go:106-156`, `core/mcp.go:177-242`) and what a payload would reference:

| field | nature | payload |
|---|---|---|
| `Messages []*LLMMessage` | full history, plain data with JSON tags | inline JSON — but see §8 on O(n²) |
| `Expertise` (`ObjectResultArray[*Expertise]`) | attached results | result refs (already deps, `llm.go:1293-1300`) |
| `mcp.workspace` | attached `Workspace` | result ref (dep, `:1301-1312`) |
| `mcp.boundTools[]` | object + composition-time class (`objType`) + owner | result ref to the object **and** to the class's `Module` (both deps, `:1313-1349`); the class itself is not a value. A "lazy binding (restored from a persisted session)" with no loaded object already exists (`:1327-1331`) |
| `mcp.skillDirs[]` | owner + `Directory` | result refs (deps, `:1350-1364`) |
| `mcp.mcpServers` | name → `Service` result | result refs to the Service definitions. **Not declared in `AttachDependencyResults`**: kept alive only as the argument of the ancestor `withMcpServer` call, so a codec referencing it by row would fail the "direct dependency" check until it is declared |
| `model`, `provider`, `reasoningEffort`, `maxSteps`, `disableDefaultSystemPrompt`, `OwnerAgentHandle`, `ComposingExpertise`, `mcp.standalone`, `mcp.ownerAgent`, `mcp.scopeBase` | scalars / one LLM ref | inline |
| `endpoint*`, `mcp.selfLLM`, `continuation`, `stateChanged`, `readSkills`, `lastResult`, `returned`, `mu` | credentials, live clients, per-step scratch | must **not** be persisted; re-derived per session |

So an `LLM` codec is mechanically small: inline scalars + messages, and result refs to rows that
are already its dependencies and already persistable. Obstacles are elsewhere: (1) `mcpServers`
are not deps; (2) the closure of one LLM head contains every ancestor LLM value in the chain,
because each call frame names its receiver (§2) — so *every* ancestor needs the codec and gets a
row; (3) the `llm` constructor and the route fields are keyed per session (`llmSessionInput`,
`schema/llm.go:1168-1190`; `ResultCall.SessionBound`, `cache_call_scope.go:73-77`) — the recorded
session ID is part of the ID's digest and is replayed as recorded (`dagql/server.go:1928-1933`), so
the same ID still resolves to the same digest in a later session; (4) values reached through the
workspace or tools may require session resources (§4).

A consequence I could not rule out: module functions are persistable by default, so a module
function that returns or stores an `LLM` (a `ModuleObject` field holding an LLM result ref) puts an
`*LLM` row inside a persisted root's closure **today**; the shutdown save would then fail at
`self.go:270` → `worker.go:344` → no clean marker → full wipe at next start. I found no guard at
edge-creation time. Whether this occurs in practice was not determined.

---

## 4. Lazy persistence and session resources

- **Unmaterialized results are persistable** when their deferred operation is structurally
  representable: `Directory`/`File` encode either a *snapshot form* (snapshot identity + the
  original operation's `lazyKind`/`lazyJSON`) or a *lazy form* (operation recipe with result refs
  to its inputs) (`core/directory.go:312-373`); with neither, `ErrPersistStateNotReady`. `Container`
  records each part as pending/absent/completed (doc `:437-457`). Decode never opens a snapshot;
  `DirectoryRestoreLazy`/`FileRestoreLazy` open it on first filesystem demand
  (`core/stored_snapshot.go:21-31`).
- For durability this cuts both ways: a persisted *lazy-form* root guarantees a recipe, not bytes.
  A pinned agent root must be **evaluated** before it is saved, otherwise resume re-executes.
- **Live encoding can refuse.** `Directory.lockForPersistence` and the container/part stores return
  `ErrPersistStateNotReady` when a body is in use (`core/filesystem_output.go:118`, `180`, `240`;
  `core/container_persistence.go:178`, `195`). Only the shutdown persister may wait for those
  latches (`PersistEncodeContext.Quiescent`, `cache_persistence_codec.go:47-52`;
  `worker.go:549-552`). In today's save any such error aborts the whole transaction
  (`worker.go:344-346`).
- **Session resources** (`internal-docs/session_resources.md:508-537`): `Secret`/`Socket` persist
  only their handle; each row's envelope carries `sessionResourceHandle` (`self.go:80`); import
  recomputes the transitive `requiredSessionResources` of every row, deps first
  (`import.go:515-551`). A later session gets the hit only if it has bound every required handle:
  `selectLookupCandidateForSessionLocked` on request and digest lookups, and
  `sharedResultLookupCanonicalEquivalentForSession` on result-ID loads
  (`cache_persistence_resolver.go:132-135`); serve paths re-check (`cache.go:7956-7961`).
  Handles are derived so they can match again: provider secrets from plaintext (or `cacheKey`),
  `setSecret` from name + scoped accessor, SSH sockets from key fingerprints + salt
  (doc `:189-333`). An `Agent` reference handle embeds the runtime incarnation
  (`core/agent.go:143`) and can never match again — by design.
- `BoundSession` results persist with their mark and are never served to another session
  (`self.go:50-55`).

For agent resume this means: an LLM/Workspace value that transitively depends on a secret is a
**conditional** hit. The resuming session must first re-bind equivalent secrets (same plaintext ⇒
same handle), or the lookup is a miss even though the row is on disk.

---

## 5. Snapshot ownership

- An object reports the snapshots it owns via `PersistedSnapshotRefLinks()` and its encoding's
  `SnapshotLinks` (`self.go:103-106`, `705-724`); the row's links are stored in
  `result_snapshot_links(result_id, ref_key, role, output_path)` (`schema.sql:111-118`).
- At runtime each non-borrowed link is a containerd lease `dagql/result/<id>/<path,role>` holding
  the snapshot, its whole parent chain and their blobs as flat resources
  (`persistent_metadata.go:325-351`, `456-468`). A snapshot a dependency already holds is "borrowed"
  and gets no lease of its own (`cache.go:2451-2459`). Collection of the result removes its leases
  (`resultSnapshotLeaseCleanup`, `cache.go:2391-2427`); containerd GC then reclaims.
- At import: load snapshot-manager metadata; compute desired lease IDs from the imported rows;
  `AttachLease` each in parallel; **then** delete every other `dagql/result/` lease
  (`import.go:649-738`). "attach desired leases first, then delete stale ones … biases failure
  modes toward temporary over-retention" (doc `:607-613`). Then transfer, operation and image-pull
  leases of the dead process are released (`server.go:864-874`).
- **Guarantee that a referenced snapshot still exists**: none is assumed; it is *checked*.
  `AttachLease` walks the chain with `Snapshotter.Stat`, attaches, and `Stat`s again because
  "AddResource does not check whether a target still exists" (`persistent_metadata.go:397-407`). A
  missing snapshot is `errNotFound` ⇒ import error ⇒ whole-store wipe. What makes the check pass
  after a *clean* stop is simply that the lease recorded in bolt at runtime kept the snapshot alive.
  After a crash the same holds for any result whose lease was attached before the crash and whose
  bolt commit reached the page cache.
- Content-hash trees are files under `worker/contenthash/` during the run, "a cache of the process,
  not a record: the dagql checkpoint stays authoritative across restarts"; the previous process's
  files are trashed at start (doc `:515-545`, `trash.go:95-123`).

---

## 6. Can a subset of roots be made durable incrementally?

### 6.1 Obstacles, concretely

1. **Single snapshot at close.** Less of an obstacle than the doc says: the save is a differential
   apply against in-memory fingerprints of what the DB holds (`persistKept`,
   `cache_persistence_kept.go:75-110`; `walk.go:416-436`), the read holds `egraphMu` only in 10 ms
   pieces with writer notes (`walk.go:13-40`, `699-775`), and SQL runs with no graph lock. What is
   missing for the engine: (i) permission to run before close; (ii) the read still walks **every**
   entry, term and class (`walkStoreLocked`, `walk.go:597-643`) — O(cache). I found no benchmark
   of this walk; the comparable prune snapshot holds the read lock 1-2 s per million results
   (`cache_pruning.md:908-912`); (iii) roots are "all
   persisted edges", there is no notion of a durable subset; (iv) one un-encodable or busy row
   fails the whole save (§4).
2. **Live encoding.** The live-safe encoder exists: `CapturePersistedRecord` /
   `holdRowsForCapture` "never waits" and reports `ErrPersistStateNotReady` for rows being evaluated
   (`cache_persistence_capture.go:10-21`, `82-93`), and the export path already turns that into
   "leave this root out, ask again later" (`WithExportedValues`, `cache_value_capture.go:1267-1278`).
   The SQLite save path has no such tolerance.
3. **Engine-local result IDs.** Payloads, call frames, `result_deps`, lease names all use
   `sharedResultID`. Harmless if the rows are re-imported into an *empty* cache with the same
   numbers (what import does). A problem only when durable rows must be added to a cache that
   already has rows — then the merge path's relocation is the existing answer
   (`TransferredValue.SenderNumber`, held rows by recipe; `cache_transfer_types.go:71-107`).
4. **Mirrored-graph invariants.** Import validates hard and wipes on any violation: every dep, edge,
   term input, class and snapshot link must resolve (`import.go:289-491`), term digests are
   recomputed and compared (`:411-416`), ownership is validated (`:489`). A subset written by the
   existing `assemble` satisfies these by construction (it emits the closure plus exactly the terms
   and classes it names, `walk.go:983-1043`). A subset produced by any *other* writer has to
   reproduce that selection.
5. **containerd lease/metadata consistency.** Leases are already durable-ish and reconciled (§1.2
   b). The new requirement is the reverse of today's: on a dirty start, *keep* `worker/`, import the
   durable subset, let `DeleteStaleDaggerOwnerLeases` + one GC pass discard everything else. That
   replaces an O(1) rename with a containerd GC over a possibly huge store at startup
   (`snapshotGarbage`: "The first pass after startup always collects", doc `:766-770`).
6. **fsync semantics.** bolt `NoSync*` + SQLite `synchronous=OFF` + no final sync: durable against
   process death, not against host crash. Making only the dagql side crash-proof (`NORMAL` + WAL
   checkpoint, as `Checkpoint` does at `worker.go:52`) is cheap; the lease/snapshot metadata and
   snapshot file data are not synced, and `server.go:1290-1295` explains why syncing is avoided
   (`syncfs` stalls for minutes on shared disks).
7. **Mutable/unfinalized snapshots.** Not an issue for immutable results (§1.2 e). A pinned root
   must not own local mutable backing (cache volumes, filesync/git mirrors) — or must accept torn
   contents.
8. **Auxiliary snapshot metadata** (§1.2 f) must be saved for every snapshot in the durable
   closure, in the same commit as the rows; today it is exported for *all* snapshots, and "writing
   one … hold[s] all of them in memory at once" (doc `:540-542`).
9. **Session binding.** Durable rows are still conditional on session resources (§4), and anything
   `BoundSession` or keyed to an agent runtime incarnation is unreachable after restart.

### 6.2 Three least-invasive shapes

**Shape A — durable roots in the same DB; dirty start keeps their closure instead of wiping.**
Add a durability mark to the persisted edge (a column on `persisted_edges`, or a `meta` key naming
the durable set). When an agent commits a step: evaluate the head, mark its edge durable, run a
save. On a dirty start: delete every row outside the durable edges' closure (the DB is stale for
them anyway), import the rest, drop any root whose `AttachLease` reports a missing snapshot, let
lease reconciliation + GC discard the rest of `worker/`.
Touches: `persistdb/schema.sql` (+ schema bump), `cache.go` `NewCache` dirty branch,
`cache_persistence_walk.go`/`worker.go` (root filter for runtime saves; treat not-ready as "leave
root out"; subset of snapshot metadata), `import.go` (per-root failure instead of whole-store),
`engine/server/server.go` (`initLocalCacheState` must not trash `worker/` for this reason; unmount
leftovers), plus an `LLM` codec.
Sharpest risks: the server-side change inverts the one assumption every reset path relies on
("unclean ⇒ empty worker"); startup after a crash becomes a GC over the whole store; a full store
walk per agent step unless the walk is restricted to the durable closure (the `persistKept`
fingerprint table assumes it mirrors one consistent root set — a root-restricted save needs its
own kept table or it will delete the non-durable rows from the DB and re-write them at the next
full save).

**Shape B — a second small SQLite DB with the same schema, holding only durable closures.**
Same row format and writer (`applyPersistStateSnapshot` already takes `db`/`pdb` as parameters,
`worker.go:233`), its own `persistKept`, opened with `synchronous=NORMAL`. Written at agent commits
from a closure-restricted read. The main DB keeps today's contract untouched. At startup: main DB
clean ⇒ ignore/discard the side DB (the main one already holds those rows); main DB wiped ⇒ import
the side DB into the empty cache with its original numbers (no relocation needed), then proceed as
in A for leases.
Touches: `cache.go` (second handle), a closure-restricted reader (new, but can reuse
`readEntryLocked`/`assemble` on a seeded ID set instead of a full walk), `import.go` (take a
`*persistdb.Queries` instead of `c.pdb`), and the **same** `server.go` change as A.
Sharpest risks: identical to A on the worker side (it does not avoid keeping `worker/`); two
stores that must never both be imported; the restricted reader must select terms/classes exactly as
`assemble` does or import wipes.

**Shape C — export the durable closure through the transfer path to a directory outside
`worker/`; merge it at startup the way the image's entries are merged.**
`WithExportedValues(ValueSelection{Roots, Known})` captures live, never waits, leaves busy roots
out, and produces a `ValueBundle` (records naming rows by sender number) plus exported layer
chains (`cache_value_capture.go:1267-1308`; `cache_transfer_types.go:15-28`, `297`). `MergeValues` /
`RestoreValues` relocate, dedupe by recipe ("an unexpired value: the entry keeps it"), and attach
parts as offers that materialize on first use (`cache_value_merge.go:34-69`, `114-122`).
`mergeImageBundle` is the working precedent for "JSON bundle + blob directory, merged before the
server serves, engine starts without it if anything is wrong" (`image_entries.go:44-101`), including
blobs read in place (`blobstore.WithImageBlobs`, `server.go:793`). `KnownRows` gives incrementality:
rows the recipient already merged are sent as held rows.
This shape **does not depend on `worker/`, bolt, leases, or the dagql DB surviving**, so today's
wipe-on-dirty can stay exactly as it is, and it is the same mechanism that would carry agent state
to another engine or the Cloud.
Touches: an `LLM` codec + family + visitor; a small engine-side writer/reader for a bundle
directory under `<root>` (new, modeled on `image_entries.go`); nothing in `NewCache` or
`initLocalCacheState`.
Sharpest risks / unknowns: (i) every workspace snapshot is diffed into a layer blob and stored a
second time, per step; resume pays an unpack; (ii) families without a `Transfer` codec
(`Workspace`, `Changeset`, `ModuleObject`, `Module`, Git types — only filesystem families,
`ModuleSource`, `HTTPState` have one, `persisted_families.go:14-45`) — tests transfer a `Workspace`
and a `Module` (`core/schema/workspace_identity_test.go:143-164`,
`core/module_definition_test.go:80-92`) so plain-reference families do travel, but local-backing
roles are "never transferred" (`codec.go:378-380`), which affects Git-backed state; (iii) transfers
leave session-bound values out (`self.go:53-54`) and the Cloud drops calls only their session can
match (`cache_call_scope.go:79-101`) — whether an export of a per-session-keyed `llm` chain keeps
its recipe index was not determined; (iv) merged records are "imported" rows whose parts are
offers; the failure mode for a missing blob is "run the recipe again", which is the desired
fallback, but needs confirming for these types.

Ranking by blast radius: C (no change to reset logic) < B < A. Ranking by runtime cost per agent
step: A/B (row writes only; snapshots stay where they are) < C (layer export).

---

## 7. Compatibility across engine builds

- The only store-level gate is an exact string compare of `meta.schema_version` against
  `cachePersistenceSchemaVersion = "27"` (`cache.go:245`, `589-598`); mismatch ⇒ wipe DB **and**
  worker state. There is no engine-version check in `NewCache`.
- Per row: `env.Version != persistedResultEnvelopeVersion (5)` ⇒ import error ⇒ wipe
  (`import.go:190-192`, `self.go:34`). Unknown provenance kinds, term-digest mismatches, missing
  referents ⇒ wipe (§6.1-4).
- Object payloads have **no per-family version**. The convention in the version history
  (`cache.go:203-244`) is that any change to how a payload is read — container payload shape (18),
  module-object handles (17), a removed field's records (24), even the content-checksum output
  format — bumps the global schema version and discards everything. An `LLM` payload would join
  that regime: every change to `LLMMessage`/`LLM` JSON forces a global bump, or silently
  mis-decodes.
- Things that cause misses rather than wipes: schema-digest-keyed calls (`CurrentSchemaInput`,
  `cache_inputs.go:105-114`), per-session/per-client keys, module source / SDK content digests
  (a dev build changes the built-in SDK digests, `server.go:605-609`), view (engine version)
  filters. Not studied further.
- **`hack/dev` today**: the dev module restarts the engine with `docker stop --time=-1` ("Let the
  engine flush its persistent cache and mark a clean shutdown") then `docker rm -v` and re-runs with
  the named volume `dagger-engine.dev:/var/lib/dagger` (`.dagger/modules/engine-dev/docker.go:107-155`).
  So a rebuild keeps the cache **iff** the schema version is unchanged, the stop completes inside
  the engine's own budget (default 5 min, `cmd/engine/main.go:200`), and the final save succeeds
  (one un-encodable row fails it, §3). The history comment spans versions 17 to 27 (ten bumps); I
  did not date them, so "how often" in calendar terms is not determined.
- For Shape C the bundle is subject to the same envelope/payload compatibility, but a failed merge
  costs only the bundle, not the cache.

---

## 8. Startup cost

- **Import is fully eager for structure**: every table is listed (`import.go:54-68`), every row
  becomes a `sharedResult` with its decoded call frame and its envelope kept in memory
  (`:212-232`), all terms/classes/digest postings/deps are rebuilt under one `egraphMu` hold
  (`:104-569`). Only two things are lazy: decoding object payloads into typed values (first hit,
  `ensurePersistedHitValueLoaded`, `:1049`; scalars and absent values decode eagerly, `:587-638`)
  and opening snapshots. Then one `AttachLease` per snapshot link, in parallel, each walking the
  snapshot's parent chain with `Stat` and committing one bolt transaction (`:723-735`).
- **Footprint**: structural estimate `3072·R + 512·T + 768·C + payload bytes`
  (`cache_pruning.md:383-400`). Measured import (minimal fixtures, doc `:918-924`): 200 k results =
  85 MB DB, 3.5 s, +0.83 GB peak heap; 1 M results = 426 MB DB, 26 s, +4.4 GB peak heap. Roughly
  4 KB of heap and 0.4 KB of disk per small result, plus payload.
- **Thousands of agent-history results**: structurally trivial (5 k rows ≈ 20 MB, tens of ms). The
  cost is payload and leases:
  - Each `LLM` value holds its **whole** message history (`llm.go:112`). A codec that inlines
    `Messages` makes total payload O(n²) in steps, on disk and in memory (the envelope's JSON stays
    resident until first decode; its size is charged to the structural estimate,
    `self.go:86-97`). Since every ancestor in the chain is in the head's closure (§2), there is no
    way to persist "just the head". A delta payload (parent result ref + appended messages) fits the
    existing reference mechanism but makes decode walk the chain. Whether in-memory `LLM` clones
    share message storage today was not determined.
  - One workspace snapshot per mutating step ⇒ thousands of leases to re-attach at start, each a
    chain walk; chains deepen with history.
  - Retention: the default 60-day keep and the 4 GiB structural cap are the only bounds; durable
    roots need their own unpin/TTL rule or they accumulate (and, if unpruneable, defeat the
    structural pass).
- **On-demand import**: none for local persistence. The only ways rows enter a running cache are
  `MergeValues`/`RestoreValues` (push, any time) and the remote-miss hook (`noteRemoteMiss`,
  `cache.go:7665`; not studied). A merged record's payload is prepared lazily at first use
  (`prepareMergedPayload`, `import.go:1070`).

---

## 9. Existing "find a result by digest/handle without replaying"

- **Recipe-digest fast path**: §0-4. `Server.Load`/`LoadType` on a recipe ID first asks the cache
  for `id.Digest()` + extra digests, session-filtered, and returns the hit without touching inputs;
  only on a miss does it load receiver/args/module and try a structural lookup, then execute
  (`server.go:1672-1765`). The client must still *send* the recipe (the digest is computed from it),
  but nothing is replayed on a hit.
- **Digest postings**: `egraphDigestToClass` / per-result digest postings are rebuilt at import
  from `eq_class_digests` × `result_output_eq_classes` as conservative class-wide postings
  (`import.go:140-164`, `553`; doc `:287-293`), so recipe and content digests of persisted rows are
  findable after restart. `results.indexed` restores "one current entry per recipe"
  (`cache.go:221-224`, `import.go:578`).
- **Handle-form IDs**: `DAG{ engineResult: EngineResultRef{resultID, rootType} }`
  (`dagql/call/callpbv1/call.proto:15-41`). `LoadType` on a handle goes straight to
  `cache.loadResultByResultID` with session-resource checks (`server.go:1595-1617`,
  `cache_persistence_resolver.go:154-194`). Engine-local, and only meaningful while that row exists.
- **Persisted `call_frame_json`**: every row carries its authoritative call
  (`schema.sql:26-31`); `ResultCallByResultID` and `WalkResultCall` read it
  (`resolver.go:208-266`), and `EntryRecipe(number) (digest.Digest, bool)` exists
  (`cache_remote_entries.go:2290`; signature only, body not read). So recipe ⇄ row is recoverable
  in both directions.
- **`result_calls`** (request digest → call, per row) exists but is the Cloud's: "the calls engines
  reported returning an entry other than their own" (`schema.sql:79-88`).
- **A digest-only lookup API with a security rule**: `Query.__bundledDirectory(digest)` →
  `Cache.ImageEntryByContent(digest, typeName)` → `call.NewEngineResultID(number, type)`
  (`core/schema/host.go:209-227`, `dagql/cache_image_content.go:287-317`). Its comment states the
  rule a digest-only resume API would need to respect: "Only the image's entries answer: a content
  digest isn't secret, and the image's entries are already every client's, while another client's
  result is not."
- `LoadReplayable`/`ClassifyRecipe`/`NotReplayable` classify whether a recipe can be replayed at
  all (`dagql/recipe_classification.go:28-71`); e.g. `Host.__gitDir` is marked not replayable
  (`host.go:175`). Handles stay loadable under it.

---

## 10. Feasibility summary

| requirement | status | where |
|---|---|---|
| Persist `Directory`/`File`/`Changeset`/`GitRef`/`Workspace`/`ModuleObject`/`Module`/`Expertise` values | **exists** | §3 |
| Persist an `LLM` value | **small change** (codec + family + visitor; add MCP services as deps) with one design decision (history delta) | §3, §8 |
| Persist an `Agent` | **not applicable** — runtime handle; persist its committed `LLM` | §3 |
| Mark agent-state calls as roots | **small change** (`IsPersistable` on a commit field, or an explicit edge like `MakeResultUnpruneable`) | §2 |
| Guarantee bytes, not just recipe, at commit | **small change** (evaluate before saving); live encode may refuse busy rows | §4 |
| Write persistence at runtime | **exists for the Cloud cache**; **small-to-medium** for the engine (allow `Checkpoint`-style save, tolerate not-ready rows, restrict the walk) | §0-1, §6.1 |
| Survive process crash for a subset, same DB (A) or side DB (B) | **hard-ish**: dagql part is moderate; the reset inversion in `server.go` and startup GC are the hard part | §6.2 |
| Survive process crash via bundle outside `worker/` (C) | **medium**: all mechanisms exist; new writer/reader glue; per-step layer export cost | §6.2 |
| Survive host crash / power loss | **hard** in A/B (bolt `NoSync`, no fsync of snapshot data); **medium** in C (fsync the bundle + blobs, like the archive manager) | §1.2, §6.1-6 |
| Survive a dev-engine rebuild | **exists** when schema version unchanged and stop is graceful; otherwise lost in A/B; C loses only on envelope/payload incompatibility | §7 |
| Hit by committed digest without replay | **exists** | §9 |
| Hit when state depends on secrets | **exists, conditional**: session must re-bind equal handles | §4 |
| Lazy/on-demand import of persisted rows | **missing** for local persistence; exists as merge | §8 |
| Per-root failure tolerance on import | **missing** (any failure wipes all) | §1.2 a, §6.1-4 |
| Per-family payload versioning | **missing** (global version only) | §7 |

### Top 5 risks

1. **Inverting "unclean ⇒ empty worker" (Shapes A/B).** Every reset path, the trash sweeper, and
   the startup lease releases assume a dirty start begins from nothing. Keeping `worker/` after a
   crash means trusting two `NoSync` bolt DBs and unsynced snapshot data, cleaning leftover mounts,
   and running a full containerd GC at startup. This is where a subtle bug silently serves wrong
   bytes rather than losing a cache.
2. **One bad row still destroys everything.** Save: an un-encodable or busy row in any persisted
   closure aborts the transaction and leaves the store dirty (`worker.go:344`); import: any
   violation wipes DB and worker. Adding `LLM` rows (large, new codec, session-flavoured) to that
   closure raises the odds for *all* users unless failure becomes per-root first.
3. **O(n²) history payloads and closure growth.** Persisting an LLM head pins every ancestor LLM
   value and every workspace snapshot of the conversation; naive message inlining multiplies it.
   Without a delta encoding and an unpin/TTL policy this becomes the dominant startup and memory
   cost, and unpruneable pins defeat the structural pass.
4. **Session-conditional hits make "resume = cache hit" brittle.** Secrets must be re-bound with
   identical handles; `BindToSession` values, agent-incarnation references and client-local
   workspace sources never come back; `Workspace` payloads embed dead client IDs. A resume can find
   the row on disk and still miss, or hit a value that names clients that no longer exist.
5. **Global, unversioned payload formats.** Agent state would inherit "any reader change ⇒ bump ⇒
   discard everything" (§7). For a cache that is acceptable; for the only copy of a user's session
   it turns routine engine upgrades into data loss unless replay remains a complete fallback.

---

## 11. Not determined

- Whether an `*LLM` row already ends up in persisted closures today (module functions returning or
  holding LLMs) and breaks graceful saves (§3).
- Vendored containerd's behavior for backend snapshots unknown to its metadata after a crash, and
  bbolt's exact post-kill state with `NoSync` (reasoned, not read) (§1.2 d).
- Which `GitRepository` snapshot links are mutable local backing, and how Git-backed workspace state
  behaves under transfer (§3, §6.2 C).
- Whether `WithExportedValues` keeps or drops rows whose call is session-keyed (the `llm`
  constructor chain) (§6.2 C).
- `engine/clientdb` durability settings (§1.3); `worker/metadata_v2.db` use (§1.1).
- Whether `LLM.Clone` shares message storage between successive values in memory (§8).
- Calendar frequency of schema-version bumps (§7).
- How the remote-miss hook (`noteRemoteMiss`) fetches entries on demand (§8).
