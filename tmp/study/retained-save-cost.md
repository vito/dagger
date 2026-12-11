# How delicate is B? (make the retained save stop re-encoding records that cannot have changed)

Study at `vito/dagger:tmp/agent-sessions-module-identity` @ 55aacdb. Every
claim is marked **V** (verified: I read the lines or ran it), **I** (inferred),
or **U** (unknown).

## One-line answer

B is two different jobs. **Half of it is not delicate at all** (the call
frame: ~43% of a save, and most of what the save does under the graph lock).
**The other half is exactly as delicate as "does any value change itself in
place after it is published without telling its entry"**, and today nothing
in the cache can answer that: I found one value that does (the conversation
itself, `LLM`), three that tell (File, Directory, Container, through a
counter megamerge already has), and about 70 I could not audit. The engine
can answer it for us for free, because today's save already computes both
sides of the question; it just does not log the disagreement.

## 1. How a save decides today (one entry)

```
SaveRetained() request (agent commit core/agent_retain.go:185; retention edge gone cache.go:2361)
        |
        v  saveRetained  cache_retained_store.go:301
+-------------------------- graph READ lock, ONE hold (:384-388) ---------------------------+
| readRetainedLocked :401   walk the closure of retained roots, sort ids                    |
|   readEntryLocked  cache_persistence_walk.go:301, for EVERY entry of the closure:         |
|                                                                                           |
|   frame too large?  savedInlineCallBytes(frame) :335        <-- walks the frame, every save|
|   prev = rs.kept[id]  (keptEntry, cache_persistence_kept.go:95)  <-- what the DB holds     |
|                                                                                           |
|   fingerprint now            compare with prev          detects                           |
|   -------------------------  -----------------------    --------------------------------- |
|   row     (:428-442)         next.row != prev.row       expiry, last use, description...  |
|   deps    (:351-356)         next.deps                  dependency rows                   |
|   classes (:362-374)         next.classes               output classes (as roots)         |
|   calls   (:379-384)         next.calls                 kept calls                        |
|   taught  (:389-396)         next.taught                taught digests                    |
|   edge    (:401-411)         next.edge                  stored-root edge                  |
|   recordInputs (:445)        next.recordInputs          persistDeclined, run, offers,     |
|                                                         held deps                         |
|   recordWrites (:448)        next.recordWrites          every payloadMu write, frame      |
|                                                         stored/dropped, stored parts      |
|                                                         (recordLock, kept.go:41-62)       |
|                                                                                           |
|   live := no stored envelope && has a value (:452)                                        |
|   write the record if  !held || live || recordWrites moved || recordInputs moved  (:463)  |
|                                 ^^^^                                                      |
|                                 +-- THIS is the cost: every live value, every save        |
|   if so: result.frame = frame.clone()  (:523)     <-- frame clone #1, under the lock      |
+-------------------------------------------------------------------------------------------+
        |
        v  assemble (:949, no lock): closure, next kept table, list of results to write
        v  applyPersistStateSnapshot  cache_persistence_worker.go:350, record loop :470-530
   for each result marked persistWriteRecord:
     encodePersistedResultRow :224
       persistResultEnvelope :685   -> EncodeResult(live value)       <-- value
       json.Marshal(envelope) :247                                     <-- value
       frame.savedForm :258         -> clone #2, encode ID, decode it,  <-- frame only
                                       compare (saved_form.go:203,272)
       json.Marshal(frame) :262, string copy :266                      <-- frame only
       checkSavedRecord :282,:304   -> VisitEncodedReferences
            visitPersistedEnvelope (codec.go:735)                      <-- value
            frame clone #3 + walk (codec.go:746-747)                   <-- frame only
     record = print(print(frameJSON), print(payload), links) :506 (kept.go:175-183)
     write the row only if record != prev.record :508     <-- the compare that makes it safe
```

What each stamp is for:

| name | what it is | on an engine? |
|---|---|---|
| `keptEntry` (kept.go:95) | per entry, the fingerprints of what the DB holds | V yes; `rs.kept` for the retained store (retained_store.go:81,350) |
| `recordWrites` | count of writes to the record under the entry's payload lock | V yes |
| `recordInputs` | print of the entry's own fields the envelope takes | V yes |
| `record` | print of the encoded bytes (frame JSON, payload, links) | V yes, but only known after encoding |
| `changedAt` / `ChangeStamp` / `c.writes` | "changed since write N", for stored bundles | V **no**: stamped only when `c.changes != nil` (change_marks.go:488), set only for a blob-backed cache (cache_stored_parts.go:25). On an engine the column is constant. |
| `persistNotes` | entries writers changed *while a save reads in pieces* | V only during the store's own piecewise read (walk.go:83-88, :766) |
| `persistPrints` / `rd.prints` | test-only copy of the prints, to check that writers note (walk.go:157-159, :226, :830-836) | V tests only |

`snapshotRetained` sets `rd.prints = nil` (:381) because prints check the
writers' notes, and the retained save takes no notes: it reads everything in
one hold. So the prints give the store's own save nothing in production. What
the store's own save has and the retained save lacks is the **piecewise
read**: 10 ms holds with notes to catch up (walk.go:13-36, `readStore` :752).
The retained save holds the lock for its whole read (section 5).

## 2. "A live value can change inside itself": every way I found

A record's bytes come from four places. The first three are covered today;
the fourth is the whole question.

| # | what changes | where | does the cache hear? |
|---|---|---|---|
| 1 | the entry's payload is replaced (decode installs a value, a part is installed, a merge replaces it), snapshot owner links change | under `payloadMu` (e.g. cache.go:4422-4434 `storeSnapshotOwnerLinks`, cache_part_install.go:530-558, cache_current_entry.go:172-197) | V yes: `recordWrites` (every `payloadMu.Unlock` counts, kept.go:53-57) |
| 2 | the frame is replaced (taught content digest, merged frame bound) | `storeResultCall` cache.go:4266-4281 (callers clone first: cache_egraph.go:1710,1740; cache_value_merge.go:3929-3940) | V yes: `recordWrites` (`noteWrite` :4279) |
| 3 | pending offers, held deps, run, persistDeclined; stored parts | entry fields under the graph lock; `changeStoredPartsLocked` cache_pool_measure.go:202 | V yes: `recordInputs` print (kept.go:199); `recordWrites` |
| 4a | a lazy File / Directory finishes evaluating, or gets its path/snapshot set: form flips from "lazy" to "snapshot", a snapshot link appears (core/directory.go:332-364) | in the value, under its own `outputMu` (core/filesystem_output.go:71-96, :204-219, :264-279; core/part_store.go:223-231) | V the value counts it: `OutputRev++` at each of those sites, read through `dagql.PersistedOutputVersion` (dagql/cache_output_revision.go:14). **The save does not read it.** I: when the evaluation ran through the cache, the lease sync after it also moves `recordWrites` (cache.go:6990 -> cache_lease_part_sync.go:88 -> cache.go:4426-4427) |
| 4b | a lazy Container group finishes, or a part is acquired | `LazyState.outputRevision` (core/lazy_state.go:184-262), `acquiredOutput` view (core/part_store.go:339-353) | V same counter, same interface |
| 4c | a conversation's tool bindings change in place: a lazily bound tool is loaded (`boundTools[i].object = obj`, core/llm_object_tools.go:240), a tool is rebound to its new state (:385-386), attach rewraps it (core/llm.go:1365) | in the value, under `MCP.mu` | V **no stamp of any kind**. The encoder reads these under that mutex (core/llm_persist.go:149-151, :190-209). U whether these writes ever land on a value that is already published, or only on a step's private copy (the comment at llm_object_tools.go:216-220 says the latter for the load) |
| 4d | a conversation is encoded *as a difference from its receiver's value*: shared message prefix, "same tools as base" (core/llm_persist.go:153-174, `enc.ReceiverValue` dagql/cache_persistence_codec.go:85-98) | another entry's value | V **no**: this record's bytes depend on another entry's state (is the receiver decoded yet? are its tools the same?). I: both encodings describe the same value, so a stale one is still right |
| 4e | the frame's content-preferred digest is computed after the frame was saved; a clone then carries it and the JSON grows a field (result_call_frame.go:327-332, :363, :1125, :1222) | set-once memo on the frame | V no. Same gap exists today for records held encoded (they are not re-encoded when only this moves) |
| 4f | list values: an item with its own row is only named (cache_persistence_self.go:253-260); an inline item is encoded with the list, so it inherits 4a-4c | | V as its item's type |
| 4g | scalars, absent values | Go values, no interior | V cannot change |
| 4h | the other ~70 `EncodePersistedObject` types in core (ModuleObject, Module, ModuleSource, Workspace, Service, Git*, typedefs, ...) | | **U: not audited.** V only File, Directory and Container have a lazy body (`LazyEvalFunc`: core/file.go:137, directory.go:156, container.go:1181) and only they implement `PersistedOutputVersion`. dagql's convention is that every other value is fixed once published; nothing enforces it, and 4c shows it is not always so |

**Is there one choke point?** No. Rows 1-3 pass the entry's payload lock or
the graph lock, and the save sees them. Row 4 is written inside core values
under their own locks. For three types megamerge already built the choke
point (`OutputRevision`: "Publish the revision before completion permits
readers to bypass the body latch. Nothing belonging to this body changes
after completion", core/lazy_state.go:192-193) and trusts it elsewhere: a
capture is kept "once per revision of the row's value" and reused while
`completePartsStamp.current` holds (dagql/cache_part_gate.go:86-116), and a
capture is refused if the revision moved under it
(dagql/cache_output_revision.go:41-52). For every other type the cache
cannot see a change, and the existing code's answer to that is exactly the
`live ||` in the diagram.

## 3. What depends only on things that cannot change

The frame. `entryFrame`'s contract: "Both are replaced, never changed in
place, so it can be read after the lock" (cache_stored_body.go:496-498);
`DebugOwnership` (cache_debug.go:487-488) and a capture
(cache_persistence_capture.go:285-287) already rely on it. V the writers I
checked clone and then `storeResultCall` (table rows 2), which counts a
record write. I: no other writer mutates a published frame; a grep of every
assignment to a ref's `ResultID`/`shared` and a frame's `ExtraDigests` in
dagql found only pending frames, clones and transfer copies.

So **while an entry's `recordWrites` has not moved, its frame is the same
pointer and the same contents as when its record was last encoded.** These
are then all the same as last time:

| work | where | pure function of the frame? |
|---|---|---|
| "frame too large" verdict | walk.go:335 | V yes ("only reads the frame", saved_form.go:107) |
| clone #1 under the lock | walk.go:523 | V yes, except the set-once memo (4e) |
| `savedForm` + `encodedCallID` | worker.go:258 | V yes ("reads only the frame, and nothing of the cache", saved_form.go:201-202), except 4e |
| frame `json.Marshal` + string copy | worker.go:262-266 | V yes |
| frame half of `checkSavedRecord` | codec.go:745-750 | V it only asks "is every row the frame names one of the entry's dependencies" (worker.go:326-330), so: yes **given the same dependencies**; the `deps` print already says whether those moved |

And the fingerprint is already built so that the frame's part can be kept
alone: `record = print(print(frameJSON), print(payload))` (kept.go:175-177).
One more `uint64` in `keptEntry` (the frame JSON's print) is enough; no
JSON has to be kept in memory. megamerge already has the walk of the value
half without the frame: `visitEncodedPayloadReferences` (codec.go:761-775).

**How much it removes** (allocation profile of the running engine): the
read phase's frame clones are ~13% of a save; of the other ~87%, frame-only
work is 33-35% (check's frame half 11.7, savedForm 18.8, frame marshal 2.3,
string copy 1.9). Together **~43% of what a save allocates, and nearly all
of what it does under the graph lock**. The value half stays: ~57%
(`visitPersistedEnvelope` 33.8, `persistResultEnvelope` 24.5, envelope
marshal 7.0, as shares of the encode phase).

## 4. Options, least delicate first

"Wrong" means: the retained store keeps a record that no longer describes
the value. What that does after a crash (I, from the code paths named):

* record names a row that is no longer a dependency, or a snapshot that was
  let go: the start's check fails and **the whole retained store is
  discarded** (cache_offer_owner.go:541-552; cache.go:662-672; header of
  cache_retained_store.go:29-33). All kept conversations lost, none wrong.
* record describes an older state that is still valid (a directory still
  "lazy"): **its call runs again**.
* record describes an older state of something that changed in place and is
  still restorable (4c, a tool bound to its previous object): **an older
  value is served.** This is the only way to serve something wrong, and it
  needs a value that mutates in place.

| # | option | skips | share of a save | must be true | enforced where | if wrong | size |
|---|---|---|---|---|---|---|---|
| 0 | **Measure first**: in the record loop, when `recordWrites`, `recordInputs` and `deps` did not move but the bytes did, count it by type and log | nothing | 0 | nothing | - | - | ~15 lines |
| i | **Keep the frame's print per kept entry**; reuse it while `recordWrites` and `deps` did not move; clone outside the lock, only when the row is really written | clones #1-#3, savedForm, frame marshal, frame half of the check, the too-large walk | **~43%**, and the lock hold | frames are replaced, never changed in place; a replacement counts a record write | contract cache_stored_body.go:496; cache.go:4279 | a frame JSON without a late content-preferred digest (4e): the start computes its own, as it does today for records held encoded | ~80 lines |
| iii-a | Skip scalars and absent values while stamps did not move | their encode + check | U, I small (they are cheap) | Go scalars have no interior | type switch already in cache_persistence_self.go:359-377 | cannot be | ~15 lines |
| ii | Skip File / Directory / Container while stamps **and their `OutputRevision`** did not move (keep the revision per kept entry) | the value half for those types | U (how much of a closure they are) | every write to what their encoders read moves the revision | V the publication sites do; megamerge already trusts it (cache_part_gate.go:107-116). I: fields the bodies set late (`Services`, `Platform`: core/lazy_output.go:93, container.go:3462-3463) are set before the revision moves | a stale "lazy" record: runs again. A stale snapshot link: store discarded | ~60 lines + 8 bytes per entry |
| iii-b | A family declares "fixed once published" in its registration (`PersistedObjectFamily`, codec.go:614); the save skips declared families while stamps did not move | the value half for declared types | up to the rest of the ~57% | the declaration is true for each of ~70 types | **nowhere**; by review, and by option 0 on a running engine | any of the three outcomes above | ~30 lines in dagql, one line per family, an audit per family |
| iv | Make values tell: a value that changes itself after publication counts a record write on its entry (it already holds a `PartHost`, core/filesystem_output.go:22,94). Then `live ||` can go for every type that tells | the value half | the rest of the ~57% | no value changes silently | nowhere either, but a failure is local to the type that forgot | as iii-b | larger; touches core |

Not an option: `changedAt`. It is the stamp megamerge has for "changed since
position N", but it is only written on a blob-backed cache (section 1).
Turning it on for an engine would stamp rows 1-3, which `recordWrites`
already covers, and still not see row 4.

Who else gains: the code is the store's own save too (`readEntryLocked`,
`applyPersistStateSnapshot`), so there is no parallel mechanism. But an
engine's own store is saved once, at stop, against prints read from the DB
at start (`keptFromImportedRows`, kept.go:279): it gains from (i) only if
the import also keeps the frame print, and it runs once. A blob-backed
cache's checkpoints hold every record encoded and already skip on
`recordWrites`: they gain nothing. So this is, honestly, for the retained
save.

What megamerge already has that B should reuse rather than reinvent:
`recordWrites` (the stamp), `OutputRevision` (the value-side counter),
`visitEncodedPayloadReferences` (the value-only check), and
`testPersistFullSave` (worker.go:138-142): in tests every save is compared
with what a full save would have written, which is the ready-made proof for
any skip in dagql's own tests. It does not cover core's types; option 0
does.

## 5. The lock

V the retained save takes the graph read lock once and holds it for
`readRetainedLocked` whole (retained_store.go:384-388): the closure walk, a
sort, then per entry the too-large walk of the frame (walk.go:335), the row
prints, and for every live entry a deep clone of its frame (walk.go:523).
On the running engine that is ~7.3 s of CPU under it per 45 s.

Who waits: every publication takes the write lock, and, as the save's own
header says of its other reader, "a writer that comes during the read waits
... and so does every reader queued behind that writer" (walk.go:13-16).
So while a save reads, the first publication blocks, and every lookup after
it queues behind that publication.

What can leave the lock: the clone and the too-large walk. Both only read
the frame, and the frame can be read after the lock (section 3). With
option (i) most entries need neither; for the rest the read can keep the
frame pointer and do both after `read.Unlock()`. What must stay: the prints
and the closure walk, which read the graph. Reading in pieces like the
store's own save would bound each hold at 10 ms, but it needs the writers'
notes, which are one shared list (`c.persistNotes`): more delicate, and
unnecessary if the hold becomes short.

## 6. Harness

There was none: `TestRetainedSaveLeavesOutFrameWithManyPathsToItsInlineCalls`
saves twice (cache_saved_frame_test.go:392-393) but measures nothing. Added
`dagql/cache_retained_save_cost_test.go`:

* `TestRetainedSaveCostOfUnchangedClosure`: 1000 entries in a chain, each a
  live object naming the one before, each frame naming a 31-frame call
  inline; logs time, bytes, objects and encodes of the 1st, 2nd, 3rd save
  and of a save after one more entry.
* `BenchmarkRetainedSaveUnchanged`: the same, three shapes.

Baseline at 55aacdb (AMD Ryzen AI Max+ 395):

| save | time | bytes | objects | values encoded |
|---|---|---|---|---|
| first (all new) | 207 ms | 276.6 MB | 2.37 M | 1000 |
| second, nothing changed | 171 ms | 273.1 MB | 2.28 M | 1000 |
| third, nothing changed | 179 ms | 273.1 MB | 2.28 M | 1000 |
| after one more entry | 269 ms | 273.4 MB | 2.29 M | 1001 |

| benchmark shape | per save | per entry |
|---|---|---|
| 1000 entries, 1-frame recipe | 19.4 MB, 157 k allocs | 19 kB |
| 1000 entries, 31-frame recipe | 273 MB, 2.28 M allocs | 273 kB |
| 4000 entries, 31-frame recipe | 1093 MB, 9.13 M allocs | 273 kB |

A save of an unchanged closure costs the same as the first one, and grows
with the closure, not with the change. The harness's values are tiny, so
its split is not the engine's: here ~90% is frame-only (savedForm 51%,
check 32% of which the frame walk 23%, read-phase clone 10%); on the engine
the value half is the larger one (section 3). Judge option (i) by the
harness, the value options by the engine.

## Recommendation

1. **Option 0 now** (a counter and a log line): it turns "how delicate" from
   an audit of 70 types into a list the engine prints. Every line it prints
   is a value that changed in place without telling.
2. **Option (i)**: not delicate, ~43% of the allocation and nearly all of the
   lock hold. Its correctness rests on a contract megamerge states and
   already relies on, and on a stamp it already keeps.
3. Then decide the value half **from option 0's output**: if only File,
   Directory, Container and LLM show up, option (ii) plus a revision on the
   conversation's bindings closes it; if the list is long, (iv).

## Verified / Inferred / Unknown

* **V** the decision path and every stamp in section 1; that `changedAt` is
  not stamped on an engine; the three clones; that the check's visitor
  never rewrites; the fingerprint's shape; rows 1-3, 4a-4g of section 2 as
  marked; the harness numbers.
* **I** that no writer changes a published frame in place beyond the sites
  read; that a lazy completion through the cache always moves
  `recordWrites`; what a stale record does at a start (read from the import
  path's checks, not run); that fields a lazy body sets late are set before
  the revision moves.
* **U** whether `LLM`'s in-place binding writes reach a published value;
  the ~70 other encoders; how many entries a save reads on the engine and
  what share of them are scalars, filesystem values or conversations; the
  effect of a missing content-preferred digest after a crash (4e).
