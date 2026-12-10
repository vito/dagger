# dagql retention and the agent conversation closure — code-reading study

Scope: what exists at base `1b3cdb693b00` ("megamerge"). Read-only study; nothing was built or run.
The experiment on top of base (`core/checkpoint_*`, `core/agent_checkpoint*`, `engine/agentcheckpoint/`,
`dagql/cache_materialized_graph*`, `dagql/cache_snapshot_value*`, `dagql/cache_proto_anchor.go`,
`core/llm_checkpoint.go`, `core/llm_journal.go`, `core/rematerialize.go`) is ignored as design; only the
measurements under `handoff/proto-journal/proto-journal/*.md` are used (cited as m1/m2/m3/what-broke).
`handoff/engine-session`, `handoff/memory-evidence`, `handoff/agent-runtime` do not exist in this checkout.

**Line numbers.** HEAD's (this checkout) unless marked `@base` (read with `fileAt` at base). Offsets for
files the experiment touched: `dagql/cache.go` base = HEAD−20 (HEAD 1116..3417), −21 (≥3418), same below 1039.
`core/llm.go` base = HEAD−4 (150..1169), −22 (≥1400). `core/mcp.go` base = HEAD−4 (≥590), −8 (≥2200).
`engine/server/session.go` base = HEAD−2 (436..1427), −61 (≥3990). `internal/cmd/dagger/session_agent.go`
base = HEAD−26 (≈740..1339), −53 (≥1520). `core/schema/agent.go` base = HEAD−3. `dagql/idtui/frontend_pretty.go`
base = HEAD−45 (≥7610). `core/agent_control.go` same below 244. Unchanged from base: `internal-docs/**`, `hack/designs/**`,
`dagql/result_call_frame.go`, `dagql/cache_egraph.go`, `dagql/cache_current_entry.go`, `dagql/cache_stored_prune.go`,
`dagql/cache_hold_entry.go`, `dagql/server.go`, `dagql/telemetry.go`, `core/changeset*.go`, `core/workspace.go`,
`core/object_state.go`, `core/llm_object_tools.go`, `core/directory.go`, `core/schema/workspace*.go` (except
`workspace_checkpoint.go`), `core/dag_call_telemetry.go`, `engine/server/archive_continuation.go`.

---

## Q1. What keeps a result alive

Liveness is one atomic counter, `sharedResult.incomingOwnershipCount` (`dagql/cache.go:3726-3734`). At 0 the
entry is collected by `collectUnownedResultsLocked` (`cache.go:2269-2326`): `removeResultFromEgraphLocked`
(`cache_egraph.go:2275-2337`: un-index recipe, terms, digests, classes; **`res.dropResultCall()` at 2301 nils the
frame**; `deleteResultLocked`), queue `onRelease` (snapshot leases, `cache.go:2391-2427`), then decrement every
dep and cascade (2296-2318). It is refcounting with cascade, not tracing (`internal-docs/cache_pruning.md:70-87`).

Edge kinds, when added, when dropped:

| edge | added | dropped |
|---|---|---|
| **session** `sessionResultIDsBySession[sess][id]` (`cache.go:3231`) | `acquireSessionResultLocked` (912-940), once per (session,result): every miss (`wait` 8158), every hit (`lookupCacheForRequest`, `cache_egraph.go:1318`; "Bind session ownership before returning", `internal-docs/egraph.md:332`), every handle load (`cache_persistence_resolver.go:141`), every attached dependency child (`attachResult` 4796, 4860), DoNotCache returning an attached value (7551) | **only** `cleanupReleasedSession` (1900-1964) via `ReleaseSession` (1791). No per-result, per-client or per-call release exists. The map has no client attribution. |
| **persisted** `persistedEdgesByResult` (3218) | `upsertPersistedEdgeLocked` (2030-2068) for `IsPersistable` fields at handoff release / persistable hit; `MakeResultUnpruneable` (2108) | only prune: `removePrunedEdge` (2143-2187); or a failed in-place replacement (8751, 8853) |
| **dependency, structural** | every `ResultID` ref in the stored `ResultCall` frame — receiver, module, args, implicit inputs — walked in `initCompletedResult` (8414-8540), added 8781-8794 | parent collected (2305-2318); in-place value replacement of an expired, unused entry (`cache_current_entry.go:128-203`, deps released 252-264); rollback (8224-8250); Cloud-only `dropValueLocked` (`cache_stored_prune.go:89-113`) |
| **dependency, explicit** | `attachDependencyResults` (8942-9036) → `HasDependencyResults.AttachDependencyResults` → `addExplicitDependencies(…, "attached_dependency_result")`; ad hoc `AddExplicitDependency` (4892-5013) | same as structural: never while the parent lives |
| **other units** | publication handoff hold (8294/8678/8808 → `releaseOngoingCallHandoff` 8194); `HoldEntry` (`cache_hold_entry.go:26-61`); `retainOwned/releaseOwned` (2202-2234); part tasks/demands/offers/captures/usage (`cache_part_*.go`, `cache_offer*.go`, `cache_value_capture.go`, `cache_usage.go`); other caches' holdings (Cloud) | each by its own release; all transient except holdings |

Equivalence (terms, eq-classes, digest postings) is not retention (`cache_pruning.md:47-68`).

**Why a completed result keeps its inputs.** No single reason; five mechanisms lean on the edges:
1. *Identity/recipe.* A frame names its receiver/args by `ResultCallRef{ResultID, shared}`
   (`result_call_frame.go:64-71`; receiver built at `cache.go:5284`, ID args at `call_request_input.go:62`,
   `server.go:1954`). `RecipeID`, `RecipeCalls`, `callPB` and a *first* recipe-digest derivation resolve refs through
   `ref.shared.loadResultCall()` then `cache.resultCallByResultID` (`result_call_frame.go:1862-1899`, 1414-1425,
   906-924). Once a referent is collected its frame is nil, so these fail with `missing result call frame for
   shared result N` (same file, 1882-1884). Only the digest memoized on the *same frame object* survives
   (`recipeDigestOnce`, 926-937); `cloneWith` does not copy the memo (302-342).
2. *Lazy evaluation.* An unevaluated `Directory/File/Container` needs its parents (`internal-docs/lazy_evaluation.md:312-323`);
   the lazy op's `AttachDependencies` edges (e.g. `DirectoryWithPatchFileLazy`, `core/directory.go:1242-1254`) are
   **not removed when evaluation completes** even though `Lazy` is cleared.
3. *Persistence closure.* A row must own what its persisted frame names ("walk the request frame so the row owns
   the receiver, module and arguments its persisted frame names", `cache.go:8420-8424`); shutdown saves "complete,
   clean result dependency closures reachable from persisted edges" (`internal-docs/cache_persistence.md:249-265`).
4. *Session-resource gating.* `requiredSessionResources` is recomputed one level deep from each dep's stored set
   (`cache.go:970-1008`); removing an edge and recomputing would silently drop inherited secret/socket requirements.
5. *Snapshot lease borrowing.* A snapshot that a dependency already holds gets no lease of its own
   (`syncResultSnapshotLeasesLocked`, `cache.go:2451-2459`, `snapshotsHeldByDependencies` 2543-2557). Dropping that
   dep without re-syncing leaves the snapshot unleased.
   (6, minor: install-span attribution walks `depParents`, `cache.go:1521-1563`.)

**Existing "does not need its inputs / has no value" notions at base.** None for an engine's computed values. Closest:
- imported row: `persistedEnvelope != nil && !hasValue`, decoded on first hit (`ensurePersistedHitValueLoaded`,
  `cache_persistence_import.go:1049`; `internal-docs/egraph.md:643-669`) — keeps row, frame and deps;
- Cloud-only "entry known only through holdings": `dropValueLocked` removes value **and dep edges**, keeps number
  and e-graph identity (`cache_stored_prune.go:84-113`) — the one place base code detaches deps from a live entry;
- in-place replacement keeping number/retention edge (`cache_current_entry.go:105-203`);
- digest-only reference precedents: `knowRecipeDigest` (943-951), blob-backed `held.body.recipe` "the one thing a
  reference reads from it" (1396-1405), carried `ContentPreferred` (232-245);
- content identity: `WithContentDigest` (`internal-docs/cachebasics.md:268-274`); in-engine Workspaces get their
  content identity as content digest (`core/schema/workspace_identity.go:84-116`).
The words "materialized/detached/held" in base dagql mean other things (detached = not yet attached, cachebasics
183-205; held = Cloud holdings / `HoldEntry`).

**Missing.** (a) an API to drop a dep edge from a live engine entry; (b) a frame ref form that carries identity
without owning a result; (c) any release point below the session.

---

## Q2. What a committed `LLM` result depends on

Value: `core/llm.go:106-156` — `Messages []*LLMMessage`, `Expertise`, `mcp *MCP` (workspace, `boundTools`,
`skillDirs`, `mcpServers`; `core/mcp.go:177-242`). Every `with*` does `llm.Clone()` (`llm.go:1253-1270`), which
`slices.Clone`s `Messages`, `Expertise`, and clones the MCP (`mcp.go:279-293`).

Explicit deps — `LLM.AttachDependencyResults` (`llm.go:1283-1366`): each `Expertise` entry; `mcp.workspace`
(current only); per bound tool: the class `Module` and the loaded `object` (lazy bindings contribute none); each
skill `Directory`. Not declared: `mcpServers[*].Service` (what-broke flags this; base `MCPServerConfig` holds an
`ObjectResult[*Service]`, `mcp.go:245-251`, retained only through the recorded `withMcpServer` frame arg).

Structural deps (from the frame): receiver = previous LLM node; args: `withWorkspace(workspace: ID)` → that
Workspace result (`stateDeltaSelectors`, `llm.go:2241-2254`, handle-form ID so a `ResultID` ref);
`withTools(object: ID, …)` → that tool-state version (2255-2278; `LazyRef` at `core/schema/llm.go:253-271@base`
only changes recipe *loading*, `dagql/server.go:1905-1919`, not live frames); `withSkills`, `withMcpServer`,
`__withExpertise` likewise. `withResponse/withToolResult/withPrompt` args are scalar literals held in the frame.

No LLM field is `IsPersistable` (`core/schema/llm.go:21-388@base`) and `LLM`/`Agent`/`MCP` have no persisted codec
(no `EncodePersistedObject`), so LLM nodes are retained only by session edges and by later nodes' receiver refs.

One step (`llm.go:1864-2044`): `Select(inst, withResponse)` (1977) → tools run on a transient MCP clone →
`Select(base, withToolResult×calls, [withWorkspace], [withTools×rebinds])` (2003-2029). The agent loop adds one
`withPrompt` per mailbox message (`core/agent.go:1898-1899@base`) and commits `rt.last = next`
(`commitLast`, `agent.go:1421-1431@base`). m1 counted 4 LLM results per step for its workload.

```
 session S ──owns──▶ every node below (one session edge each), plus all tool exhaust
 rt.seed, rt.last (Go pointers in AgentRuntime, core/agent.go:1277,1289@base; no cache ownership of their own)

 llm(model) ◀─recv─ …compose… ◀─ withPrompt ◀─ withResponse ◀─ withToolResult ◀─ withWorkspace ◀─ withTools ◀─ … ◀─ LEAF = rt.last
                                                                                  │arg            │arg
                                                                                  ▼               ▼
        base ws ◀─recv─ ws_1 ◀─recv─ ws_2 … ◀─recv─ ws_k        obj_root ◀─ __withField… = state_j (one chain per version)
 LEAF ─explicit─▶ ws_K (current), state_M (current), tool class Module(s), skill dirs, expertise
```

- *Needed to use the value:* the explicit set (current workspace, current tool objects + their modules, skills,
  expertise) and the leaf's own `Messages`/model/owner fields. `MCP.Tools`, dispatch, `step`, `messages`,
  `transcript`, `workspace`, `tokenUsage` read only `llm`/`llm.mcp` state.
- *Derivation only:* the receiver chain and every superseded `withWorkspace`/`withTools` argument. They exist to
  make the frame's recipe derivable (Q1.1). The leaf never reads its receiver's value.

**Memory per node.** `Messages` is cloned per node as a slice of shared pointers: message bodies are O(N) total, but
slice words are O(N²): with ~4 nodes and ~2 messages per step, Σ len ≈ 4N² words ≈ 32·N² bytes (before `append`
growth slack). N=600 → ≈11.5 MB (m2: "≈ 26 MB for 2405 LLM values incl. their cloned message slices");
N=6,000 → ≈1.15 GB; N=20,000 → ≈12.8 GB. Each node also holds a `sharedResult`, a cloned frame
(`initCompletedResult` 8316/8325 → `ResultCall.cloneWith`) carrying its argument literals (the message text
again, as `StringValue`), one term, one eq-class and digest postings (`cache_pruning.md:380-400` calibrates
3072 B/result + 512/term + 768/class). So: conversation content O(N), per-node bookkeeping O(N), message slices O(N²).

---

## Q3. The Workspace chain

Tool edit → `MCP.applyStateReturn` (`core/mcp.go:919-945`) → `applyChangeset` (1652-1690):
- empty changeset: dropped (1663), nothing retained;
- in-engine workspace: `applyChangesetPatch` (1826-1873) renders the changeset as a patch against the workspace's
  own root (`RenderPatchOnto`, `core/changeset_onto.go:266-297`) and records only the patch: `ApplyPatchOnto`
  (159-246) = `ws.withoutFiles?` → `Query.blob(contents: patch)` (`EmbedPatch` 131-147, ≤16 MiB, no binary:
  `EmbeddedPatchMaxBytes` 85, `CheckEmbeddablePatch` 97-105) → `ws.withPatchFile(patch: blob)` →
  `withoutDirectory*` → `withDirectory*`. Then it forces the new root (`cache.Evaluate`, 1848-1864). "the
  changeset's producer is never replayed" (155-156);
- not embeddable (binary or >16 MiB) or host-backed: raw fallback `changesetAt` + `overlayChangeset` =
  `ws.withChanges(changes: ChangesetID)` (1682-1689, 1781-1799).

What `ws_K` holds after K embedded edits (`core/schema/workspace.go` `withPatchFile` 2576-2681 →
`overlayEditWithHost` 3703-3729 → `overlayWorkspaceWithMutation` 3612-3656):

```
 explicit (Workspace.AttachDependencyResults, core/workspace.go:1006-1130):
   source = Overlay{ Base: original source (GitRef [+ Sparse.Root] | Directory)   ← NewWorkspaceSourceOverlay unwraps a nested overlay (260-278)
                     Changes: Changeset_K{ Before: base root, After: root_K } }      ← Before stays the ORIGINAL base (3624-3625)
   mounts (if any)
 structural (frames):
   ws_K ─recv▶ ws_{K-1} ─recv▶ … ▶ base ws           ws_K ─arg▶ blob_K (File; patch bytes)
   root_K = root_{K-1}.withPatchFile(blob_K): ─recv▶ root_{K-1}, ─arg▶ blob_K, + lazy Parent/Patch edges (directory.go:1242-1254)
   Changeset_K = root_K.changes(from: base root): ─recv▶ root_K, ─arg▶ base root; explicit Before/After (changeset.go:768-806)
```

So the *value* of `ws_K` is state-sized (base + one Changeset), but its closure is O(K): K Workspaces, K roots,
K Changesets, K blobs, plus `withoutFiles/withDirectory` intermediates. m1: Ws 601, Cs 600, Dir 602 for 600 edits.

Snapshots. `applyPatchFileResult` (`core/directory.go:2113-2145`) builds `root_k`'s snapshot with
`SnapshotManager().New(ctx, parentRef, …)` + `Commit`: a new layer on `root_{k-1}`'s snapshot. "A snapshot's owner
lease retains its whole parent chain" (`cache_pruning.md:647-660`), so the newest root alone keeps every layer on
disk. Collecting the old root *results* would free their memory and leases, not the layers; what is charged moves
to the surviving result (656-659). Old results are therefore not needed for the newest snapshot to stay valid —
provided the borrowed-lease rule (Q1.5) is re-synced. Disk is O(K) layers either way; not determined: whether the
snapshotter ever squashes such chains.

Patch bytes are held in memory at least twice per edit: as the `Query.blob` frame's `BytesValue` (copied by every
`cloneWith`, `result_call_frame.go:168`) and as the blob File's operation payload ("the operation stays as the
value's recipe after evaluation, so its contents stay too", `cache_pruning.md:404-416`). Up to 16 MiB each, O(K).

Raw (binary/large) changeset: the `withChanges` frame arg is the tool's own Changeset result, so its `Before`/`After`
directories **and their producers** (the tool's container/exec chain, through receiver/lazy-parent edges) stay
retained, and a cold restore replays that producer ("replays a producer that is not hermetic", `mcp.go:1820-1825`).
Host-backed workspaces always take this shape, with a sparse delta root (`workspace.go:3731-3783`).

---

## Q4. Tool objects after M `__withField` transitions

Same-type tool return → `routeObjectMethodResult` (`core/llm_object_tools.go:1476-1491`) → `fieldwiseState`
(1528-1543) → `WithModuleObjectFields` (`core/object_state.go:343-395`). The chain is **rebuilt from the state
root**, not appended: `stateRoot` (410-438) peels `__withField`/`__rebindState` frames off `prev.RecipeID()` and
`srv.Load`s the root; then one `__withField(name, value)` per field that differs *from the root* (365-393). So
`state_M`'s receiver chain is `root ◀ __withField ×(≤F)`, F = number of fields differing from the root — not M·F —
and old state versions are not its ancestors. (`stateRoot` needs `prev`'s full recipe: another consumer of Q1.1.)

A `ModuleObject` retains (`core/object.go:683-779`): its `Module` ("a module owns only its source, typedefs,
runtime, and dependency modules" 703-708 — the ~100-results-per-module closure, shared while the revision is
fixed), object-valued `Fields`, `CollectionBase`, `ArtifactView`; structurally its receiver and the `StateValue`
node IDs in its args. `Fields` is `maps.Clone`d per setter (object_state.go:314), O(F) per node.

Two retention facts specific to tool state:
- `__withField` is `IsPersistable: true` (object_state.go:290): every setter result gets a persisted edge. It
  outlives the session and is cut only by prune; while the session lives it is inside the "active closure" and
  not a prune candidate (`cache_pruning.md:517-535`).
- Old versions are kept by the **LLM** chain, not by the object chain: each recorded `withTools(object: handle)`
  frame arg pins that version (Q2). So M transitions leave M·(≤F) setter results reachable from the leaf.
Agent references inside tool state are seed-free (`Query.__agentReference(handle:)`, `core/agent.go:84-98@base`),
so they do not pull another conversation's chain in; an `LLM`/`Agent` *value* stored in a field would (what-broke).

---

## Q5. Session-keyed side tables (freed only at session end)

dagql `Cache`, all deleted together at `cleanupReleasedSession` (`cache.go:1950-1961`):

| table | purpose | growth driver | mid-session trim? | pprof |
|---|---|---|---|---|
| `sessionResultIDsBySession` (3231) | session ownership roots | distinct results touched | only with scoped release (Q6); no client attribution | — |
| `sessionResultInstallSpans` (3246; `sessionResultInstalls` 1430-1479: first / few(8) / `many` map by span) | lazy-failure and service-failure attribution: resume spans cause-link install spans (`otelprof_lazy.go:147-179`), `core/services.go:723` | **(result, installing span) pairs**: recorded on every hit (7662), every publish (8161), DoNotCache returns (7554) and for owned deps (9031-9033). A result every call returns grows a map entry per span, forever | entries only matter while the result or a dependent can still be lazily resumed or is a service; cap/expire is plausible but changes attribution | **`sessionResultInstalls.record` (2 GiB flat)** |
| `sessionLazySpansBySession` + `Provisional` (3233-3237) | producer span for lazy resume | results | drop when result's lazy state completes or result is released | — |
| `sessionLazyAnchors` (3249) | one anchor per lazily evaluated result | lazy results | with the result | — |
| `sessionArbitraryCallKeysBySession` (3232) | arbitrary cache ownership | distinct keys | with scoped release | — |
| `partReads.sessions` (`cache_part_reads.go:48-61`) | once-per-session part read reports | (result, part) read | — | — |
| `sessionResourcesBySession`, `sessionHandlesBySession`, `sessionVolatileVarsBySession` (3250-3252) | secrets/sockets bindings | handles × binding clients | no: results require them | — |
| per published result: `sharedResult` + cloned frame + term + class + postings | the cache itself | every miss in the session, incl. all tool exhaust | scoped release / prune | **`initCompletedResult` (6 GiB cum.)**, **`ResultCall.cloneWith`** |
| `sessionLifecycles` (3067-3070) | tombstone, engine lifetime | sessions | no (tiny) | — |

`engine/server` `daggerSession`:

| table | purpose | growth | trim? | pprof |
|---|---|---|---|---|
| `clientRecords` (`session.go:128`, type 345-427) | identity, ancestry, telemetry route, closed-ID tombstone | one per nested SDK invocation ("A long-running session creates a fresh engine client for every nested SDK invocation", `hack/designs/client-lifecycle.md:106-108`) | "Record collection was not implemented. Records … remain session-long" (96-102); needs a design for ID non-reuse | the 47,502 records |
| `clientRuntimes` (129, type 433-558) | dagql server, schema, metrics | live clients | **already reclaimed at quiescence** (client-lifecycle.md:80-89) | — |
| `seenKeys sync.Map` (225, 1019-1026) | span dedupe per call digest (`dagql/telemetry.go:55-71`) | distinct call digests | dropping an entry re-emits a span on replay; safe but visible | — |
| `callPayloadTargets[digest][target]` (232-233, 4718-4728) | per-target delivery state of each call frame | distinct digests × route targets | dropping = payload redelivered once | — |
| `callPayloadCovered[digest][target]` (239, `CoverCallPayloadClosures` 4668-4689) | "closure already claimed" marks so walks stop early | every digest of every walked closure × targets; already wiped wholesale on any failed write (4899) | safe to clear (walks re-claim) but each clear makes the next walk O(history) | **`CoverCallPayloadClosures`** |
| `callPayloadLost/Repaired` (253-259) | repair bookkeeping | failures | self-clearing | — |
| `workloadUses.seen` (`engine/telemetry/workload_uses.go:17-25`) | once per (result, span) workload record | (result, span) pairs | same shape as install spans | not in the given leaders |
| `schemaBuilderMemo` (94) | schemas per module set | module sets | cleared at teardown (1483) | — |
| `agents` (`core.AgentRuntimes`, `agent.go:367-388@base`) | runtime entries; tombstones stay "for the rest of the session" (1251-1253@base); `messages` "records are never deleted" (1298-1307@base) | agents spawned, messages sent | needs await-idempotence redesign | — |
| `mcpSessions` (`core/mcpclient.go:28-100`) | live MCP sessions per (client, service) | forgets on service stop | already bounded | — |
| `services.exited` (`core/services.go:51-56`) | exited tombstones, capped at 100 (41-42) | bounded | — | — |
| telemetry providers/queues, `lockFiles`, `approvals`, `promptAnswers` | per session | small or bounded | — | — |

Could not determine from code alone: which result population drives 6 GiB in `initCompletedResult` (count vs
payload vs frame size), and the per-entry byte cost of `sessionResultInstalls.many`.
m2 gives the ratio for its workload: 31.9k results live in the building session vs 4,812 in the leaf closure.

---

## Q6. In-session "release everything not reachable from these roots" vs rotating the session

**What exists to reuse.** `cleanupReleasedSession` (1900-1964) is exactly "for each session edge: decrement, then
`collectUnownedResultsLocked`, run `onRelease`, delete side-table rows"; it only needs to run over a subset without
tombstoning the session. A reachability pass exists for prune (`pruneActiveClosure`, `cache_prune.go:826-890`,
over a `pruneSnapshot` built under the lock, 533). Claims take `egraphMu` for reading and nest `sessionMu`
(906-918), so a sweep holding `egraphMu` for writing is atomic against new claims.

**What it requires that is missing.**
1. A root set the engine can trust: every `AgentRuntime`'s `last`, `seed`, `self` (Go pointers only today), running
   services and MCP server services, in-flight calls' inputs, and **every handle-form ID any client still holds**.
   Clients receive handle IDs (`Result.ID()` = `NewEngineResultID`, `cache.go:5089-5101`): the CLI keeps e.g. the
   `__beginEdit` snapshot (`session_agent_edit.go:156-167`), save baselines and SDK refs. The engine cannot see them.
2. A quiescence predicate. Session operation counts (`beginSessionOperation`, 353; used by `GetOrInitCall` 7322)
   are not enough: `AgentRuntime.loop` calls `inst.Self().Step` directly (`agent.go:2218@base`), so between two
   inner `Select`s a step holds results (a tool's Changeset) with zero operations open. The usable boundary is the
   one `BeginConversationEdit` already waits for — `!composing && !stepping && !draining` (2380@base) with the
   `rt.edit` barrier (2333-2411@base) — taken on every agent, plus no in-flight client queries
   (`dagqlInFlight`, `session.go:270-273`) and no live nested client runtimes.
3. Side-table purge for the dropped IDs (install spans, lazy spans, anchors), else Q5 keeps growing.
4. State-sized roots (Q7). Without them the sweep frees only tool exhaust: the leaf's closure is O(history).

**What breaks if a wrongly-unrooted result is collected.**
- Handle IDs dangle: `resolve result N: missing shared result` (`cache_persistence_resolver.go:97,114`).
- Code holding the Go value: `attachResult` on it fails `track session result N: result is not registered`
  (`cache.go:923`, called an invariant violation at 4785-4797); `AddExplicitDependency` fails "was already
  collected" (4934-4940); its snapshot leases were removed by `onRelease`, so a later read can hit a GC'd snapshot.
- Frames that reference it lose recipe derivation (Q1.1): `RecipeID`, `stateRoot`, telemetry closure walks
  (`recordCallPayloads` logs "failed to rebuild recipe for call payloads" at debug and gives up,
  `core/dag_call_telemetry.go:184-192`; frames already marked covered are skipped, so delivered history is intact).
- Lazy results outside the roots are simply gone; anything that later needs them re-evaluates by recipe.
- TUI rewind/branch still works (recipe IDs from payloads, Q8) but pays replay.
- Persisted edges are untouched: function-call exhaust (module functions default to persistable,
  `core/typedef.go:324-338`) and `__withField` results stay until a prune; they do leave the active closure, so the
  structural prune (`PruneMetadataEstimate`, 4 GiB/3 GiB defaults, `cache_pruning.md:378-466`) can then cut them.
- E-graph knowledge about collected results is forgotten (terms with no surviving result are deleted,
  `cache_egraph.go:2305-2335`); later equal calls recompute.

**Rotation (existing park/rejoin).** `agent_park.go@base`: after 15 min idle (40) and only if every agent is
IDLE/FAILED, nothing queued, no running service, no tunnels and **no unsaved workspace changes** (269-357), the CLI
disconnects (262); on next input it connects a new session and `rejoinEngine` (436-512) rebuilds each agent's
conversation ID from call payloads (`EncodedIDForCallDigest`, 445) and restores it (`executeRestoreGraph`);
`continueArchiveStore` lets the new session append to the trace's store (`archive_continuation.go:91-120`).

| | scoped in-session release | rotation as built |
|---|---|---|
| dagql session edges on exhaust | yes | yes (all) |
| dagql side tables (Q5 top) | only if purged per ID | all |
| server tables: `clientRecords`, `seenKeys`, `callPayload*`, `workloadUses`, agent tombstones/messages | **no** | **all** |
| persisted exhaust | prunable afterwards | prunable afterwards |
| the committed chain itself | kept unless roots are state-sized | **re-created**: recipe replay "re-creates 2405 LLM results + the eager workspace chain (601 Workspace, 600 Changeset, 601 Directory)", 1.85–2.19 s for 600 steps, 1.12 MB recipe (m3) |
| runtime state: mailboxes, subscriptions, services, MCP stdio sessions, secret/socket approvals | kept | lost or rebuilt; restored bindings load host-less and re-ask for secrets (`llm_object_tools.go:240-270`) |
| applicability | at a step-boundary barrier, agents may have open turns | only fully idle and saved; a busy team never parks |
| failure mode | dangling handle → hard error in a live session | replay of a non-hermetic leaf mints a different value (`agent.go:50-57@base`) |

Neither bounds memory by itself: both leave (or rebuild) an O(history) closure per agent.
A third form exists mechanically at base: a *second* session can claim a live result by handle
(`sharedResultByResultID` adds the session edge, `cache_persistence_resolver.go:110-151`; m3 "leaf by handle in B:
20 ms, 0 new results"), then the first session ends. It fails if the value requires session resources the new
session has not bound (132-135), e.g. agent references (`agent.go:143-147@base`) or secrets.

---

## Q7. Giving a committed step a state-sized closure

Common ground: the leaf's value is already self-contained (Q2). What ties it to history is (1) the receiver/arg
refs in frames and the dep edges mirrored from them, (2) each ancestor's own session edge.
So any option needs "cut provenance edges" **and** "drop the ancestors' session edges" (Q6 or rotation).

**(i) The committed result drops its edge to its receiver, keeping messages as its own data.**
- Feasible for `LLM` specifically, because none of Q1's reasons 2–5 apply strongly: not lazy, not persisted (no
  codec), owns no snapshots. Reason 4 applies: freeze `requiredSessionResources` instead of recomputing.
- Needs a frame ref that carries identity without a result. Precedents: `knowRecipeDigest`, `body.recipe`,
  carried `ContentPreferred` (Q1). Smallest shape: at commit, replace the leaf's frame by one whose receiver (and
  superseded `withWorkspace`/`withTools` args, which sit on ancestors anyway) is a digest-carrying, non-owning ref;
  remove the dep edge the way `dropValueLocked`/`replaceResultValueInPlaceLocked` already do; keep the memoized
  recipe digest. Trigger point: `commitLast` (`agent.go:1421@base`).
- Digest: unchanged (same recipe; `rt.last.RecipeDigest` at `agent_control.go:189` keeps working from the memo),
  so `LLMCallDigestAttr` values and prefix digests in the trace stay meaningful. Cache equivalence: the leaf stays
  indexed by its recipe digest and term; the receiver's class stays alive as the leaf term's input while the
  receiver's own term and result go, so a rewind to a prefix misses and replays (Q8).
- Breaks unless handled: engine-side `RecipeID`/`RecipeCalls` of the leaf (telemetry closure walk for the next
  call stops at covered digests, so normally fine; after any `callPayloadCovered` wipe at `session.go:4899` it would
  need the ancestors' frames and fail to re-deliver); `frame.clone()` users that re-derive the digest; anything
  that loads the leaf's recipe inside the engine. I could not enumerate every consumer of an LLM receiver frame.
- Not enough alone: m1 shows state-only-by-handle still holds 2,408 results at 600 steps, because `ws_K`, `root_K`
  and containers have their own O(history) chains. The same cut is needed for `Workspace` (value = base +
  Changeset), evaluated `Directory` (owns its snapshot), `Changeset`, `ModuleObject`. For those, reasons 2, 3 and 5
  are real: lazy parents, persisted/transferred rows whose frames name owned rows, borrowed leases.
  m1's re-materialized variant reached 6 results — an existence proof, from an untrusted prototype.

**(ii) The runtime periodically re-seeds from a flattened value.**
- Base had this and deleted it. `hack/designs/trace-native-agent-resume.md`: "The approved scope cut (`66d6b58`)
  removes `PortableRecipe`, `recipeSelectors`, agent capture jobs/leases, dependency preflights, and
  agent-specific whole-recipe payload re-emission. The runtime associates its actual committed LLM call-frame leaf
  via `RecipeDigest` with each lifecycle revision." (43-46); "Use the actual committed call-frame leaf, without LLM
  recipe flattening or a replacement capture subsystem." (226-227); "The now-deleted `PortableRecipe` pruned
  superseded bindings but could not make an unsafe surviving dependency portable." (349-350); "No
  `PortableRecipe`, `recipeSelectors`, or replacement whole-conversation serialization is evaluated at commit
  time. … Superseded dependencies remain in the original recipe." (625-628); "General pruning, laziness,
  compaction, and reconstruction-cost measurement remain separate follow-ups; they must not reintroduce a second
  session format." (632-633); "whether general pruning or compaction is worth its measured cost. Flattening is
  removed." (964-965). So: removed to have one authority (the committed leaf + ordinary frame telemetry), to stop
  whole-conversation work at commit time, and because flattening did not deliver the portability it was for.
  It was not removed for a memory reason, and the doc leaves pruning/compaction open.
- For memory it works only with a flat value whose frame has no receiver and whose state args are themselves
  flat; history then travels as an argument. Digest **changes** at each flatten: old prefix digests remain valid
  recipes in the trace (rewind replays the old chain), but the conversation's identity is no longer one chain,
  and each flatten writes an O(N) payload into telemetry (m3: 341 KB JSON for 1,202 messages; `EmbedPatch`'s
  comment on OTLP frame limits, `changeset_onto.go:123-130`). Periodic flatten is O(N²/period) bytes on disk.
  It is "a second session format" in the doc's sense. Compaction (Q9) is the existing, user-visible flatten of
  messages only, and it keeps the receiver.

**(iii) Keep edges; evict old results and re-import on demand.**
- No substrate on an engine: "no steady-state persistence writes happen" (`cache_persistence.md:101-111`), the
  store is graceful-shutdown only (762-764), `Cache.Checkpoint` is blob-backed/Cloud only
  (`cache_persistence_worker.go:17-37`), only closures of persisted roots are saved, and `LLM`/`Agent` have no codec.
- An "evicted" row would still be a `sharedResult` + frame + deps + term + class — exactly the per-result
  bookkeeping the pprof leaders point at. Dropping only `self` would remove the O(N²) slices and little else.
  Real paging of rows needs the Cloud-style machinery (entries without values, first-use preparation,
  `cache_stored_prune.go`, `cache_merge_first_use.go`) pointed at a local store: large.
- Digest and equivalence unchanged. Feasibility: lowest of the three.

**Smallest plausible change, as I read it:** (i) for `LLM` at `commitLast` (digest-carrying receiver ref + dep-edge
removal + frozen requirements), plus a chunked/persistent `Messages` to remove the O(N²) term, plus a release
point for the ancestors. Then decide per type whether Workspace/Directory/ModuleObject get the same cut or a
cheaper periodic re-root (e.g. at a save/commit boundary, where the workspace base is content-addressed anyway).

---

## Q8. Rewind / branch / edit today

- Publication: `step` stamps prompt/response display spans with the recipe digest of the `withPrompt` /
  `withResponse` call (`llm.go:1918-1927`, `stampResponseDigest` 2333-2345; `LLMCallDigestAttr`,
  `engine/telemetryattrs/attrs.go:283-289`). Every call's frame reaches the client as a span attribute or a payload
  log, with its closure (`core/dag_call_telemetry.go:18-52`), on a protected, retried lane.
- TUI: `branchTargetFor` (`dagql/idtui/frontend_pretty.go:8558-8573`) → `encodedIDForCallDigest(fe.db, digest)`
  rebuilds a **recipe-form** `call.ID` from payloads in the client DB (`EncodedIDForCallDigest` 8914-8926; missing
  payloads are fetched, 8592-8600) → `shell.EditFromID` / `BranchFromID` → `sessionAgent.Rewind` / `Branch`
  (`session_agent.go:754-763`, 853-873) → after `settleTurn` (792-834) `rt.Reseed`.
- Engine: `Agent.reseed(conversation: LLMID)` (`core/schema/agent.go:581-604`) → `args.Conversation.Load` →
  `Server.LoadType` (`dagql/server.go:1562-1627`): a handle goes to `loadResultByResultID`; a recipe goes to
  `loadRecipeVertex` (1672-1766): `lookupCacheForDigests(id.Digest())`, else load receiver, module and non-`LazyRef`
  args recursively, `lookupCallRequest`, else `Select` (re-run the resolver). Then `AgentRuntime.Reseed` commits it.
- Boundary edits (model, effort, compaction): `editAtBoundary` (`session_agent_edit.go:124-191`) →
  `Agent.__beginEdit(token)` returns `rt.last` as `{id}` — a **handle** (`agent.go:2329-2411@base`) → the client
  builds a chain on it → `__commitEdit(token, conversation)` loads it and `CommitConversationEdit` commits
  (2416-2452@base, revision-checked).

What an earlier step k needs from the engine: **only the recipe**, which the client holds. The cached result is an
optimization. `__beginEdit` is the exception: it needs the *current* leaf alive by handle for the edit's duration.

Cost of re-evaluating step k:
- warm (chain still cached): one digest lookup; m3 "Leaf variant: 40 ms, all hits".
- released: replay from the first missing ancestor. `withPrompt/withResponse/withToolResult` are pure appends (each
  a clone: O(k²) pointer copies for k nodes); each `withWorkspace` arg load rebuilds that workspace's recipe —
  Workspace/Changeset/Directory shells and patch blobs, patches not re-applied until a directory is evaluated;
  `withTools` objects are not loaded (`LazyRef`) until first dispatch, when `stateRoot`'s root constructor and the
  setter chain run (setters may hit persisted edges). m3: 1.85–2.19 s and ~4,200 results re-created for 600 steps,
  ≈3.3 ms/step, "plus whatever the lazily bound tool chains cost on first use" (not measured). Raw `withChanges`
  steps replay the tool's producer. Replay also re-adds the whole chain to the session's ownership (Q6).

---

## Q9. Compaction

Confirmed. `compactLLM` (`internal/cmd/dagger/session_agent.go:1602-1622`, same at base): the summary comes from
`llm.WithoutSystemPrompts().WithSystemPrompt(…).WithPrompt(compactPrompt).Loop().LastReply`; the result is
`llm.WithoutMessageHistory().WithPrompt("This session is being continued from a previous conversation…" + summary)`,
i.e. the recipe `<prior leaf>.withoutMessageHistory.withPrompt(…)`. `CompactInPlace` commits it through
`editAtBoundary` (839-841).

What it retains: the new node's receiver is the prior leaf, so the entire prior chain and all past
workspace/tool versions stay in its closure. Only the new node's `Messages` shrinks (`WithoutMessageHistory`,
`llm.go:1570-1576`, keeps system prompts; `Clone` carries workspace, tools, skills). The summarization loop's own
nodes (`…withoutSystemPrompts.withSystemPrompt.withPrompt.loop`) hang off the prior leaf as a side branch owned by
the session. Compaction bounds the context window and resets the O(N²) slice growth; it frees no engine memory.
It is, though, the one place where the receiver is semantically dead (nothing of its messages survives), which
makes it the natural first site for a Q7(i) cut.

---

## Feasibility summary — three ways to bound engine memory for a long session

**A. Seal committed values, then sweep the session at a step boundary.**
Make each committed value's closure state-sized (Q7 i), then release every session-owned result not reachable
from the roots (Q6).
- Touches: `dagql` — non-owning digest ref in frames, dep-edge removal on a live entry (precedent
  `cache_stored_prune.go:89-113`), a subset variant of `cleanupReleasedSession`, per-ID purge of the lazy/install
  tables; `core/agent.go` `commitLast` and the edit barrier as the quiescence point; `core/llm.go` `Messages`
  representation; later `Workspace`/`Directory`/`ModuleObject` sealing; a client-declared root set.
- Keeps: one session, runtime state, the digest chain, trace-based rewind.
- Does not touch: server-side tables (C is still needed); persisted exhaust until the next prune.
- Sharpest risk: a result that someone still holds by handle or Go pointer is collected — a hard
  `missing shared result` in a live session, or a snapshot read after its lease was removed. The engine has no
  inventory of client-held handles today, and sealing non-LLM types collides with lazy, persistence and
  lease-borrowing invariants (Q1.2, 1.3, 1.5).

**B. Rotate sessions by handle hand-off, with a sealed leaf as the seed.**
Generalize park/rejoin: connect session B, let it claim each agent's sealed leaf by handle and
`spawn(handle:)`, then end session A. Everything A owned and B did not claim is released by the existing,
well-tested path, including every table in Q5.
- Touches: `internal/cmd/dagger/agent_park.go` (trigger on size/turn count rather than only idleness; overlap two
  sessions instead of close-then-replay; relax the "no unsaved changes" rule since state travels by handle),
  `engine/server` archive continuation, `core/agent.go` restore path; and the same sealing as A — without it B
  inherits 4,812 results per 600 steps (m2) and rotation only removes exhaust.
- Keeps: no new dagql release semantics; dangling handles are confined to a session that is ending anyway.
- Sharpest risk: runtime state that is not a value does not migrate — mailboxes and in-flight turns, running
  services and MCP stdio sessions, secret/socket approvals, agent-reference session resources (a claim by handle is
  refused when B has not bound what the value requires). A busy multi-agent team may never reach a point where
  all of that is quiescent.

**C. Bound the per-call side tables independently of result retention.**
Cap or expire `sessionResultInstalls` and `workloadUses.seen` (both keyed by (result, span)); drop lazy/anchor rows
when a result's lazy state completes; age out `seenKeys` and `callPayloadTargets/Covered`; collect closed
`clientRecords` down to an ID tombstone; bound agent message records.
- Touches: `dagql/cache.go` session maps and `otelprof_lazy.go` consumers; `engine/server/session.go` telemetry
  dedupe and client records (`hack/designs/client-lifecycle.md` "Remaining optional seam"); `core/agent.go` mailbox.
- Why it ranks: it addresses the measured flat leader (`sessionResultInstalls.record`) and the 47,502 client
  records directly, needs no change to identity or ownership, and is required by A in any case.
- Does not bound: results themselves (`initCompletedResult`, `cloneWith`) — those need A or B.
- Sharpest risk: silent telemetry regressions — a lazy failure or service exit no longer attributed to the span
  that installed the value, duplicate or missing call payloads making a trace un-rebuildable for rewind, or a closed
  client ID becoming reusable.

Ordering I would defend from the code: C first (independent, matches the profile), sealing for `LLM` at
compaction and commit next (smallest identity-preserving cut), then choose between sweep (A) and hand-off (B) for
the release point once it is known whether clients can enumerate the handles they hold.

Not determined in this study: actual byte costs per table entry; whether any base consumer other than those listed
needs an LLM ancestor's frame inside the engine; snapshotter behaviour for long patch-layer chains; how often real
tool state embeds `LLM`/`Agent` values rather than seed-free references.
