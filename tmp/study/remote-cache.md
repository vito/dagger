# Study: remote ("distributed") cache integration and the value-transfer format

Code-reading only. Nothing was built or run. Claims cite `file:line` in this checkout. Where a file differs
between base and HEAD, the base version was read with `fileAt` and is cited as "base `path:line`".

## 0. Scope: what is base, what is the experiment

Base = `1b3cdb693b00cbe2408a0729f1ff2890fe3c3345`. HEAD = `66612db` (172 files changed, +23611 -392).

| Area | Base vs HEAD |
|---|---|
| `engine/remotecache/**` (remotecache.go, session.go, lookup.go, restore.go, window.go, protocol/*, pack/*) | **unchanged** |
| `dagql/cache_transfer_*.go`, `cache_value_{capture,codec,import,merge}.go`, `cache_remote_*.go`, `cache_stored_*.go`, `cache_part_*.go`, `cache_offer*.go`, `cache_known_rows.go`, `cache_image_content.go`, `cache_persistence_{capture,self,worker,import}.go` | **unchanged** |
| `engine/server/remote_cache*.go`, `engine/server/image_entries.go`, `cmd/engine/remotecache.go`, `cmd/engine-image-entries/`, `core/schema/engine_image_bundle.go`, `core/persisted_families.go`, `internal-docs/**`, `hack/designs/remote-cache/**` | **unchanged** |
| `dagql/cache.go` (+32 -12), `cache_debug.go` (+26), `cache_persistence_codec.go` (+10), `operation_lease.go` (+7) | modified by the experiment; base lines cited explicitly |
| `dagql/cache_materialized_graph.go` (+437), `cache_snapshot_value.go` (+253), `cache_proto_anchor.go` (+34), `session_resource_stage.go` (+190), `engine/agentcheckpoint/**`, `core/checkpoint_*`, `core/agent_checkpoint*`, `core/llm_checkpoint.go`, `core/llm_journal.go` | **added by the experiment**; ignored except in section 10 |

So the whole transfer machinery below is base. The experiment did not change it; it built beside it.

Caveat: `hack/designs/remote-cache/*.md` predate the code (`remote-cache-data-flows.md:9` and
`remote-cache-acquisition.md:25` say no remote lookup or renewal RPC exists; both do). Docs are intent, code is fact.

## 1. Architecture in 30 lines

- **Who dials.** The engine dials the service: one WebSocket to `URL + "/v1/engine"`, engine token as Basic
  username (`engine/remotecache/remotecache.go:303-322`, `protocol/protocol.go:24-26`). It is on only when a
  service URL is set (`_EXPERIMENTAL_DAGGER_REMOTE_CACHE_URL` or config `remoteCache.url`) **and**
  `DAGGER_CLOUD_TOKEN` is an engine token, not `oidc` (`cmd/engine/remotecache.go:14-48`). Turning it on also
  turns on cache-event telemetry: "the service learns the engine's cache from them" (`:50-58`).
- **Envelope.** One JSON object per message, `{id, re, type, body}`; either side sends requests; 64 MiB cap
  (`protocol.go:6-8, 28-31, 121-129`).
- **Service → engine:** `export` (give me these entries), `upload` (PUT these blobs), `merge` (take this
  bundle), `offer` (these parts are downloadable), `restore` (fetch and merge these set files)
  (`protocol.go:57-85`; dispatch `session.go:197-212`).
- **Engine → service:** `hello`, `probe`, `lookup` (calls I missed), `renew` (fresh download URLs),
  `open`/`settle`/`claims` (session lifecycle), `ready` (a root you were told was busy can be captured now)
  (`session.go:92-106`, `protocol.go:185-307, 560-632`).
- **Blobs** never go over the WebSocket. Upload: the service returns a presigned PUT URL per blob (and per
  "pack" of small blobs); the engine PUTs over HTTP/1.1, 16 at once (`protocol.go:364-396`,
  `remotecache.go:44-50, 419-482`). Download: outputs/offers carry GET URLs with expiry
  (`dagql/cache_transfer_types.go:48-61`), fetched by the cache's content source, http/https only
  (`dagql/cache_part_content.go:190-191`).
- **What the service stores** is not in this repo, but its cache is: the Cloud side is a `dagql.Cache` built
  `WithBlobStore()` (`dagql/cache_stored_parts.go:15-27`), "a cache built from other engine caches'
  telemetry" with one entry per recipe and, per engine cache, a *holding* on it
  (`dagql/cache_remote_entries.go:18-26`). It keeps parts "as layer chains in its own blob store, not as
  snapshots" (`cache_stored_parts.go:15-18`).
- **Entries by number.** An entry's number is its `sharedResultID` in that cache. The service names the
  engine's entries by the engine's numbers (`protocol.go:309-327`); bundles carry `SenderNumber` and the
  receiver maps them (`cache_transfer_types.go:71-94`). Hello sends the cache's `(CacheID, Generation)`
  (`protocol.go:185-190`).
- **Parts.** A value's separately completable byte-bearing pieces, addressed `{OutputPath, Part}`
  (`cache_transfer_types.go:33-36`): Directory/File `"snapshot"`, Container metadata/fs/exec-meta
  (`core/schema/engine_image_bundle.go:68-98`).
- **Outputs / layers.** A bundle *output* is one part of one row: its state, a `SnapshotValue` descriptor and
  an `OfferedChain` of layers (`cache_transfer_types.go:52-61, 274-288`).
- **Set files.** Files the *service publishes* for a Cloud check's "set" (the results that check's runs
  used): a header line, then zstd parts, each a closed `ValueBundle`; segments chain incrementally
  (`protocol/setfile.go:18-31`, `protocol.go:658-698`).
- **Known rows / held rows.** `KnownRows` is the engine's per-connection memory of which of its entries the
  Cloud has merged (`dagql/cache_known_rows.go:5-35`). An export sends such a row as a *held row*: no record,
  just "you hold recipe X" (`cache_transfer_types.go:96-107`). If the recipient does not hold it, the merge
  commits nothing and names the stale rows (`dagql/cache_value_merge.go:54-65`, `protocol.go:376-388`).
- **Renewal.** A read of an offered part whose URL expired asks the service for fresh addresses through a
  mailbox with a 2 s deadline (`dagql/cache_part_renewal.go:18-50`, `session.go:384-422`).
- **Never blocks the engine.** "The engine serves from its first second whether or not the connection is up"
  (`remotecache.go:1-5`).

## 2. EXPORT

### 2.1 Who selects roots

The **service**. `Export{Roots []uint64, Outputs []ExportOutput}` names the engine's entries by number and,
separately, which parts' bytes it wants (`protocol.go:309-327`). The engine cannot volunteer a root. Its only
message about roots is `Ready`, and only for roots a previous export answered `busy` (`protocol.go:288-297`,
`engine/server/remote_cache_protocol.go:177-188`). The service learns what exists from telemetry
(`cmd/engine/remotecache.go:50-52`; `RemoteHolding` "as one of its call spans reports it",
`dagql/cache_remote_entries.go:87-137`). Its policy (which results, when) is not in this repo. The code only
shows that exports are asked for while sessions run and after they end, and that the engine holds its shutdown
open for them (`protocol.go:236-252`, `engine/server/remote_cache.go:328-389`).

**Missing for agent state:** an engine-side "export this root now" or "this root matters" signal. The capture
needs no change (`Cache.WithExportedValues` takes any roots); the gap is a protocol message plus service
behavior.

### 2.2 What closure is sent

`RemoteCacheAdapter.Export` holds each entry by number, builds
`ValueSelection{Roots, Outputs, LeaveOutOutputsOutsideClosure: true, Known}` and calls
`Cache.WithExportedValues` (`engine/server/remote_cache_protocol.go:108-228`, selection at `:171`).

The capture walks the **full transitive dependency closure** of each root: `holdTransferClosure` recurses over
`res.deps` (`dagql/cache_value_capture.go:169-362`; "A row's children here are its dependencies alone",
`:282-287`), and every dependency becomes a bundle row (`:1421-1430`). Each row carries its **record**: the
persisted envelope (payload) plus the **call frame** (`PersistedRecord{ResultID, Envelope, Call}`,
`dagql/cache_persistence_capture.go:372-377`). So the answer is: record + call frame + the whole dependency
closure. Not the root alone, and not payload references only.

Refinements:

- A row the recipient already knows goes as a held row with nothing below it, in a records-only export
  (`cache_value_capture.go:248-256, 1410-1419`). Known rows nothing stands on are dropped afterwards
  (`keepNeededRows`, `:1619-1625`).
- A record's references (children, call receiver and args) must be direct dependencies or carry a recipe ID,
  else the record is refused (`dagql/cache_value_codec.go:477-489`).
- Local storage links never travel: `rec.SnapshotLinks = nil` (`cache_value_codec.go:321`); a bundle with
  them is invalid (`:453-455`). Every extra digest travels (`:14-25`).

A root is **left out** (the others still go) when its closure reaches a row that:

- is still attaching dependencies → `busy` (`cache_value_capture.go:225-237`);
- has an evaluation in flight → `busy` (`cache_persistence_capture.go:242-265`);
- has no frame or is of type `Query` → refused (`cache_value_capture.go:238-241`);
- **is bound to its session** → refused: "A value bound to its session (BindToSession) is no use to another
  cache ... the roots that reach it stay here" (`:242-247`);
- has an expired expiry or retention edge → refused (`:321-325, 348-350`);
- cannot be encoded (section 4) → refused.

### 2.3 Lazy / unmaterialized results

Exportable as records. "A row being evaluated reports ErrPersistStateNotReady; unstarted work is encoded with
its original inputs" (`cache_persistence_capture.go:10-15`); the design agrees: "An unevaluated result can
also travel: it carries its original inputs and pending parts without invented output snapshots"
(`remote-cache-data-flows.md:21`). Bytes are exported only for parts whose state is `"completed"`
(`cache_value_capture.go:760-762`). The export never evaluates anything. The only exporter that evaluates
first is the image-bundle builder (`core/schema/engine_image_bundle.go:86-88`).

### 2.4 Outputs, layers, blobs

Bytes go only for parts the service selects. `OpenSelectedChains` (`cache_value_capture.go:724-865`):

- resolves the part's local snapshot (`GetBySnapshotID`, `:766`);
- opens an *export chain* with the existing snapshot export code (`snapshots.ExportChains`, `:813`): one
  layer per snapshot in the ancestry, "each is the diff of its snapshot against its parent's, compressed"
  (`engine/server/remote_cache_protocol.go:32-35`);
- sends a `File` part as a chain of its own holding just that file (`ExportFileChain`,
  `cache_value_capture.go:774-785, 835`);
- turns other complete parts of the closure whose snapshot a selected chain walked into *prefix* outputs
  naming the first N layers of that chain, with no extra upload (`cache_value_capture.go:1559-1615`).

Compression is zstd. Computed layers go as a "listing" plus per-file content blobs, "so the store keeps each
file's contents once" (`remote_cache_protocol.go:37-55`; bundle version 10, `cache_transfer_types.go:359-360`).
Small blobs are grouped into packs (`protocol.go:390-396`).

Digest stability: "A layer that already has a blob, such as a pulled image's, keeps it"
(`remote_cache_protocol.go:39-40`). Export registers the produced blob in the snapshot manager's indexes as
"reuse hints" (`internal-docs/cache_persistence.md:549-554`), and the export log counts `layers_reused`
against `layers_diffed` (`remote_cache_protocol.go:462-463`). So one engine re-exporting a snapshot reuses its
blob. I did **not** verify that two engines diffing equal trees get equal blob digests; the design says
identity must not rest on that ("A layer digest is not the existing tree-content digest",
`remote-cache-data-flows.md:19`).

## 3. MERGE / LOOKUP

### 3.1 What a miss sends, and when

A miss does **not** wait for the service: "The miss only queues the call: the lookup that missed never waits,
and the call runs as it would without the service" (`dagql/cache_remote_lookup.go:14-18`). The queued
`RemoteMiss` holds the recipe digest, up to 8 extra digests, the field name and the structural term (self
digest + input digests) (`:49-60`). Misses are batched (≤32 per lookup, 25 ms linger, 4 lookups in flight;
`protocol.go:578-584`, `remotecache.go:51-57`) and sent as `Lookup` (`engine/remotecache/lookup.go:45-57`).
Only digests are sent, never a recipe.

A miss is queued only if (`cache_remote_lookup.go:248-266`): a bridge is attached and lookups are on; the call
is telemetry-reported (`dagql/call_request.go:45-52`); it is not a list item; and it is not
`onlyItsSessionMatches()`, i.e. keyed per call/session/client with no extra digest
(`dagql/cache_call_scope.go:73-101`). Each recipe is asked once per connection (`cache_remote_lookup.go:141-151`).

**Consequence for the hypothesis.** "Resume looks the digest up: hit → no replay" cannot use `Lookup` as it
stands. The first lookup misses, the call replays locally, and the Cloud's value arrives later for other
callers. There is no "ask and wait" path. The path that puts values in the cache *before* they are asked for
is `Restore` (section 3.4).

### 3.2 What comes back

`LookedUp` only reports statuses (`unknown`, `notStored`, `deferred`); the values arrive "as ordinary merges"
(`protocol.go:586-632`). A `Merge` is a `ValueBundle` the Cloud cache builds with `StoredBundle`: "the records
of the roots' closure and outputs for its parts" (`dagql/cache_stored_bundle.go:19-23, 355`). Rows the Cloud
believes the engine holds go as held rows (`HeldBy`, `:75-99`).

### 3.3 What merging produces locally

From the `MergeValues` doc (`dagql/cache_value_merge.go:24-73`):

- It validates the whole bundle, derives each record's identity in a private cache, then in one hold of the
  graph lock decides every record by its recipe's current entry: none → a new entry stores the record; an
  unexpired value → kept ("the same recipe means an interchangeable value"); expired → replaced.
- "Unexpired roots are retained": each gets a retention (persisted) edge (`:3211-3219`).
- "An engine admits the bundle's parts as offers": **the merge downloads no bytes**.
- Payloads are checked lazily at first use; one that fails is taken back and "a lookup that chose it misses
  instead" (`dagql/cache_merge_first_use.go:15-19, 47-51`).

So a merged root **is a completed result, usable without re-running its producers**: the next lookup of its
recipe, or of an equivalent digest or term, hits it. It needs its dependency rows and gets them: they are in
the same bundle, or are held rows resolved against entries the engine already has (`:54-62`). If a held row
is stale the engine answers `Stale`, commits nothing, and the service resends in full (`protocol.go:450-454`).

It may still need, locally: a session-resource binding if its closure requires one (section 4.2), and the
schema to decode an object payload at first use (`ModuleObject` needs its module;
`internal-docs/cache_persistence.md:655-664`).

### 3.4 How snapshot bytes arrive

Lazily, with optional prefetch:

- **On demand.** A read of a part with an offer downloads and installs the chain; if the download cannot
  supply it, the row's recorded lazy operation runs instead ("tries its supplied remote chain, then executes
  the original computation", `remote-cache-data-flows.md:9`; `remote-cache-acquisition.md:5-13`). A metadata
  read downloads nothing.
- **Prefetch.** Accepted offers queue in a prefetcher with small and large lanes
  (`dagql/cache_part_prefetch.go:22-58`).
- **Planned fetch.** A set-file part can list parts "that the set's runs read" (`SetFilePart.Fetch`,
  `protocol/setfile.go:62-74`). After merging it the engine calls `PlanPartFetch`, which "downloads the
  part's content and unpacks it ahead of its first use" and "never blocks on the fetch"
  (`dagql/cache_part_plan.go:11-38`, `engine/remotecache/restore.go:721`).
- **Renewal** when a URL has expired (section 1).

`Restore` is the bulk path (`protocol.go:634-670`, `engine/remotecache/restore.go`). The service names set
files; the engine GETs them, decodes and checks parts ahead (`CheckRestoreValues`), and merges each through
the same commit as a `Merge` (`RestoreCheckedValues`), with two extras: the commit holds every entry it lands
on until release, and roots listed `Unretained` get no retention edge
(`cache_value_merge.go:97-113, 164-191, 232-249`). Set files are chosen by the *claim* the session connected
under (section 5).

## 4. Which types transfer; session resources

### 4.1 Types

Three gates, in order:

1. **Encodable at all.** The capture uses the same encoder as SQLite persistence
   (`DefaultPersistedSelfCodec.EncodeResult`, `cache_persistence_capture.go:343-361`). An object whose Go type
   does not implement `PersistedObject` fails with "type %q does not implement persisted object encoding"
   (`dagql/cache_persistence_self.go:268-271`); it also needs a registered family (`:273-276`).
2. **Transfer codec if it owns snapshots.** A family with no `Transfer` codec whose payload has snapshot
   links fails with "storage codec has no transfer implementation"; with no links its payload is copied as is
   (`dagql/cache_value_codec.go:309-318`).
3. **Not session-bound** (section 2.2).

Family inventory at base (`core/persisted_families.go:12-83`):

| Type | Family | Transfer codec | Verdict |
|---|---|---|---|
| Directory, File, Container | yes | `foreignFamilyCodec` (`:14-16`) | transfers, with parts |
| CacheVolume, ClientFilesyncMirror, RemoteGitMirror, ModuleSource, HTTPState | yes | yes (`:21-23, 27, 45`) | transfers |
| GitRepository, GitRef, GitCommit, GitBundle | yes (`:40-44`) | no | record transfers if its own payload has no snapshot links; children go as dependency rows |
| Changeset | yes (`:46`) | no | same rule |
| Workspace, WorkspaceGit, Artifacts, Check, Expertise | yes (`:29-37`) | no | same rule |
| Module, ModuleObject | yes (`:26, 28`) | no | same rule; decode needs the module's schema |
| Secret, Socket | yes, no references (`:19-20`) | no | payload is handle + name only (`core/secret.go:56-68`); see 4.2 |
| Service, Volume | yes (`:17-18`) | no | same rule |
| LLMContent, LLMVariable, LLMTokenUsage, Prompt | yes (`:78-82`) | no | plain data |
| **LLM** | **none** | n/a | **not encodable: root refused** |
| **Agent** | **none** | n/a | **not encodable: root refused** |

The "same rule" rows state the rule. I did not check type by type which of those families own snapshot links
directly. A search finds no `EncodePersistedObject` on `*LLM` or `*Agent` in `core/`, and base
`core/schema/llm.go:36-94` declares the LLM fields as plain `dagql.Func` with no `IsPersistable`. So at base
an `LLM` result is neither saved to SQLite nor exportable. **This is the first real gap for the hypothesis.**

### 4.2 Session resources (secrets, sockets)

- A handle-bearing value is encoded with its `SessionResourceHandle` in the envelope
  (`cache_persistence_self.go:80, 240-244, 296-303`). Plaintext is never in the payload
  (`core/secret.go:56-68`).
- Such rows **are exported**. Nothing in the capture refuses a row for having a handle; the export even lists
  the rows needing session resources as owners of each part offer (`cache_value_capture.go:1446-1487`).
- On merge the engine restores the handle onto the entry and recomputes the transitive requirement set
  (`cache_value_merge.go:1111, 3199-3206`).
- **Hit rule:** a lookup refuses "to serve a result whose required session resources the session has not
  bound" (`dagql/cache_persistence_resolver.go:14-19`). So: exported, but hit only by a session that binds
  the same handle. Use resolves the handle through the session's bindings (`core/secret.go:84-115`).
- **Never exported:** values *bound to their session* (`boundSession`), a different and stronger mark
  (`cache_persistence_self.go:50-55`, `cache_value_capture.go:242-247`).

## 5. Retention and pinning

- **Entry expiry** (`TransferredValue.ExpiresAtUnix`) is the entry's own TTL in its cache. **Root expiry**
  (`TransferredRoot.ExpiresAtUnix`) on an export is the engine's retention-edge expiry if the root has one,
  else the entry's (`cache_value_capture.go:344-350`).
- **On merge** every unexpired root is retained until the root's `ExpiresAtUnix`
  (`cache_value_merge.go:3211-3219`); the reply lists `RetainedRoot{ExpiresAtUnix}`, 0 meaning never
  (`protocol.go:473-478`).
- **Unretained** roots are "the merging caller's choice, never a bundle's: nothing an engine sends says it"
  (`cache_value_merge.go:232-249`).
- **Cloud side.** A value "stays as long as any engine holds its recipe", but a prune treats holdings as
  owning nothing and drops from stored roots (`dagql/cache_stored_prune.go:14-29`). The planner's size and
  age policy, and any TTL numbers, are in the service.
- **Renewal** in this protocol renews *download addresses*, not retention (`protocol.go:560-576`).

**Can an engine ask for a root to stay pinned?** No message does that. The only lever visible here is
indirect: an export carries the engine's own retention expiry for the root, and the Cloud's merge retains
unexpired roots as stored roots unless the service marks them unretained. Whether the service honors that
against its prune is not determinable from this repo.

**Named root sets.** One kind exists: a Cloud *check's set*. Set-file headers name
`Workspace/Module/Check/Line` (`protocol/setfile.go:42-49`). Sessions connect under a claim ID
(`DAGGER_CLOUD_CLAIM_ID`, `engine/client/client.go:89-92, 2292-2296`; `engine/server/session.go:82-84`), the
engine reports claims (`protocol.go:263-283`), and the service answers with `Restore` of "published files of
its claims' sets" (`protocol.go:634`). The service builds the set from what the check's runs used. There is
no engine-named set ("this trace's agent state") and no engine-chosen TTL. Still, this is the nearest existing
shape to "resume this session elsewhere": a named set merged at session start, keyed by check, not by trace.

## 6. Identity

Recipe, content and structure. The Cloud keeps one entry per **recipe digest** of the stored call frame
(`cache_remote_entries.go:18-22`). A lookup tries the recipe, then extra digests (content digests among
them), then the term (`protocol.go:594-605`). A merge teaches every target the record's identity, so the
receiver's own e-graph relates it to equivalent calls (`cache_value_merge.go:45-47`); class numbers do not
travel (`remote-cache-data-flows.md:7`).

Would the digest of an agent's committed `LLM` step be a usable key on another engine?

1. **The result cannot be stored at all** (section 4.1). Moot until fixed.
2. **Session-keyed links in the chain.** A call keyed per call/session/client "names that key in its recipe
   and in its term, so no other session can have it by either, and no other engine"
   (`cache_remote_lookup.go:242-247`). Workspace fields are widely per-client
   (`core/schema/workspace.go:62, 72, 125, 376-634`); module functions add `PerSessionInput` or
   `PerCallInput` by cache policy, and always the engine's default platform (`core/modfunc.go:144-162`); many
   agent fields are `DoNotCache` (`core/schema/agent.go:38-197`). A chain with such a link, re-derived in a
   new session, gets a different recipe.
3. **Loading an ID is not re-deriving it.** The hypothesis loads a known ID, and the recipe digest is what an
   ID carries. A stored entry of that recipe hits however it was keyed, subject to the session-resource rule.
   I did not trace the ID-load path end to end to confirm there is no further session check for per-client
   recipes; the only one I found is the required-resources check (`cache_persistence_resolver.go:14-19`).
4. **Secret handles.** A hit requires the new session to bind every required handle. I did not read how
   handles are derived. If from plaintext, as the brief says, the resuming machine must present the same
   plaintext or the lookup refuses.
5. **Module identity.** Not examined in depth: I did not verify what workspace configuration contributes to
   a module function's recipe.

Net: lookup by ID is plausible; lookup by re-derivation is not, for anything downstream of per-client or
per-session calls.

## 7. LOCAL REUSE

### 7.1 What exists

- **No service implementation, dev server or file adapter.** Tests fake the engine's side
  (`engine/remotecache/session_test.go:123`) and script the connection.
- **The Cloud's cache is here:** `NewCache(..., WithBlobStore())`; tests wire an engine cache to it directly
  (`engine/server/remote_cache_reexport_test.go:113-203`).
- **Cache-to-cache transfer with no service** is exercised by tests: `a.WithExportedValues(...)` then
  `b.MergeValues(ctx, CloudCacheID, bundle)` (`core/http_lazy_test.go:277-281`,
  `core/git_sparse_tree_test.go:55-61`, `core/value_transfer_chain_test.go:61-89`), including save and
  restart of the receiver (`core/value_transfer_restart_test.go:28-37`).
- **Set-file encode/decode** is a pure library: `EncodeSetFilePart`, `WriteSetFile`, `ReadSetFile`,
  `DecodeSetFilePart` (`protocol/setfile.go:87-170`). The engine only reads; the writer exists for the
  service and tests.
- **A complete local-disk export and merge already ships: "engine image entries".** This is the closest
  thing to the tempting idea, and it is real:
  - *Export.* `Cache.ExportImageBundle(ctx, outputs, cfg, epoch, w)` runs `WithExportedValues` with
    `EveryRoot: true`, retries while rows are busy, and writes the bundle then each blob through an
    `ImageBundleWriter` (`dagql/cache_image_content.go:327-399`). The schema field
    `_engineImageBundle(results: [ID!]!)` loads IDs, evaluates them, and writes `bundle.json` plus
    `blobs/<alg>/<hex>` into a directory (`core/schema/engine_image_bundle.go:23-150`, `host.go:79`).
  - *Addresses.* Blobs are named `dagger-image:<digest>`, never by path, and read through a confined
    `os.Root` (`cache_image_content.go:27-51, 166-231`).
  - *Merge.* At engine start `mergeImageBundle` reads `bundle.json`, checks every blob is present at its
    size, calls `SetImageContent(dir)` and `MergeValues(ctx, ImageCacheID, bundle)`; a failure is logged and
    the engine starts without the entries (`engine/server/image_entries.go:19-101`).
  - *Bytes are lazy:* "the blobs of its parts, which the cache reads from dir when a part is first used"
    (`image_entries.go:44-47`).

### 7.2 How much of "export to local disk, merge back after a crash" is assembled

Assembled today, for Directory, File, Container and Git ModuleSource results: capture of an arbitrary root
set into a bundle; layer diff and blob production; a directory blob store; an integrity check; merge into an
empty cache at start; lazy unpack. It is crash-independent by construction: bundle and blobs are plain files
outside the snapshotter and SQLite, so the "unclean → wipe" rule (7.3) does not touch them.

Missing, roughly by size:

1. **A third sender kind.** `ImageCacheID` semantics are wrong for agent state. An image entry is never
   exported to the Cloud (`ErrFromImage`, `cache_image_content.go:240-244`;
   `remote_cache_protocol.go:142-143`), never pruned (`image_entries.go:146-147`), takes no Cloud part
   (`cache_image_content.go:267-273`), has its expiries dropped on merge (`image_entries.go:47-49`), and the
   content root can be set **once** (`cache_image_content.go:141-151`). `checkSenderAddresses` hard-codes two
   senders (`:90-103`) and Cloud offers must be http/https (`cache_part_content.go:190-191`). A "local store"
   sender needs its own address scheme, an addable content root, prunable retention and exportability. The
   image special case is spread over about 30 non-test sites in 10 `dagql/cache_*.go` files.
2. **Encoders for the agent's own types** (section 4.1). The image exporter itself accepts only four types
   (`engine_image_bundle.go:68-84`).
3. **Incremental writes.** `ExportImageBundle` passes no `Known`, so every export re-sends the full closure
   and rewrites one `bundle.json`. The format supports increments: held rows, and set-file segments where a
   later one "carries only the records that changed or are new" and later parts name earlier parts' records
   as held rows (`protocol.go:658-665`, `cache_value_merge.go:107-111`). But `KnownRows` is in memory and per
   connection (`cache_known_rows.go:5-15`), and the segment reader (`engine/remotecache/restore.go`) is
   welded to the service session and HTTP GET (`remotecache.go:220, 242`). The dagql entry points
   `CheckRestoreValues`/`RestoreCheckedValues` are callable directly but hard-code `cloudCacheID`
   (`cache_value_merge.go:154-157, 179`).
4. **A trigger at agent commit**, with a durability point (fsync, atomic rename). Nothing in the runtime
   calls an export today: "built for the image's build, and nothing in the engine's runtime calls it"
   (`cache_image_content.go:348-349`).
5. **A root index.** After a merge the roots are ordinary retained entries; resume must find "the head of
   session X". None exists; the ID itself can be the key (section 6).
6. **GC** of segments and blobs when a session is dropped or rewound. None exists; image dirs are immutable.
7. **Byte cost.** Each exported part is diffed and written as a layer blob beside the live snapshot: bytes
   stored twice locally, plus diff CPU per step.

### 7.3 The alternative: crash-safe SQLite for selected roots

Today the engine's store is a clean-shutdown checkpoint: no runtime writes, `synchronous=OFF`, wiped if
`clean_shutdown != 1` (`internal-docs/cache_persistence.md:39-41, 75-90, 101-111, 193-206`). The code states
why: "An engine wipes its store after a stop that was not clean, because its snapshots may no longer match
it" (base `dagql/cache.go:600-601`), and the server then also wipes worker/containerd state, "because those
snapshots and content are only meaningful if the dagql graph that owns them is trusted"
(`cache_persistence.md:92-99, 170-172`).

One thing points the other way: the **blob-backed (Cloud) cache already is crash-safe on the same schema**.
`Cache.Checkpoint` saves while running, in one transaction, then truncates the WAL
(`dagql/cache_persistence_worker.go:17-59`). That store uses `synchronous=NORMAL` (base
`dagql/cache.go:2597-2607`), is never marked dirty and "restores the last save however its process ended, a
crash included" (base `dagql/cache.go:600-606, 684-698`). Saves are incremental: only rows whose fingerprint
moved are written (`cache_persistence.md:708-735`). It is restricted to the Cloud cache for two stated
reasons: it "has no snapshots", and "it never decodes a value, so its save copies stored records as they are"
(`cache_persistence_worker.go:23-25`).

Doing the same on an engine for selected roots needs:

- a live save of *decoded* values. The shutdown save assumes quiescence ("`snapshotPersistState` is not a
  ready-made live-export API", `hack/designs/remote-cache/live-cache-descriptions.md:11`). The live capture
  that does exist is the transfer capture, `WithExportedValues`;
- snapshot durability and agreement. Saved rows name snapshots by local ref key, so after a crash the
  snapshotter, containerd metadata, owner leases and saved rows must agree for the selected closure while
  everything else is discarded. Today the answer to any doubt is to wipe both;
- a partial-trust startup: import only the durable roots, reconcile leases for only those, wipe the rest.
  Startup lease reconciliation is all-or-nothing over the imported graph (`cache_persistence.md:593-613`).

### 7.4 Honest comparison

| | Bundle + blobs on disk (image-entries shape) | Crash-safe SQLite for selected roots |
|---|---|---|
| Reuses | live capture, layer export, blob dir, merge, lazy unpack: all exist and are tested | schema, incremental save, `Checkpoint`: exist, proven only without snapshots |
| Crash story | independent of snapshotter and SQLite state; survives the existing wipe | must weaken "unclean → wipe everything", the engine's core safety rule |
| Same format as Cloud | yes: `ValueBundle` + layer blobs are what an export sends | no: local row IDs and ref keys ("not a portable interchange format", `cache_persistence.md:391-397`) |
| Byte cost | every part stored twice, plus a diff per step | none extra |
| New code | a sender kind, incremental segments, trigger, GC, encoders | live decoded save, partial import, snapshot/lease reconciliation, encoders |
| Blast radius | additive, off the hot path | startup and shutdown invariants of every engine |

The bundle route looks **safer and smaller in risk**, and only it yields the Cloud format for free. It is
**not** smaller in bytes or CPU: the double storage and per-step diff are real. The SQLite route is cheaper
at steady state but attacks the one invariant the persistence doc is built around. Neither is "point the
existing machinery at local disk". The image path proves the shape works, but its semantics (immutable,
unprunable, unexportable, one content root, full rewrite) are the opposite of a session journal on all five.

## 8. Compatibility

- `ValueBundleVersion = 13`: "the version of the bundles an engine of this source writes, and the only one it
  merges: a merge refuses a bundle of any other" (`cache_transfer_types.go:352-368`). Enforced in
  `checkValueBundle`: `unsupported value bundle version %d` (`dagql/cache_value_import.go:108-111`).
- Set files carry the version in the header; the engine refuses the whole file before decoding any part
  (`protocol/setfile.go:35-37`, `engine/remotecache/restore.go:513-530`). The refusal is reported in
  `Restored.Error`; "Nothing in a restore fails it" (`protocol.go:642-645`).
- Inside each record: `persistedResultEnvelopeVersion = 5`, "older versions are never read"
  (`cache_persistence_self.go:24-34`, `cache_value_codec.go:549-552`). Every object payload is tied to its
  family codec's current JSON shape, checked by `ValidateForeign` (`cache_transfer_types.go:370-384`). I
  found no per-family version field.
- A merged record whose payload fails at first use is dropped and the lookup misses
  (`cache_merge_first_use.go:15-19`).
- The wire protocol is a shared Go package: "Both sides import it, so a change to the wire format fails to
  build on the other side" (`protocol.go:1-4`). Hello sends `EngineVersion` (`:185-190`); how the service
  uses it is not visible.
- Local SQLite: `cachePersistenceSchemaVersion = "27"`, mismatch → wipe (base `dagql/cache.go:245, 589-598`).

A mismatch therefore means **refused → miss → recompute**, never a partial read. For agent state that is a
cliff: an engine upgrade that bumps the bundle version or changes a payload shape makes every stored session
unresumable by hit, leaving only recipe replay. Image entries avoid this by being rebuilt with each image.

## 9. Cost

Per export (`cache_value_capture.go`; log attributes at `engine/server/remote_cache_protocol.go:393-477`):

1. **Walk** of the closure under the graph lock *for writing*, "which blocks lookups and installs meanwhile"
   (`:198-201`, `:986-988`). Proportional to closure rows, not to what is new. Known rows stop the walk below
   them only in records-only exports (`:163-166, 172-174`).
2. **Copy** each new row's record: encode the live value, or copy the stored envelope
   (`cache_persistence_capture.go:343-361`).
3. **Bundle** checks, which may loop extra passes (`:1295-1307, 1349-1389`).
4. **Chains**, only if parts are selected: snapshot diff + zstd, 4 layers at once, gated across exports
   (`remote_cache_protocol.go:32-55`).
5. JSON bundle over the WebSocket, the Cloud's merge, the `Upload` reply, then the PUTs.

Limits: 4 exports with outputs plus 1 records-only in flight (`remotecache.go:35-43`, `session.go:442-449`);
16 concurrent PUTs; 64 MiB per message. A capture never waits: it skips busy roots and the service asks again
(`cache_value_capture.go:1267-1272`).

Steady-state overhead with the integration on: one WebSocket probed every 15 s (`protocol.go:33-39`),
cache-event telemetry for every reported call, miss queueing, and a shutdown that waits for exports with a
30 s reserve (`engine/server/remote_cache.go:35-39`).

**Export a small root after every agent step?** The format is built for it: with known rows a step's export
carries only the new rows plus held rows, and a records-only export "opens no chain and diffs no layer"
(`remotecache.go:38-43`). Concerns:

- The write-locked walk is O(closure) per export unless the head's parent is a known row. An LLM value's
  closure grows with the conversation, so the held-row cutoff is essential, and it exists only per service
  connection.
- A step that changed the filesystem needs a layer diff. Cost follows the delta if the snapshot chain is
  incremental; I did not verify how an agent workspace's snapshots are layered.
- A step's root is often busy (evaluation in flight, attaching) at the moment it commits. The capture's
  answer is to skip and be asked again, which suits asynchronous write-behind and does not suit "durable
  before acknowledging the step".
- Nothing here is acknowledged to the caller. Write-behind yes; write-ahead no.

## 10. What the failed experiment added, and which base gap each worked around

**`ExportMaterializedGraph` / `ImportMaterializedGraph`** (`dagql/cache_materialized_graph.go:151-155,
305-309`). Exports a caller-owned object and only the references its payload visitor declares, under an
allow-list policy (`:18-25`), with *no recorded calls*: "A materialized graph has no recorded calls, not even
a root recipe. It is deliberately not mergeable as evidence that any call returned a value" (`:27-31`). Gaps
behind it: (a) base export sends the whole dependency closure with call frames, which drags in session-bound
and per-client producers and gets the root refused (section 2.2); (b) LLM and agent types have no encoder
(section 4.1), hence the experiment's own `core.checkpoint.*` families (`core/checkpoint_value.go:174`).
**Gap (b) is real.** Gap (a) is real as a symptom, but the workaround discards what the hypothesis depends
on: a value without a recipe cannot be a cache hit for a call. It is a second serialization format in
`ValueBundle`'s clothes.

**`ExportSnapshotValue` / `ExportDetachedSnapshotValue` / `ImportSnapshotValue`**
(`dagql/cache_snapshot_value.go:22-31, 67-72, 144-151`). Exports one completed, dependency-free directory as
a standalone bundle with uncompressed layers into a caller's CAS, and imports it by digest from "an
independently authorized manifest" without teaching a recipe or merging a row; it accepts only a "direct,
self-contained subset" (`:190-193`). Gaps behind it: no engine-initiated export, no local blob sink other
than the image writer, no export of bytes without the producing closure, and no local import other than an
`ImageCacheID` merge at start (section 7.2 item 1). **Those gaps are real.** Base already has the general
mechanism (`ExportImageBundle` + `MergeValues`); the experiment forked a narrower parallel one instead of
generalizing the sender.

**Detached frames and synthetic names** (`materializedFrame`, `cache_materialized_graph.go:27-31`;
`ExportDetachedSnapshotValue` "without installing an owning cache row or session claim"). Base requires
every transferred row to have a real frame (`cache_value_capture.go:238-241`, `cache_value_codec.go:443-449`).
The experiment needed values that exist outside the call graph. That is a gap only if you want recipe-less
values; under the hypothesis you do not.

**Session-resource staging** (`dagql/session_resource_stage.go:64-79`; `RequiredSessionResources`, `:10-13`).
An all-or-nothing group of resource bindings for a private initializer, plus a read of a result's transitive
requirements. Gap behind it: on resume, a restored value's required handles must be bound in the new session
*before* it can be served (`cache_persistence_resolver.go:14-19`), and base offers only one-at-a-time
`BindSessionResource` (`dagql/cache.go:1020`, HEAD numbering) with no way to ask what a result needs.
**This gap is real** for any resume design: something must re-supply credentials and learn which ones.

**`ProtoAnchor`** (`dagql/cache_proto_anchor.go:8-15`). An owner edge that is neither a session's nor a
dependency, reusing the persisted-edge table, with the honest note that it is "only as durable as the
in-memory cache". Gap behind it: the only session-independent retention is `IsPersistable` on a field
definition, or a merge's root retention; no API retains an arbitrary result past its session. **Real, and
small:** `persistedEdge` already has `expiresAtUnix` and `unpruneable` (base `dagql/cache.go:196-201`).

**`engine/agentcheckpoint/store.go`** (+497) and the `core/checkpoint_*` manifest and receipt files: a
separate on-disk store and format, i.e. the "new subsystem" the owner wants to avoid. Not studied further.

## 11. Feasibility summary

### (a) Cloud sync path for agent state: plausible, with protocol work

The data model fits: a recipe-keyed record with its dependency closure, held-row increments, lazy bytes,
retention edges with expiry, and a named-set restore path that populates a cache at session start. Missing:

1. Encoders (and transfer codecs where they own snapshots) for `LLM` and whatever else sits in the committed
   value's closure.
2. A closure free of session-bound rows, or a rule that lets them travel.
3. An engine → service way to nominate a root and its TTL (a new message or telemetry attribute), and service
   policy to keep it.
4. A resume-time fetch that *waits*: a `Restore` keyed by session or trace instead of by check claim, or a
   synchronous lookup. Today a miss replays.
5. Session-resource rebinding on the resuming machine.

### (b) Local crash-safe store: the shape exists, the semantics do not

`ExportImageBundle` → a directory of `bundle.json` + blobs → `MergeValues` at start is a working local
instance of the transfer machinery, and it survives the unclean-shutdown wipe because it lives outside it.
But it is immutable, unprunable, unexportable, bound to one content root and rewritten whole. Making it a
session journal needs: a "local" sender kind distinct from image and Cloud; incremental segments with a
durable known-rows record; a trigger with a durability point; GC; and items 1 and 2 above. It is real enough
to build on, not real enough to just point at disk.

### Top 5 risks

1. **Session-bound closure.** If the committed LLM value depends, through any row, on a `boundSession` value,
   base refuses the root (`cache_value_capture.go:242-247`), and per-client or per-session recipes defeat
   re-derived lookups elsewhere (section 6). Which rows of an agent's closure are bound was not measured, and
   it decides everything.
2. **Version cliff.** One bundle version, no migration, refusal means miss (section 8). Stored sessions die
   on engine upgrade unless recipe replay is always viable, and replay is the cost the cache exists to avoid.
3. **Asynchrony.** Export is service-pulled and skips busy roots; lookup never waits. "Durable after each
   step" and "hit on resume" both need synchronous edges the design deliberately lacks.
4. **Cost of bytes.** Local bundle storage doubles workspace bytes and adds a diff per filesystem-changing
   step; the closure walk holds the graph write lock (section 9).
5. **Secrets.** A hit needs the same handles bound; a restored record carries handles, never plaintext. If
   handles are not reproducible across machines the Cloud path misses by rule
   (`cache_persistence_resolver.go:14-19`).

## 12. Not determined

- The service (not in this repo): root selection, retention and TTL policy, prune thresholds, set-file
  construction, use of `EngineVersion`, and whether an exported root expiry pins against its prune.
- Whether layer blob digests are reproducible across engines.
- The ID-load path's session checks for per-client recipes, and how secret handles are derived (section 6).
- Which non-Transfer families own snapshot links directly (section 4.1).
- How an agent workspace's snapshots are layered, hence the real per-step diff cost.
- Nothing here was executed: behavior is as read, not as observed.
