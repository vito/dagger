# Trace-native agent record/resume at base — code-reading study

Base: `1b3cdb693b00cbe2408a0729f1ff2890fe3c3345` ("megamerge"). Every `file:line` is a line number **at that
commit**. Nothing was built or run; statements are what the code says. "Not determined" marks what I could not
establish by reading. CLI files named without a directory live in `internal/cmd/dagger/`.

Terms: *recipe-form ID* = a `call.ID` carrying the whole call DAG, digest-addressed; *handle-form ID* =
`engineResult(N)`, a reference to a live cache entry (`dagql/call/id.go:90-99`). `Result.ID()` always returns the
handle form (`dagql/cache.go:5069-5081`); `RecipeID()`/`RecipeDigest()` derive from the result's call frame
(`dagql/cache.go:5083-5105`).

**In one paragraph.** An agent's committed state is one dagql value, `AgentRuntime.last` (`core/agent.go:1289`),
advanced only by `commitLast`; each advance publishes the value's recipe digest in a revisioned control record. The
trace carries those records plus one call frame per dagql call; a clean session end seals an engine archive whose
bootstrap is the final control rows + the full frame closure of every agent's final digest. `-r` downloads the
bootstrap, rebuilds one recipe-form LLM ID per agent client-side and calls `node(id:){… on LLM{spawn(handle:…)}}`.
The engine's ID loader already tries the cache by digest before touching any input
(`dagql/server.go:1672-1678`); resume is a replay today only because nothing retains the leaf after the source
session's cache ownership is released (`engine/server/session.go:1462`).

## 1. Commit points

**Where `rt.last` advances.** `commitLast` (`core/agent.go:1421-1431`): sets `last`, `lastRevision++`, clears
`held`, sets `idleEventDue`, calls `associateConversationLocked`; always under `rt.mu` inside `transitionLocked`
(:1395-1405). Callers:

| Caller | When | Value |
|---|---|---|
| `CompleteComposition` `core/agent.go:1493-1509` | end of `LLM.spawn` | composed seed |
| `drainMailbox` :1861-1934 (commit :1926) | each mailbox message popped at a step boundary | `last.withPrompt(…)`/`withContent(…)` (:1893-1899) |
| `loop` :2218-2236 (commit :2235) | after **every** `Step`, unconditionally, also on error | what `Step` returned (completed prefix) |
| `CommitConversationEdit` :2416-2452 | CLI boundary edit (`__commitEdit`: compact, model, effort) | caller's LLM |
| `Reseed` :2674-2716 | rewind / branch / clear / wholesale replace | caller's LLM; pending input *held* (:2713) |

Creation (`AgentRuntimes.create` :645-736) associates the seed's digest (`rt.create` :1941) and publishes revision 1
(:728-733); loop start publishes again (:2095-2098).

**What one `Step` commits** (`LLM.step`, `core/llm.go:1842-2022`): (1) model call (:1909); (2)
`Select(inst, withResponse)` → `responded`, materialized *before* tools run (:1954-1960); (3) all tool calls of the
response dispatched (`toolDispatch.run` :1973; continuations replace `base` :2050-2082; `fold` records mid-step state
first :2089-2102); (4) **one** multi-selector `Select(base, withToolResult×N…, stateDeltaSelectors…)` → `stepped`
(:1981-2007), recorded on a cancel-detached context if the step was cancelled (:1996-2012); (5) return `stepped`
(or `base` if nothing to record :1989-1994). `stateDeltaSelectors` (:2219-2259) = `withWorkspace(workspace:)` if the
MCP's workspace changed + one `withTools(object:, except:, owner:, version:)` per changed binding.

**Granularity:** one commit per *step* (one model response + all its tool results + the step's workspace/toolset
delta) plus one per consumed mailbox message. Not per tool call (`responded` exists as a result and in telemetry but
is never `rt.last` unless the response had no tool calls), not per turn. Same contract in
`hack/designs/trace-native-agent-resume.md:436-441`.

**What is published.** `publishControlLocked` (`core/agent_control.go:154-179`): builds the projection, drops it if
equal to the last one (:172), else `controlRevision++` per agent (:176) and enqueues on a latest-wins async publisher
(:57-65, :77-93). Emitted as an OTel log record, empty body, typed attributes (`engine/agentcontrol/otlp.go:13-55`).
Fields (`agent_control.go:170-171`): `Namespace{Session, Trace, Incarnation}` (`core/agent.go:688-691`), `Handle`,
`Revision`, `Name`, `Parent`, `CallDigest` (digest of the Agent value `…agent(handle:,name:)`, :708-710), **`Digest`
= `rt.last.RecipeDigest(ctx)`** or `CaptureError` — never a stale digest (`agent_control.go:185-195`), `State`
(projection, `core/agent.go:1440-1489`), `StopReason`, `PreTeardownState`, `Failure`, `Activity`. Subscriptions are
separate revisioned records (`otlp.go:57-66`). Nothing else is serialized at commit; frames travel as ordinary call
telemetry (`agent_control.go:181-184`).

**Not captured by a commit:** the in-flight step (model request, dispatched-but-unrecorded tool calls, partial tool
effects); mailbox/queued mail, delivery evidence, reply correlation (`core/agent.go:1306-1310`); event queue and
subscription delivery state (:1326-1340); `held`/`turnOpen`/`paused` except as folded into `State`; CLI state
(queued prompts, save baseline §6, `@` references, tunnels, auto-compact: `session_agent.go:215-263`). Explicit
non-guarantees: `trace-native-agent-resume.md:378-396`.

## 2. The recipe of a committed step

`dagger agent` composes `llm().withWorkspace(currentWorkspace.snapshot).spawn(name:"agent", expertise:[…])`
(`agent.go:436-455`); `spawn` adds `__withOwnerAgent`, `compose` (→ `__withExpertise`, `withTools`, `withSkills`,
`withSystemPrompt`…), `__withOwnerAgent` again, then pins `agent(handle:,name:)` (`core/schema/llm.go:838-953`).

```text
Query.llm(model:"claude-…", provider:"anthropic")          # implicit input cachePerSession=<sessionID>, recorded
  .withWorkspace(workspace: W0)                             # ID edge, EAGER
  .__withOwnerAgent(handle:"H")                             # literal
  .__withExpertise(expertise:[E1,E2], composing:[…])        # ID edges, eager
  .withSystemPrompt(prompt:"…", owner:"mod")                # literals
  .withTools(object: T0, except:[…], owner:, version:)      # T0 = LAZY ID edge
  .withSkills(directory: D0, owner:)                        # ID edge, eager
  .__withOwnerAgent(handle:"H")                             #                         <- commit (seed)
  .withPrompt(prompt:"fix the flaky test")                  # literal                 <- commit (drain)
  .withResponse(content:[{text…},{toolCall…}], inputTokens:…)   # literals
  .withToolResult(callId:, content:"…", errored:false)      # literals
  .withToolResult(callId:, content:"…", errored:false)
  .withWorkspace(workspace: W1)                             # ID edge                 <- commit (step)
  .withResponse(…).withToolResult(…)
  .withTools(object: T1, except:, owner:, version:)         # lazy ID edge            <- commit (step)

W0 = git(url:"https://…" [, sshAuthSocket: host._sshAuthSocket(remote:), sshAuthSocketScoped:true])
       .withBundle(bundle: blob(name:, contents:<bytes>, permissions:).asGitBundle, prerequisiteRef:…)
       .ref(name:L).asWorkspace(cwd:…).withChanges(changes: repo.ref(S).tree.changes(from: repo.ref(L).tree)) …
W1 = W0.withoutFiles(paths:[…])
       .withPatchFile(patch: blob(name:"changeset.patch", contents:<patch bytes>, permissions:0o600),
                      onConflict: LEAVE_CONFLICT_MARKERS) .withoutDirectory(…)/.withDirectory(…)
T1 = T0.__withField(name:, value:).__withField(…)          # engine-recorded module-object state
```

Sources: snapshot composition `core/schema/workspace_checkpoint.go:367-470` (remote :420-431, SSH socket :593-625,
bundle blob :434-466; no-remote fallback `host.__gitDir(path:,stateDigest:).asGit` :404-419, session-scoped, not
portable; `Workspace.snapshot` is `DoNotCache`, `core/schema/workspace.go:172-174`); changeset→patch
`core/mcp.go:1648-1686, 1822-1869`, `core/changeset_onto.go:159-203`; `__withField` `core/object_state.go:19, 332-333`.

| Thing | Form | Where |
|---|---|---|
| prompts, responses (text/thinking/tool-call args), tool-result text, token counts | literals | `core/schema/llm.go:507-516, 637-678`; `core/llm.go:2186-2200` |
| media in prompts / tool results | literal bytes in content blocks | `core/llm.go:2172-2180, 2194-2199` |
| patch of a file-editing tool result | literal bytes in `Query.blob(contents:)`, ≤16 MiB, text only | `core/changeset_onto.go:85, 97-105, 121-147` |
| oversized/binary changeset | ID edge to the **producer's** changeset (`withChanges`) — replays the producer | `core/mcp.go:1632-1639, 1678-1685` |
| snapshot git bundle | literal bytes in `Query.blob` | `workspace_checkpoint.go:437-446` |
| workspace | eager ID edge (`withWorkspace` loads it) | `core/schema/llm.go:397-409` |
| tool objects | **lazy** ID edge (`LazyRef`); type from the recipe's module provenance, no evaluation; a handle-form ID falls back to eager load | `llm.go:260-268, 702-738` |
| skills dir, expertise, MCP service | eager ID edges | `llm.go:760-773, 83-95, 745-758` |
| module sources | module-provenance edge on every module-defined frame, loaded first | `dagql/server.go:1692-1708` |
| owning agent | literal handle, never an Agent ID (no cycle) | `core/agent.go:30-36, 100-114` |
| chain root | `cachePerSession` implicit input (+`:<llm-config-revision>` when no model arg), a recorded literal | `llm.go:23-24, 993-1031` |

In memory ID arguments are handle-form (`core/llm.go:2218`); the frame stores result refs and the recipe is derived
through each ref's own frame.

**Secrets.** `Query.secret(uri:)` appears inside the recipe of whatever was built with it — typically a module
constructor argument within a tool object's recipe (T0), or a workspace setting. The frame has the URI and a random
`cachePerCall` implicit input, never the plaintext (`core/schema/secret.go:22-24`); `setSecret` frames record `"***"`
(:186-210). The *result* is a handle object: content digest = handle, plus a session-resource requirement on it
(:133-151) that every dependent result inherits (`internal-docs/session_resources.md:135-151`). SSH:
`host._sshAuthSocket(remote:)` as a `git(…)` argument (`workspace_checkpoint.go:608-624`), also a session resource.
HTTPS git credentials are not in the recipe; they come from the evaluating client's attachables.
**Services** appear only as ID edges where bound (`withMcpServer(service:)`); a running service is not LLM state. CLI
`@url` tunnels are per-session services tracked client-side (`session_agent.go:257-263`).
`Query.__agentReference(handle:)` results carry session resource `agent-reference:<incarnation>:<handle>`
(`core/agent.go:143-147`), incarnation = per-session UUID (:416-419) — see R3.

## 3. `dagger agent -r <trace>` end to end

```text
CLI                                                            Engine
resolveResumeFlags (agent.go:260); bare -r: ListAll → picker/table (agent.go:334-409)   GET /v1/telemetry/archives
connect, SkipWorkspaceModules (agent.go:84)                    new session S2, new trace T2
handler.noModule=true (functions.go:1504-1508); initLLMSession(nil, restoring) (functions.go:1541; llm.go:141-199)
restoreFromTrace (restore.go:69) → restoreTraceSources (restore_cloud.go:125) → restoreArchive (restore_archive.go:104)
  Bootstrap(trace) ───────────────────────────────────────────► serveArchiveBootstrap: whole file (archive.go:735-749)
  ◄── header + batches of LOG records (control rows + call-payload rows); ImportAndWait = frontend barrier (:121)
  appliedArchivePlan: control index ∩ sealed roster (:55-82)
  executeRestoreGraph (restore.go:96): parentFirst (:227)
    all agents: resolveAnchor → fe.EncodedIDForCallDigest(SnapshotDigest) (:118-127, :270-279)
    parents first: node(id:$llm){…on LLM{spawn(handle,name,state,error,parentHandle)}} ─► Load + spawn (:152-174, :380-412)
    Subscribe: node(id:$watched){…on Agent{notify(subscriber,on)}} (:183-198, :414-421)
    Adopt = AttachRestored (:199-203; llm.go:347-403) ─► agent.snapshot.id, agent.seed.workspace.id
    Focus (selectFocus :284; --agent) (:204-211)
  restoreConversationOnly (default) | --backfill → importArchiveRemainder; prompt enabled, history lazy/background
```

**Sources.** Sealed engine archive → unsealed engine archive (best effort) → Dagger Cloud (`restore_cloud.go:125-186`);
Cloud only for failures before any bootstrap was applied (:109-112); a nested CLI goes straight to Cloud
(`restore.go:79`). Archive states `active|finalizing|closed|interrupted|incomplete`
(`engine/archive/manager.go:32-42`); bootstrap served only for `closed` (`engine/server/archive.go:566-569, 582-586`).
Retention defaults TTL 7 d, quota 10 GiB (`manager.go:25-26`; env overrides `archive.go:48-59`). The picker offers
closed and unsealed archives (`agent.go:363-369`).

**What is downloaded.** *Sealed:* the bootstrap = the sealing session's final control rows + **every call-payload row
in the closure of every agent's final digest** (`engine/server/archive.go:422-497`, closure walk :447-462) — eager,
all agents, before any runtime exists. Its size is the size of the conversations (all message/tool-result literals,
embedded patches, the snapshot bundle, module-load frames); per design §8.3 (:721-724) the closure includes all
argument IDs (I did not read `archive.VerifyClosure`). **Not measured**; no constant-size claim is made (:391-393).
Then *conversation-only* history by default (`restore_archive.go:223-378`): agent loop/message spans and tool exec
spans, children/logs on demand, LLM token metrics only; `--backfill`//backfill imports everything in the background
(:143-157, :306-364). Payloads outside the bootstrap closure are fetched on demand (`CallFetcher` →
`fetchCallClosure` :256-268, :384-393 → engine `serveArchiveCallClosure`, `archive.go:683-733`). *Unsealed/Cloud:* the
whole trace is fetched and ingested synchronously (`restore_cloud.go:136-138, 250-264`), each anchor's closure
verified client-side (:266-278).

**ID rebuild.** `frontendPretty.EncodedIDForCallDigest` (`dagql/idtui/frontend_pretty.go:8869-8881`) →
`encodedIDForCallDigest` (:8784-8793) → `dagui.DB.CallIDForDigest` (`dagql/dagui/db.go:2105-2121`) → `CallRecipe`
(:2127-2155): root frame from `db.Calls` (or a creator span :2062-2089), `extractIntoDAG` copies the whole closure
into a `RecipeDAG`; a missing frame is an error naming the referrer (:2143-2153). `FromProto`+`Encode` = base64 proto
of the **entire closure**, once per agent (shared prefixes duplicated across agents).

**Rehydrate.** `rehydrateQuery` (`restore.go:380-386`), variables: encoded recipe ID, handle, name, mapped state,
error, parent (:394-404). `spawn` with a handle ⇒ `restored` (`core/schema/llm.go:867-871`): `__withOwnerAgent`,
`agent(handle,name)`, `Prepare`, `CompleteComposition` commits the loaded LLM as seed and `last` (:878-947). Allowed
states IDLE/PAUSED/FAILED/STOPPED (`core/agent.go:652-659`); mapping via `RestoreEntryFromControl`
(`dagql/dagui/agent_control.go:24-34`; table: design :509-516). No loop starts, no tokens are spent.

**Where time/memory go** (by reading, nothing measured): (1) source-session teardown builds the bootstrap — one
SQLite lookup per frame (`archive.go:447-462`); (2) CLI reads the bootstrap in one response and ingests every row
into `dagui.DB.Calls` for the process lifetime; (3) per agent, `CallRecipe` re-walks and encodes the closure; (4) one
GraphQL request per agent whose variable is that closure; (5) engine decodes and walks it (`server.go:1645-1766`); on
a cold cache every vertex of the receiver chain is re-executed in order (each `with*` clones the LLM — individually
cheap, linear in steps; `FitImages` re-runs, `llm.go:673`), plus every eager input: workspace chain (git fetch of the
base, bundle import, patches), expertise/module loading, skills; (6) after adopt the CLI reads snapshot/seed IDs and
refreshes the status line and changes preview (`previewWorkspaceChanges`, `llm_changes.go:114`), which evaluates
workspace content.

**When a recipe step cannot be re-evaluated (private git).** Reported: `apply commit changes: compute their paths:
evaluate changeset directories: failed to checkout <sha> in https://github.com/<private>: git authentication failed`
under a long `inputs: load xxh3:…` chain. Mapping: `load …: inputs: %w` = a failed input load in `loadRecipeVertex`
(`dagql/server.go:1733-1735`), one frame per nesting level; `failed to checkout %s in %s` `core/git_remote.go:1303`;
`evaluate changeset directories` `core/changeset.go:438`; `compute their paths` = the *incoming* changeset in
`MergeWithChangeset` (:1510-1515); `apply commit changes` = `gitCommitDirectory`'s general reconciliation
(`core/git_commit_create.go:1138-1167`), the body of lazy `GitRef.__withCommitDirectory` (:1127-1131).
**The node is an agent commit.** `Workspace.withCommit` returns the composition
`head.withCommit(changes:,…).asWorkspace(cwd:).withChanges(remaining)…` (`core/schema/workspace_commit.go:158-199`);
replaying `GitRef.withCommit` re-commits the recorded changeset, whose trees are rooted in a checkout of the remote
base. Commit-time patch normalization was tried and dropped, so a commit's changeset is not an embedded patch
(`trace-native-agent-resume.md:19-27, 192-196`).
*Why the leaf forced it:* on a leaf miss the loader loads every non-lazy input of every vertex, and
`withWorkspace(workspace:)` is eager, so the Workspace recipe (commit composition included) is loaded and its
resolvers re-run. The commit directory is lazy; **which resolver forced it I could not determine** (candidates: a
later `withPatchFile`/`withChanges` on the committed tree, workspace config/module discovery for `__withExpertise`,
the `withSkills` directory, or the CLI's post-adopt changes preview). Also **not determined:** whether the load ran
as the CLI client or inside a host-less restored-binding load (§5), where HTTPS credentials are never lent.
*Would a cached LEAF have avoided it?* For the rehydrate, yes: `lookupCacheForDigests` returns the leaf before any
input is looked at (`server.go:1672-1678`), and the LLM value holds its workspace as an attached dependency result
(`core/llm.go:1288-1299`). It does not cover values that were lazy and never forced in the source session, nor lazily
bound tool objects (§4). *Failure handling:* an agent whose anchor does not rebuild or whose `spawn` fails is skipped
with a warning; restore fails only if none restores (`restore.go:118-142, 165-178`; design :796-805).

## 4. Loading by digest

**Recipe-form.** `Server.Load` → `LoadType` (`dagql/server.go:1413-1432, 1562-1627`) → `recipeLoadState.load`
(:1645-1670) → `loadRecipeVertex` (:1672-1766): (1) `cache.lookupCacheForDigests(session, recipeDigest, extraDigests)`
(:1674) — **hit ⇒ return; no receiver, module or argument is loaded**; (2) miss ⇒ load module provenance
(:1696-1708), then all non-lazy input IDs in parallel (:1714-1735; `directRecipeInputIDs` :1768-1800 skips `LazyRef`
args); (3) rebuild the frame, structural lookup (:1759-1764), else `baseObj.Select` re-executes the field (:1765).

`lookupCacheForDigests` (`dagql/cache.go:7861-7946`): match by recipe digest, else by extra (content) digests
(`dagql/cache_egraph.go:875-900`); pick a candidate the session may use (`selectLookupCandidateForSessionLocked`
:836-856): its `requiredSessionResources` ⊆ the session's bound handles (:792-806) and it is servable (:862-873);
the session then acquires ownership (`acquireSessionResultLocked`, `cache.go:912-940`), a persisted value is decoded
if needed (:7916), and requirements are re-checked at serve time (:7936; `session_resources.md:177-183`).
**So if the cache holds a completed result under the leaf's digest and the session satisfies its resource
requirements, the load is O(1) engine work: no re-execution, no input evaluation.** Ownership is taken on the hit,
it is not a precondition.

**Is the full recipe needed on the wire for a hit?** No — step (1) uses only `id.Digest()`/`ExtraDigests()`. But the
only client-reachable entry points today take a full recipe-form ID or a handle-form ID; I found no "resolve bare
digest or report a miss" call.

**Handle-form / `EngineResultRef`.** `LoadType` → `cache.loadResultByResultID` (`server.go:1595-1616`;
`dagql/cache_persistence_resolver.go:154-166`): `c.resultsByID[id]` (:112-115), canonical equivalent, requirement
check (:132-135), acquire ownership (:141). Any session may load any **live** result ID; once collected it fails
`missing shared result` (:114). Design history measured that a handle "dies with its session"
(`hack/designs/async-agents.md:498-502`; ~24 bytes vs ~350 for a bare `llm` seed recipe). **Not determined:** result-ID
stability across engine restart (the persistence codec remaps IDs, `dagql/cache_persistence_codec.go:481-489`). A
handle is thus a usable small reference only while something keeps the entry alive, and is engine-local; the recipe
digest is the portable name.

**Lazy bindings on a hit.** A hit returns the LLM value as committed: bindings loaded then have `bound.object` and
are attached dependencies (`core/llm.go:1300-1336`); lazily restored ones have only `bound.id` (:1314-1318) and load on
first tool dispatch (`MCP.boundToolObject`, `core/llm_object_tools.go:170-224` → `LoadBoundObject` :254-270), again
digest-first. `restoredBindingContext` (`core/agent.go:2042-2063`) marks only the **seed's lazy recipe-form** binding
IDs as restored, by pointer identity (handle-form skipped :2056-2060). So already-loaded bindings in a hit value are
used as-is: no host-less re-load, no prompt (see §5, R5).

**Retention today.** Session ownership is dropped at teardown (`engine/server/session.go:1459-1469`;
`dagql/cache.go:1772-1817`). Cross-session survival needs a persisted edge (`IsPersistable`,
`dagql/objects.go:1816-1822`; `MakeResultUnpruneable`, `dagql/cache.go:2089-2109`); no field in
`core/schema/llm.go`/`agent.go` is `IsPersistable` (grep at base). `*LLM` has `HasDependencyResults`
(`core/llm.go:1259-1350`) but **no `PersistedObject` codec** (only `LLMTokenUsage`, `LLMContent`, `LLMVariable`:
`core/llm.go:331, 713, 2951`); `Workspace` and `Changeset` have one (`core/workspace.go:707-708`,
`core/changeset.go:746-747`). The chain root is session-bound (`dagql/cache_call_scope.go:75-77, 116-130`); the key
is a recorded literal so the digest reproduces elsewhere, and I found nothing in the digest lookup rejecting
session-bound candidates, but **did not verify** how persistence/pruning treats them.

## 5. Secrets on resume

**Mechanism.** The restored agent's loop context marks the seed's lazy bindings (`core/agent.go:2084`). First
dispatch on one loads its recipe inside `Server.WithHostlessClient` (`engine/server/hostless_client.go:27-77`): a
fresh nested client with inert attachables under the client driving the loop, closed after the load ("results
evaluated under it outlive it" :20-21). There `host.directory`/`host.file` are denied and `Query.secret(uri:)` calls
`AuthorizeSecret` before reading (`core/schema/secret.go:89-96`). `AuthorizeSecret`
(`engine/server/secret_approval.go:70-114`): only for an inert client (:82-86) acting for an agent (:87-89); owner via
`gitPushOwner` (:91); for a restored-binding load the request is `NoForever`, the requester shown is the owner, text
"for a restored agent" (:99-104); `requestApproval` prompts the owning client (:105). Approved ⇒ plaintext read once
from the owner's host and held (`secret.go:101-113`), handle derived from plaintext (:113), bound for the session
(:149); function calls on the path are marked non-reusable (`secret_approval.go:112-129`).

**What the user sees.** "Allow reading secret "<uri>"" (or "Allow running "<cmd>" on your machine to read a secret"
for `cmd://`, flagged dangerous; :21-35), at the **first tool call that needs the binding**, not at resume, without a
"forever" option. Denial ⇒ `… for a restored agent was denied by the owning client` (:109-111) wrapped as `load bound
object of type "X"` (`llm_object_tools.go:197-200`): an errored tool result; the binding stays unloaded. SSH agent,
host sockets and host services have analogous gates (`engine/server/socket_approval.go:103-207`, not read in detail).

**Interaction with cache hits.** A result depending on a secret needs that secret's *handle* bound in the looking-up
session (`session_resources.md:135-164`). A fresh session has none, so such results miss until `Query.secret` has
run there — the miss re-executes, which is the prompt path; with unchanged plaintext the handle is identical and
everything downstream hits again. Does the **LLM leaf** need it? Its requirements are the union over attached
dependencies: expertise, workspace, bound tools' *modules*, **loaded** bound objects, skill dirs
(`core/llm.go:1279-1349`). A binding loaded when the leaf was committed (normal in the original session) makes the
leaf secret-conditional ⇒ a digest lookup in a new session **misses** until the handle is bound; a lazy binding
contributes nothing (:1314-1318). (Propagation through module function calls taken from the doc, not traced.) The
reverse hazard: a hit carrying a loaded secret-derived object would run with no prompt; the requirement check is
what prevents that today, so whatever binds the handle must itself be the approval.

## 6. Workspace on resume

- The cwd checkout is not an input: agent names are refused with `-r` (`restore.go:434-447`), `composeAgents` is
  skipped (`agent.go:133-142`), `noModule` is set (`functions.go:1504-1508`), and the session starts with no seed and
  no `currentWorkspace.snapshot` (`llm.go:141-143, 179-190`). The recorded Workspace arrives inside the LLM recipe and
  is authoritative (design §7.1 :583-608).
- `.clear` resets to `tracedReset = snapshot.withoutMessageHistory()` captured at attach (`llm.go:372-374`;
  `session_agent.go:441-449`), never to the destination.
- **Save baseline** = `sessionAgent.lastSyncedWorkspace`, a CLI-process field (`session_agent.go:229-235, 389-399`).
  At attach it becomes `agent.seed.workspace` — a restored agent's seed *is* the snapshot it was restored from — else
  `snapshot.workspace` (`llm.go:375-395`).
- **Ctrl+S** = `ExportChanges` (`session_agent.go:1385-1423`): `llm.workspace.export(path: <host root of the CLI's
  current workspace>, from: lastSynced)`, then advance the baseline. After a resume it exports only work done **since
  the resume**, into wherever the resumed CLI stands (`references.go:496-535`); an unrelated checkout is refused
  ("switched workspace", :1415-1417). `export(from:)` semantics: `hack/designs/workspace-git.md:355-406, 427-434`.
- **Ctrl+U** = `ResetWorkspace` (:1432-1468): snapshot the destination and rebind — the one explicit inbound path.
- The park rule "no unsaved workspace changes" (`agent_park.go:348-354, 359-387`) protects exactly this: a rejoined
  conversation's baseline becomes the state it was restored from, so previously unsaved work would stop showing as
  changes and a later Ctrl+S would not deliver it (`carryConversationState` :517-538 carries auto-compact, references
  and context baselines, **not** the baseline). The same loss applies today to exit + `-r`: nothing persists the
  baseline and I found **no exit-time unsaved-work check** at base.

## 7. Park / rejoin (idle disconnect)

- Default idle 15 min (`agent_park.go:40`; flag `agent.go:298-299`); only with a replaceable engine connection and a
  restoring frontend (:92-112).
- `unparkable` (:269-357): resumable session; no queued input (:275-280); **no running service** (:281-284); every
  recorded agent IDLE/FAILED (STOPPED left out) with an anchor resolvable from the frontend DB (:297-309); idle since
  the agents' last activity (:313-315); per conversation a recorded handle, no turn/pending input (:338-343), **no
  tunnels** (:344-347), **no unsaved work** (:348-354).
- Park = `engine.Disconnect()` (:262): the engine session ends and tears down as on exit (§10).
- Kept in the CLI: frontend DB (control records + call payloads), command span/trace, conversations until retired,
  shell pipeline state. Rejoin (:391-430 → `rejoinEngine` :436-512): connect under the same command span, reload
  shell defs (fallback to core API :462-469), plan from the DB's records of the parked session (`parkedAgents`
  :547-581), then **the same `executeRestoreGraph` as `-r`** (:491), carry client-side state (:494).
- Same trace: the CLI presents a per-process `ArchiveContinuationToken` (`engine_reconnect.go:691`); for a main client
  with the same primary trace and token the engine appends the new session's telemetry to the archive's store, after
  waiting ≤30 s for the predecessor to seal (`engine/server/archive_continuation.go:16-20, 104-151`); the next
  bootstrap packs only the newest session's control rows (`archive.go:418-421`).
- To park with unsaved changes, the baseline must survive the rejoin: it is an ID in the dead session, so it must be
  re-loadable (recipe-form, or still live in the cache). To park with a running service: closing the session stops
  session services (`engine/server/session.go:1405-1410`), so the service must be restartable from its recipe on
  demand, or the session must stay. Neither exists at base.

## 8. Rewind / branch / edit

| Action | Digest | Engine calls |
|---|---|---|
| `e` on a submitted prompt | the `withPrompt` call's **receiver** digest = state just before it (`promptEditTarget`, `frontend_pretty.go:8404-8414`) | `EditFromID` (`shell.go:603-625`) → `sessionAgent.Rewind` (`session_agent.go:728-737`): settle turn (interrupt, wait PAUSED :766-808) → `Agent.reseed(conversation:)` |
| `b` branch from a row | `db.LLMBranchDigest(span)`: before a message / after a reply and its tool results (`branchTargetFor` :8513-8528) | from a prompt without summary = the edit path; else `BranchFromID` (`shell.go:551-587`) → `Branch` (`session_agent.go:827-847`) → `updateLLM` → reseed |
| `/compact`, `/model`, effort | current snapshot | `__beginEdit(token)` → edit → `__commitEdit(token, conversation)` (`session_agent_edit.go:25-79, 124`; `core/schema/agent.go:511-553`; `core/agent.go:2333-2452`) |
| `.clear` | `tracedReset` / initial LLM | reseed (`session_agent.go:1518-1542`) |

ID rebuild is `encodedIDForCallDigest` in every digest case (`frontend_pretty.go:8409, 8518`). Engine side of reseed:
`args.Conversation.Load` — an ordinary digest-first ID load (`core/schema/agent.go:578-601`) — then
`AgentRuntime.Reseed` (`core/agent.go:2674-2716`): refuses RUNNING/STOPPED/draining, abandons a paused suspended turn,
emits a rewind marker (:2728-2739), commits, holds pending input.

**What must still exist.** (1) The target closure's frames in the CLI DB; if absent the frontend asks its
`callProvider` (`requestCalls`, `frontend_pretty.go:3049-3088`; edit :8449-8459, branch :8545-8557), which after `-r`
reads the **archive** (`restore_archive.go:256-268, 384-393`). (2) Engine: the target digest still cached, or
everything its recipe needs to replay. In-session, mid-chain digests are still owned by the session, so rewind is a
hit; after today's replay-resume they are in cache again because replay re-executed every vertex.

**After `-r` with transcript-only scrollback, rewind needs beyond the transcript:** (a) the LLM call digest on each
row (stamped in `step`, `core/llm.go:1896-1907, 1961`); (b) that digest's frame closure, on demand from the archive;
(c) the digests of unplaced rewind markers to place abandoned turns (`frontend_pretty.go:3096-3102, 6718`); (d) on
the engine, the value itself. **If resume becomes a leaf hit with no replay, mid-chain results are no longer produced
as a side effect**: a rewind to a pre-resume step is a load of an older digest that hits only if that result was
also retained, else replays the prefix up to it (shorter than the whole chain, same failure modes).

## 9. Multi-agent (staff)

- Parent-first plan (`restore.go:227-265`); `spawn(parentHandle:)` needs the parent's entry and refuses cycles
  (`core/agent.go:742-762`, re-check :721-727); a skipped parent ⇒ child restored top-level with a warning
  (`restore.go:153-164`).
- All anchors resolve before any runtime is created; all runtimes exist before any subscription or attach
  (`restore.go:106-127, 147-203`), so no restored chief can dispatch to a worker that does not exist yet.
- Subscriptions are their own records, reinstalled through `Agent.notify`; for a restored, not-yet-activated watched
  agent the level check is skipped, so no historical completion fires (`core/agent.go:1363-1368`; design :552-579).
- Workers are addressed by handle; `AgentRuntimes.Reference` resolves the *current* session's table
  (`core/agent.go:116-148`) — hence "restore under the same handle".
- `Agent.snapshot` (`core/schema/agent.go:312-326`) returns `rt.last` (handle-form to the client); with no entry, the
  value's own seed (:321-324). Readers: attach, every turn end (`syncFromAgent`, `session_agent.go:892-909`), tools
  sidebar (`llm.go:223-229`), park check (`agent_park.go:367-372`). `Agent.seed` likewise (:294-310).
- Lost: mailbox and queued mail, messages dequeued but not committed, pending lifecycle events, reply correlation of
  in-flight sends; RUNNING/WAITING_INPUT ⇒ IDLE with the interrupted turn's input still pending (stepped on the next
  send/resume) (`core/agent.go:614-621`; design :516, :384-388); a session-teardown STOPPED maps back to
  `PreTeardownState` (`core/agent_control.go:253-262`).

## 10. Exit path

- Ctrl+D/`exit`//exit ⇒ `runInteractive` returns; `exitedResumable` asks the engine (≤5 s) whether an archive
  manifest exists in any state, or Cloud is configured, and prints `dagger agent --resume <trace>`
  (`functions.go:1589-1597`; `agent.go:163-176, 196-222, 233-237`).
- `Client.Close` POSTs `/shutdown` under a bounded timeout and drains telemetry
  (`engine/client/client.go:1152-1202, 1772-1774, 1808-1827`). The server only **schedules** teardown when the main
  client's last connection closes; the comment gives the client budget as 10 s by default and teardown as unbounded
  (`engine/server/session.go:2505-2511`). **The CLI does not wait for the seal.**
- Teardown (`session.go:1395-1512`): stop services (:1405) → `closeArchiveControl` (:1419: every agent stopped with
  `AgentStopSession`, `preTeardownState` recorded, the producer's expected final revisions returned —
  `core/agent_control.go:242-305`, `engine/server/archive.go:247-281`) → `KillAll` → drain queries (:1439-1446) →
  **release the session's cache ownership** (:1459-1469) → telemetry shutdown, 60 s (:1502-1509) →
  `finalizeSessionArchive` (:1510).
- Seal (`archive.go:346-404`): needs the witness (:375-377); `BeginFinalizing`; `db.Checkpoint`; build+verify the
  bootstrap (roster must match the witness; every final digest's closure present, :422-465); `Finalize`. Any failure ⇒
  `MarkIncomplete` (:355-358).
- Duration **not measured**; bounded parts: a 60 s safeguard context for the early steps (:1395) and the telemetry
  shutdown; cache release and the closure walk scale with session size.
- A `-r` while the archive is `active`/`finalizing` gets a state failure (`archive.go:566-569`). Park→rejoin waits
  ≤30 s for it; **whether a fresh `-r` process waits or falls to Cloud I did not determine** (`tracesource.CanFallback`).
- Crash: engine restart turns `active`/`finalizing` into `interrupted` (`engine/archive/manager.go:226-227`). Restore
  warns, streams the whole store including control records, plans from the latest *observed* records and verifies
  each closure separately (`restore_cloud.go:139-154, 198-244`). Lost: the in-flight step, a short batching window,
  the teardown revisions (`PreTeardownState`), the completeness witness; an agent may silently restore from an
  earlier step (design :776-788).

## 11. Smallest delta

Hypothesis: resume = look up each agent's latest committed digest (control record) in the engine cache; hit ⇒ adopt;
miss ⇒ today's replay.

**Already provided today**

- The committed value is a dagql result with a stable recipe digest, published per agent per step with a revision
  (`core/agent.go:1421-1431`; `core/agent_control.go:154-195`).
- Digest-first loading at every vertex, with session-resource filtering and ownership acquisition
  (`dagql/server.go:1672-1678`; `dagql/cache.go:7861-7946`). A full recipe ID that hits at the leaf already costs no
  evaluation.
- `spawn(handle:, state:, error:, parentHandle:)` adopts *any* loaded LLM as the restored agent's seed and `last`
  (`core/schema/llm.go:838-953`); `node(id:)` accepts handle-form IDs (`dagql/server.go:1595`).
- Best-effort per-agent restore, parent-first order, subscription reinstall, focus (`restore.go:96-212`).
- Conversation-only scrollback and on-demand call closures (`restore_archive.go:223-393`; `archive.go:683-733`); the
  engine holds the trace's frames itself (`db.CallClosure` :691-699, `db.CallPayload` :448).
- Host-less re-load and per-secret approval for restored bindings (`core/llm_object_tools.go:254-270`;
  `engine/server/secret_approval.go:70-114`).
- Park/rejoin = resume inside one process and trace over the same graph executor (`agent_park.go:436-512`).

**Where "try the digest first" slots in**

1. CLI `executeRestoreGraph`, anchor loop `restore.go:118-127`: before `resolveAnchor`/`EncodedIDForCallDigest`, try
   the digest; on a hit `restoredAgent.snapshotID` is the handle-form ID the engine returned, and the existing
   `rehydrateQuery` works unchanged; a miss falls through to the existing line :120.
2. CLI `restoreArchive` (`restore_archive.go:104-142`): the roster is only available inside the bootstrap, which also
   carries every closure. Skipping the closure download on a hit needs a control-only read, with closures fetched per
   missed agent through the existing `fetchCallClosure` (:384-393).
3. CLI `rejoinEngine` (`agent_park.go:491`) gets the step for free and is the cheapest place to prove it: its DB
   already holds everything for the fallback.
4. `LLMSession.attach` (`llm.go:351-403`) and the baseline logic need only IDs; unchanged.
5. Engine, the one **new API** the hypothesis strictly needs: "resolve digest D (+extra digests) for this session →
   handle-form ID, or a clean miss", built on `Cache.lookupCacheForDigests` (`dagql/cache.go:7861`), which already
   does selection, ownership and requirement checks but is reachable only from `loadRecipeVertex`. Without it the CLI
   can still ship the full recipe and get the no-replay hit; only the download/encode cost remains.
6. Engine retention — **does not exist**: something must keep the committed leaf (and through dependency edges its
   workspace/tool results) alive past `ReleaseSession` (`session.go:1462`), taken at `commitLast` or before teardown
   and released by archive retention (the manager has TTL/quota and a `RemoveStore` hook, `archive.go:42-46`).
   Primitives at base: `MakeResultUnpruneable` (`dagql/cache.go:2089`), `AddExplicitDependency` (:4872),
   `IsPersistable`. Surviving an engine **restart** additionally needs a `PersistedObject` codec for `*LLM`, which is
   not small: `MCP` holds live schema/class bindings (`boundTool.objType`, `definingSchema`,
   `core/llm_object_tools.go:152-164`).
7. Optional: on a miss the engine could rebuild the recipe from its own archive store (`db.CallClosure`) instead of
   the CLI.

**Worth keeping as-is:** `commitLast` as the commit and the revisioned control record as the checkpoint's name;
handle-keyed identity with `spawn(handle:)` as the single create/restore constructor; parent-first,
all-anchors-before-any-runtime, best-effort per agent; the state mapping and no automatic token spend;
trace-authoritative workspace (no destination seed, `noModule`, `tracedReset`); tool-result changesets as embedded
patches and lazy tool bindings; host-less restored-binding loads with never-forever approval; the archive as the
durable trace→digest index with its retention, store continuation for park, conversation-only scrollback and
on-demand closures; replay as the fallback (other engine, Cloud, evicted cache, unsealed archive).

## 12. Risks / unknowns

- **R1 — retention does not exist.** Nothing keeps the LLM leaf after the session ends, and `*LLM` cannot be persisted
  across an engine restart (§4). "Result durably in the engine cache" is new machinery. How pruning, session-bound
  results and persisted edges would treat such a value I did not trace.
- **R2 — session-bound root.** `Query.llm` is keyed per session (`llm.go:993-1031`). A recorded digest should still
  match locally, but remote-cache logic treats such calls as unmatchable elsewhere
  (`dagql/cache_call_scope.go:79-101`); persistence policy for them is **unverified**.
- **R3 — `__agentReference` is session-local by design.** Its results require
  `agent-reference:<incarnation>:<handle>` (`core/agent.go:116-148, 416-419`). A committed leaf with an attached
  dependency built from an Agent-typed argument resolved that way (expertise composition, `core/agents.go:182-189`;
  `MCP.owningAgent` outside the agent's own loop, `core/mcp.go:366-375`) could never satisfy a new session's
  requirement check ⇒ always a miss. Tool objects that hold agents are the obvious candidates. Whether the
  requirement actually reaches the leaf in practice is **not verified**.
- **R4 — secrets gate the hit** (§5): a leaf with a loaded secret-bearing binding misses until the handle is bound
  in the new session, and binding it means running `Query.secret` (the approval). Approvals must precede the leaf
  lookup, or the lookup be retried after replaying just the secret calls. A hit must never smuggle a previously
  approved secret past the approval.
- **R5 — restored-binding marking assumes replay.** Only the seed's lazy recipe-form bindings are marked
  (`core/agent.go:2054-2061`). A hit value may carry loaded objects (no host-less reload) or handle-form binding IDs
  (skipped); the host-less/approval guarantees then rest entirely on R4's requirement check.
- **R6 — rewind before the resume point** no longer finds mid-chain results that replay used to leave behind (§8):
  retain more than the leaf per agent, or accept prefix replay with today's failure modes.
- **R7 — a leaf hit is not "everything evaluated".** Values never forced in the source session, raw (non-embeddable)
  changesets and commit compositions still evaluate on first use; the private-git failure can reappear mid-session
  instead of at resume (§3).
- **R8 — the seal is asynchronous** (§10): the archive (the digest index) may be `active`/`finalizing` when the user
  resumes immediately, and teardown releases cache ownership *before* sealing (`session.go:1459-1469` vs :1510), so a
  retention edge must be taken earlier.
- **R9 — the save baseline is CLI memory** (§6): independent of caching, exit + resume (and park) lose "what is
  unsaved"; "exit must not be blocked except to prevent loss of workspace content" has no mechanism at base.
- **R10 — engine locality.** A hit is only possible on the engine that ran the source session; Cloud/cross-machine
  resume remains replay.
- **Not determined:** bootstrap/closure sizes and all timings; which resolver forced the commit directory in the
  private-git failure and which client drove it; result-ID stability across engine restart; `-r` against an
  `active`/`finalizing` archive from a new process; propagation of session-resource requirements through module
  function calls into the leaf; `archive.VerifyClosure` and `socket_approval.go` details;
  `hack/designs/client-lifecycle.md` (only the lease call sites `core/agent.go:680, 1990, 2595` were read).
