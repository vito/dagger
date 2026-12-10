# Option 3, "the lazy reference becomes rows": a study

Status: a study. Nothing here is built. All code references are to
`vito/dagger` at `2c90311` ("dagql: save an argument's inline call as its ID"),
read for this note. Each conclusion is marked **Verified** (read or ran),
**Inferred** (reasoned from what was read) or **Unknown**.

Readers: Alex Suraci, then Erik Sipsma.

## The short answer

- A row with a call frame and no value **already means something** on an
  engine: "this call ran and answered null". A lookup serves it as a hit.
  (Verified, by a test: section 8.) So option 3 cannot be "a row with a frame
  and no value". It has to be a **new kind of row**, with a mark of its own.
- That new kind of row must **never be given a value**, and must never be the
  answer to a lookup or a load. Otherwise the regression fixed in `15bba91`
  comes back. So "first tool use fills the row" is out: the result sits beside
  it. (Section 3.)
- Once the row can never have a value, never be looked up, and never be
  filled, what is left is **a table of calls keyed by digest that happens to
  be made of cache entries**. Every code path that answers with a row has to
  learn to pass it by (the Cloud's "entry with no value" is checked in about
  40 places today, tests aside).
- The disk saving that option 3 gives (each call once, store-wide) is given
  just as well by the middle form, **calls by digest**, which adds one table
  and touches only the writer and the reader of the store.
- The **memory** problem is separate: today every `withTools` row holds its
  own copy of its recipe's frames, and the cache's memory estimate does not
  count them. Option 2 and calls by digest leave that as it is. Option 3 would
  share them, but so would sharing the frames themselves, with no rows.
  (Section 4.)

Recommendation, in one line: **do not build option 3; count and share the
inline frames in memory first (small, no format change); if disk or Cloud
bytes still matter, replace option 2's IDs with calls by digest.** Details in
the last section. Alex decides.

The sections keep the numbers of the questions asked. Section 3 comes before
section 2, because what a recipe row touches depends on how it is filled.
After section 8: a side-by-side table, the Verified / Inferred / Unknown
list, questions for Erik, and the recommendation.

## The three forms, in pictures

`W1`, `W2` are two `LLM.withTools(object:)` results of one replayed
conversation. Their `object:` arguments are two recipes that share most of
their calls (`a`, `b`); each has one call of its own (`c1`, `c2`).

### Option 2, as built at this commit

```
MEMORY (engine)                       DISK (SQLite)                    CLOUD
---------------                       -------------                    -----
row W1                                result_records(W1)               nothing:
  frame.args[object] --> c1'          call_frame_json:                 W1, W2 and the
                          |            {.."callID":"<a,b,c1>"}         roots that reach
                          v              ^                             them are left
                         b' --> a'       +-- whole recipe, each call   out of exports
   ^                                         once INSIDE this ID          ^
   +-- W1's own copy of 3 frames                                          +-- a bundle
                                                                              writes no
row W2                                result_records(W2)                      IDs
  frame.args[object] --> c2''         call_frame_json:
                          |            {.."callID":"<a,b,c2>"}
                          v              ^
                         b'' --> a''     +-- a and b written AGAIN
   ^
   +-- W2's own copy: a, b held twice
```

### Option 3, the lazy reference becomes rows

```
MEMORY (engine)                       DISK (SQLite)                    CLOUD
---------------                       -------------                    -----
row W1                                results / result_records         the same rows,
  frame.args[object] = row 12         W1: {..resultID:12}              sent like any
  held dep --> 12                     W2: {..resultID:13}              row, IF merge
row W2                                10: frame a, NO value            and the Cloud
  frame.args[object] = row 13         11: frame b -> 10                learn the new
  held dep --> 13                     12: frame c1 -> 11               kind of row
                                      13: frame c2 -> 11
row 12 (c1) --dep--> row 11 (b)       result_deps: 12->11, 13->11,
row 13 (c2) --dep--> row 11 (b)                    11->10, W1->12,
row 11 (b)  --dep--> row 10 (a)                    W2->13
   ^                                     ^
   +-- "a call nobody ran": an entry     +-- each call once, store-wide
       with a frame and no value,
       shared by W1 and W2
```

### Calls by digest (the middle form), on disk only

```
MEMORY (engine)                       DISK (SQLite)                    CLOUD
---------------                       -------------                    -----
exactly as option 2:                  result_records                   could be the same
inline frames, no new rows            W1: {..digest:"xxh3:c1"}         form: a list of
                                      W2: {..digest:"xxh3:c2"}         calls by digest
(after a restart, frames read            ^                             beside the rows
 from one table can be the SAME          +-- names the call, not a row    ^
 pointer for W1 and W2: sharing                                           +-- digests
 comes with the table)                recipe_calls  <-- ONE new table         need no
                                      xxh3:a  -> frame a                      renumbering
                                      xxh3:b  -> frame b, receiver "xxh3:a"
                                      xxh3:c1 -> frame c1, receiver "xxh3:b"
                                      xxh3:c2 -> frame c2, receiver "xxh3:b"
```

## 1. Does an existing notion fit?

None fits wholly. Two fit partly and are worth reusing; one is the opposite
of what is wanted and is the reason a new mark is needed.

| Existing notion | What it is | Fit | How it differs |
| --- | --- | --- | --- |
| **Lazy results, `Cache.Evaluate`** | The call's resolver **ran** and returned a value, a small shell whose expensive parts are deferred. "A lazy result is still expected to be attached to the cache" (`internal-docs/lazy_evaluation.md:18-22`). The deferred work is a callback the value hands over (`:35-41`), kept on the entry (`dagql/cache.go:3981-3984`, `4037-4061`). | No | A recipe row is a call whose resolver **never ran**. There is no value to ask for a callback, and dagql cannot make a shell of the right type without running the call. |
| **"Pending unevaluated rows carry their original inputs"** | The same thing seen by transfer: a row whose **value** holds an operation not yet run, with its inputs (`hack/designs/remote-cache/live-cache-descriptions.md:5`, `lazy-values.md:5`, `:27` `operationState: pending`). Only Directory, File and Container have it (`lazy-values.md:3`, `:25`). | No | It lives inside a value's payload. The row has a value. |
| **Cloud-merged records falling back to "the recorded operation"** | A merged record whose bytes are not here uses the operation recorded **in its payload** (`hack/designs/remote-cache/remote-cache-acquisition.md:9`). When that cannot work, the entry stops being served and its call runs again: a part with no source (`dagql/cache_egraph.go:928-943`), a payload refused at first use (`dagql/cache_merge_first_use.go:15-19`, `:235-256`). | Partly | It proves the cache already has "this entry is here but a lookup must pass it by, and the call runs instead". But those entries had a value first. |
| **`ResultCallKindRecipe`** (detach stub) | A frame that is only a recipe digest and a type (`dagql/result_call_frame.go:25-38`; made at `dagql/cache_detach.go:75-89`). | No, it is the opposite trade | It keeps the identity and **gives up the recipe** (`ErrDetachedInput`, `result_call_frame.go:1971-1973`). A lazy reference must keep the recipe: it is all the tool binding has to load the tool later. It does show that a frame can already name an input "by digest"; what is missing is a place to look the digest up. That is the middle form. |
| **e-graph `terms` / `term_inputs`** | A term is a hash of the call's own shape plus the class numbers of its inputs and of its output (`dagql/cache_egraph.go:27-48`; `dagql/persistdb/schema.sql:45-61`). | No | A call cannot be rebuilt from it. Missing: the field name, type, view, nth, argument names and literal values, module name/ref/pin, effect IDs. They are all hashed into `selfDigest` (`result_call_frame.go:1254-1293`). Inputs are classes, not calls, and a class can hold many terms. |
| **`result_calls`** | On the Cloud only: calls that returned an entry other than their own, stored as `callpbv1.Call` text keyed by `(result_id, request_digest)` (`schema.sql:79-88`; `dagql/cache_call_records.go:17-70`), and sent in bundles as `TransferredCall` (`dagql/cache_transfer_types.go:302-305`, `:331-346`). | Partly | It is the nearest thing to "a table of calls by digest" that the store and the bundle already have. But each call hangs off a valued entry (the one it returned) and is one level deep: its inputs are rows, not further calls. |
| **Held dependencies** | A dependency the entry keeps alive without requiring what it requires of a session (`dagql/cache.go:3272-3279`, `1029-1043`; set when every reference is inside a lazy argument, `:8720-8723`, `:8837-8843`, `:9116-9118`; saved as `HeldDeps`, `dagql/cache_persistence_self.go:56-63`). | **Yes, wholly, for the edge** | It is exactly the edge "holder -> lazily referenced thing". It says nothing about what is at the other end. |
| **"Entry known only through holdings"** (not on the list, but the closest) | On the Cloud: an entry with no value, "never served, loaded or selected" (`dagql/cache_remote_entries.go:708-727`). The lookup filter is one function (`cache_egraph.go:733-761`); loads by number refuse it (`dagql/cache_persistence_resolver.go:79-119`); about 40 lines outside tests check `noValueLocked` (39 by grep, in 19 files). | Partly | The "never the answer" plumbing exists. But this entry has **no frame and no dependencies** (`dagql/cache_stored_prune.go:84-163`, lines 113 and 148), it is defined by another cache holding it, and it **is** filled in place later (`dagql/cache_current_entry.go:44-46`). A recipe row needs a frame, needs dependencies, and must not be filled. |
| **Null row / "attached absent value"** | On an engine: a call answered with nothing gets a row with its frame and no value (`cache.go:8727-8735`). It is saved as a `null` envelope (`dagql/cache_persistence_worker.go:715-725`, `cache_persistence_self.go:223-233`), restored as a value (`dagql/cache_persistence_import.go:275-286`), and **served as a hit**. | It is the collision | This is what "frame and no value" means today. Verified by the test in section 8. |

Conclusion (Verified for each row above; the conclusion is Inferred): the
held edge is ready. The row at the end of it is new. The closest relative is
a Cloud-only notion with different rules.

## 3. How is such a row filled when the call is later run?

Three answers were possible. The code allows only one.

```
(a) the row BECOMES the result          (b) it is REPLACED       (c) the result sits BESIDE it

  W1 --held--> row 12 (c1)               W1's frame is rewritten    W1 --held--> row 12 (c1, no value, forever)
               gets a value in place     to name the new row
                                                                    first tool use: Load(recipe of c1)
                                                                      --> ordinary lookup, ordinary run
                                                                      --> row 40 (c1, value)   <-- an ordinary entry,
                                                                                                    found by digest
```

- **(a) is what the cache would not do today, and must not do.**
  - Would not: when a call finishes and its recipe already has an entry, the
    new value is stored into that entry only if "nothing uses" it; "an entry
    that another entry depends on is retired" instead, and the new value
    registers as a new entry (`dagql/cache_current_entry.go:28-33`, `:48-52`,
    `:73-96`; the decision at `dagql/cache.go:9017-9025`). A recipe row is
    always depended on, by its holder. **Verified** (read).
  - Must not: whether a lazy argument reaches the resolver as a recipe or as a
    handle is decided from the frame's reference alone:
    `lazyIDFromResultCallRef` returns the recipe when the reference is an
    inline call, and a handle when it is a row
    (`dagql/call_request_input.go:471-481`). With rows, the rule becomes "a
    row with no value gives its recipe, a row with a value gives a handle".
    If the row gained a value, the next rebuild of the argument (a dynamic
    input hook, the exact path of `15bba91`) would hand the resolver a handle
    to a result whose session resources the restoring session never bound.
    That is the regression. **Inferred** from the function and the test
    (`dagql/lazy_ref_arg_test.go:16-90`).
  - Also: a valued row can lose its recipe. `DetachReceiver` swaps the
    receiver for a digest-only stub "and gives up the recipe"
    (`dagql/cache_detach.go:20-31`); the cases it refuses (`:98-107`) do not
    include "another entry holds me for my recipe". **Verified** (read).
- **(b)** means rewriting the frame of a published entry. Frames are
  "immutable once published" except by replacing the whole frame
  (`cache.go:3817-3820`), and the holder's recipe digest must not move. No
  reason to do it.
- **(c) is the answer.** The recipe row never changes. The holder's frame
  never changes. First tool use loads the recipe ID the binding kept, which is
  an ordinary load: a lookup by digest, then a run
  (`dagql/server.go:1783-1892`), publishing an ordinary entry. The two rows
  share a recipe digest and nothing else. (That the tool is loaded from its
  recipe ID on first use is the background given for this study; the core
  code for it was not read here: **Inferred**.)

Should the two rows be in the same equivalence class? Only if recipe rows are
put in the e-graph at all. They do not need to be: nothing may look them up.
Keeping them out means no term, no class and no digest posting per recipe
call, and no way for a lookup to reach one by construction. They would then
need one small index of their own, recipe digest -> row, so that a second
holder finds the row the first one made. (**Inferred**; a question for Erik
below.)

So the honest description of option 3 is:

> an entry kind that has a frame, dependencies and owners, and never a value;
> that no lookup or load may return; that is found only through its own
> digest index; and that is never filled.

That is a table of calls by digest, stored as cache entries.

## 2. What a recipe-only row touches

### The single invariant

> **A lazy argument given as a recipe is never turned into a result on its
> holder's behalf.** The holder may keep the recipe's calls alive. Nothing
> looks them up, loads them, gives them a value, or asks a session for what
> they would require, until the tool is used. When the argument is handed to
> a resolver it is the recipe, never a handle.

This is what `dagql/lazy_ref_arg_test.go:16-90` checks: after loading
`bindTool(object: <recipe>)` in a session that has not bound the object's
resource, warm or cold, the resolver ran once and saw `!seenID.IsHandle()`
with the recipe's digest (`:84-86`).

Today the invariant holds **by shape**: an inline call is not a row, so
nothing can find it, load it or fill it, and `lazyIDFromResultCallRef` tells
"recipe" from "handle" by whether the reference is a call or a row
(`dagql/call_request_input.go:471-481`). With option 3 it must hold **by
rule**, in two places:

1. **One predicate on the entry** ("this is a recipe row"), honoured wherever
   a row can be the answer. The Cloud's `noValueLocked`
   (`dagql/cache_remote_entries.go:708-727`) is the model and could be widened:
   it already guards the lookup filter, loads by number and publication.
2. **`lazyIDFromResultCallRef`**: a reference to a recipe row gives the recipe
   ID rebuilt from the row's frame, never a handle.

### Where a recipe row would be made

At one site: where a finished call's frame is stored and its references are
walked for dependencies (`dagql/cache.go:8725-8863`). An inline call inside a
lazy argument would become find-or-create rows there, under the lock that
registers the holder's dependencies (`:9104-9123`). Request frames would stay
as they are (inline), so lookups before the call runs make no rows, and the
digests are unchanged: a reference by row digests as the row's frame does
(`dagql/result_call_frame.go:1588-1599`, `:1548-1586`). (**Inferred**: this is
a design, not code that exists.)

### What each part of the cache would have to learn

| Area | Today (evidence) | With recipe rows | Mark |
| --- | --- | --- | --- |
| Lookup by digest: `lookupCacheForDigests` | Candidates come from digest postings, each passed through `servableCandidateLocked` (`dagql/cache.go:8156-8203`; `dagql/cache_egraph.go:705-761`, `:945-970`). | Either recipe rows get no postings (then nothing changes), or the filter passes them by, as it does for `noValueLocked` (`:744-747`). | Verified / Inferred |
| Lookup by call: `lookupCallRequest`, `resultIDForCall` | Same candidates plus the term match (`cache.go:8113-8154`; `cache_egraph.go:994-1030`, `:1808-1837`). | Same answer: no term for a recipe row, or the same filter. | Verified / Inferred |
| `recipeLoadState.loadRecipeVertex` | Looks up by digest, loads inputs **except lazy arguments** (`dagql/server.go:1783-1803`, `:1839-1841`, `:1923-1955`), builds the lazy argument inline (`:2060-2074`), looks up by call, runs (`:1884-1891`). | Unchanged, if rows are made at publication. | Verified / Inferred |
| Load by number | `sharedResultByResultID` refuses an entry with no value: `errEntryHasNoValue` (`dagql/cache_persistence_resolver.go:79-119`). | Must refuse a recipe row the same way. | Verified / Inferred |
| Publication, "one current entry per recipe" | A finished call adopts, replaces or retires the entry `entriesByRecipe` names (`cache.go:8898-9026`; `dagql/cache_current_entry.go:12-52`). | A recipe row must not be in `entriesByRecipe`, or the first real run of that call would retire it or try to fill it. It needs an index of its own. | Verified / Inferred |
| Session resources | An entry's requirement is its own handle plus its dependencies', **skipping held ones** (`cache.go:1007-1059`, held skip at `:1038-1043`). Recipe loads bind resources only through inputs they evaluate (`server.go:1700-1754`); classification skips lazy arguments too (`dagql/recipe_classification.go:118-119`). | Works as is. A recipe row has no handle of its own (its call never ran), and its holder only holds it. | Verified |
| Ownership and collection | A dependency edge is one ownership unit (`cache.go:9104-9123`); an unowned entry is removed and its dependencies follow (`cache.go:2447-2514`). | Works as is: recipe rows go when their last holder goes. Between being made and the holder's edge landing they need a hold, as loaded inputs have a session edge. | Verified / Inferred |
| Prune and the size estimate | The estimate is `8192 x number of entries` plus terms, classes and value payload bytes (`cache.go:119-136`, `:7171-7188`); the memory prune frees that uniform share per entry (`dagql/cache_prune.go:140-148`, `:771-776`). | Each recipe row would count as 8 KiB (9.4 KiB with a term and a class: section 8) while costing about 2 KiB (section 4). The estimate has to learn the kind, or over-prune. | Verified / Inferred |
| Saved codec | A row with no value is written as an absent value, and the save **fails by name** if the frame's type is not nullable (`dagql/cache_persistence_worker.go:715-725`; `dagql/cache_persistence_codec_test.go:741-743`). | Needs a new envelope kind ("recipe"). The reference walker rejects unknown kinds (`dagql/cache_persistence_codec.go:801-833`), so every reader of envelopes learns it. | Verified |
| Import | Requires a non-empty envelope of the current version (`dagql/cache_persistence_import.go:196-208`); a `null` kind becomes a value (`:275-286`); class membership and "indexed" come from saved rows (`:192-194`, `:456-467`). | New kind, new envelope version (5 -> 6), new schema version (27 -> 28). Old stores are wiped on import, as for the earlier bumps the comment lists (17, 18, 19, 22, 23, 24, 27: `cache.go:222-270`). | Verified / Inferred |
| Exports and Cloud merge | Capture walks dependencies and needs a transferable frame per row (`dagql/cache_value_capture.go:230-248`); a bundle row is a record with an envelope (`dagql/cache_transfer_types.go:71-107`); the Cloud keeps every record as saved and never decodes one (`cache_persistence_import.go:261-263`), and counts "has a stored record" as "has a value" (`dagql/cache_stored_prune.go:44-50`). | Bundle version 13 -> 14. Merge on an engine must install recipe rows as recipe rows. Whether the Cloud can carry them as opaque records without its pool, sizes and placement treating them as values: **Unknown**. | Verified / Unknown |
| Telemetry call payloads | `RecipeCalls` follows a reference by row to that row's frame (`result_call_frame.go:676-694`, `:775-794`). | Unchanged output. | Verified |
| `RecipeID` through it | `resolveRefRecipeID` needs only the referenced row's frame (`result_call_frame.go:2039-2076`). | Unchanged. This is also how rule 2 above gets the recipe back. | Verified |
| Detach | `DetachReceiver` gives up a result's recipe (`dagql/cache_detach.go:20-31`). | Never runs on a recipe row (no resolver ran), so a recipe row cannot lose its recipe. Good, and one more reason not to fill it (section 3). | Inferred |
| The other `noValueLocked` sites | About 40 lines outside tests: merge, stored bundles, stored sizes, list items, schema loader, run names, debug. | Each needs a look: most are Cloud paths where the wider predicate is harmless, but none was written with "has a frame and dependencies" in mind. | Unknown |

## 4. Memory per row in the running engine

### What is in memory today (Verified)

Every `withTools` row holds **its own copy** of its recipe's frames. Nothing
shares them across rows:

- A replay builds the lazy argument's frames fresh for each `withTools` call:
  `resultCallLiteralFromRecipeLiteral(state.ctx, arg.Value(), nil)`
  (`dagql/server.go:2060-2074`); the `nil` memo becomes a new one per ID
  (`dagql/call_request_input.go:83-85`). The memo "is created fresh per
  top-level decode" (`:65-76`): it shares calls inside one recipe, not across.
- Publication stores `req.ResultCall.clone()` (`dagql/cache.go:8627-8629`); a
  clone keeps sharing inside itself and copies every frame
  (`dagql/result_call_frame.go:95-104`, `:342-383`).
- A restart reads each saved ID back by itself, with a new memo
  (`dagql/result_call_saved_form.go:302-319`, `:321-324`).

And the estimate that the memory prune works from does not see them. It
counts entries, terms, classes and the **value's** payload bytes
(`cache.go:7171-7188`); an entry's payload bytes come from its value
(`cache.go:8616`) or its saved envelope (`dagql/cache_persistence_import.go:252`),
never from its frame. So the memory these recipes take is, today, **outside
the bound** the cache keeps.

### Sizes (Verified by the test in section 8; amd64)

```
sharedResult        568 bytes   <-- one cache entry, before anything hangs off it
ResultCall          352 bytes   <-- one frame, before its arguments
ResultCallLiteral   192         ResultCallArg 40      ResultCallRef 24
ResultCallType       32         ResultCallModule 56   egraphTerm 72
```

One frame with a receiver, a module and two arguments (**Inferred**, added up
from the sizes above):

```
352 frame + 32 type + 24 receiver ref + 56 module + 24 its ref
+ 2 x (40 arg + 192 literal) + 24 one ID reference      = about 1.0 KB of structs
+ its strings (field, argument names, values, module ref/pin) and
  the digests it memoizes (`result_call_frame.go:287-314`) = about 1.2 KB a frame
```

One recipe row (**Inferred**):

```
568   the entry
1200  its frame (the same frame as today; references are 24 bytes either way)
~200  its place in the entry map, its dependency list and reverse list,
      its key in the recipe-row index
----
~2.0 KB        vs 8 KiB the cache assumes for a real entry (`cache.go:119-130`)
               vs 1.2 KB for the bare frame today
+ ~1.3 KB if it is also given a term and a class
  (the cache's own figures: 512 + 768, `cache.go:131-132`)
```

### The measured session (Inferred; the assumptions are the weak part)

Given: about 13 distinct staff recipes of about 318 calls, near-identical step
to step; about 60 smaller ones; about 300 rows carry a recipe; 10-16 MB on
disk as IDs; 667 KB for a 318-call ID, so about 2.1 KB a call in ID form.

```
I = call copies held today    = 10-16 MB / 2.1 KB  = about 4,800 - 7,600
                                (13 x 318 = 4,134 of them are the staff recipes)
D = distinct calls            = 318 + 12 x d + the small recipes' own calls
    d = calls that are new from one step's recipe to the next: NOT MEASURED
    d = 10 -> ~440     d = 30 -> ~680     d = 100 -> ~1,500   (+ small recipes)
    take D = about 500 - 2,500
```

| | Frames or rows held | Bytes | Seen by the estimate? |
| --- | --- | --- | --- |
| Today (option 2) | I copies x 1.2 KB | about 6 - 9 MB | No (counted as 0) |
| Option 3 | D rows x 2.0 KB | about 1 - 5 MB | Yes, as D x 8 KiB = 4 - 20 MB unless it is taught the kind |
| Frames shared by digest, no rows | D frames x 1.2 KB | about 0.6 - 3 MB | No, unless counted |
| Calls by digest (disk only) | as today until a restart; as the line above after one, if the reader shares what it reads | 6 - 9 MB, then 0.6 - 3 MB | No |

How it grows is the point, more than the totals:

```
today:            each new step's recipe costs a whole recipe again   (+318 frames, ~380 KB)
shared, any form: each new step's recipe costs only what is new in it (+d frames)
```

Two things not in these numbers:

- The LLM **value** also keeps each unloaded tool's recipe, as a `call.ID`
  (`core/llm_persist.go:190-209` reads `bound.id`). Every option leaves that
  as it is. Whether those IDs are shared between the LLM values of successive
  steps was not read: **Unknown**.
- Recipes written before sharing existed (the "251 million calls as a tree"
  of `dagql/cache_persistence_walk.go:171-181`) are a JSON problem, not a
  memory one: in memory a recipe has always been a DAG within one argument.

## 5. Disk and Cloud bytes for the measured session

### Disk (Inferred, same assumptions)

```
today:           I x 2.1 KB                  = 10 - 16 MB   (given)
option 3:        D x (a results row ~0.1 KB
                      + a record: frame JSON + a small envelope
                      + ~3 dependency rows)
                 = D x roughly 1 - 2 KB      = about 0.5 - 5 MB
calls by digest: D x (frame JSON, digests for references)
                 = D x roughly 1 - 2 KB      = about 0.5 - 5 MB
```

The two shared forms cost the same, 3 to 10 times less than today, and grow by
`d` calls a step, not 318. The bytes of one frame as JSON with references by
number or by digest were **not measured** (no sample was written): the
"1 - 2 KB" is a guess bracketed by the 2.1 KB a call takes inside an ID.

### A second copy nobody has counted (Verified that it exists)

The LLM's own saved payload carries the recipe too. For every tool binding
that is not loaded it writes the encoded recipe ID (`tool.ObjectID`,
`core/llm_persist.go:200-205`; `PersistEncodeContext.CallID` is
`id.Encode()`, `dagql/cache_persistence_codec.go:113-122`). It writes **all**
the bindings of the LLM, unless they are the same as its receiver's, in which
case it names the receiver (`core/llm_persist.go:153-173`, `:190`). A
`withTools` call is the one call whose bindings differ from its receiver's,
so each `withTools` row writes every unloaded recipe again, in `self_payload`.

None of the three forms touches this. Whether the 10-16 MB figure counted
`self_payload` is **Unknown**. If it did not, the true figure is higher, and
this copy is the larger one for an LLM with several lazy tools.

### Cloud (Verified for today; Unknown for the rest)

- Today such rows do not travel. An engine's capture blocks a row whose frame
  would write more than 1 MiB nested, "and the roots that reach it"
  (`dagql/cache_value_capture.go:242-248`), because a bundle writes no IDs
  (`dagql/cache_persistence_worker.go:255-257`). Cloud bytes: zero, and the
  session's retained results are not there either.
- Option 3 would send the recipe rows as rows. Export would need: the new
  record kind in a bundle (version 13 -> 14,
  `dagql/cache_transfer_types.go:352-368`); the capture to pass the size block
  (the frames are small again); merge to install recipe rows as recipe rows;
  the Cloud to store, count and place them. Held rows
  (`cache_transfer_types.go:96-107`) might let a recipient that already has a
  recipe row skip it; they are defined by "the recipient's own value", which a
  recipe row does not have. **Unknown.**
- Bytes on the Cloud would be about D compressed frames (the Cloud holds each
  record's frame compressed, `cache_transfer_types.go:126-131`). Not
  estimated further.

## 6. The middle form: calls by digest, on disk only

### What it is

One new table, and one new way for a saved frame to name an input that has
no row:

```
CREATE TABLE recipe_calls (
    digest     TEXT PRIMARY KEY,   <-- the call's recipe digest
    frame_json TEXT NOT NULL       <-- the frame's JSON, as today, except that an
) STRICT, WITHOUT ROWID;               input with no row is {"digest":"xxh3:..."}
                                       where today it is {"call":{...nested...}}

result_records(W1).call_frame_json:
  {"kind":"field","field":"withTools",
   "receiver":{"resultID":7},                 <-- a row, as today
   "args":[{"name":"object","value":{"kind":"result_ref",
            "resultRef":{"digest":"xxh3:c1"}}}]}   <-- a call, by digest
```

In memory nothing changes: a frame names such a call inline
(`ResultCallRef.Call`), the digest form exists only in the JSON a save writes.

It is not a new idea in this codebase. A recipe ID is already "calls by
digest": `RecipeDAG{rootDigest, callsByDigest}`, each `Call` naming its
receiver, module and ID arguments by digest
(`dagql/call/callpbv1/call.proto:25-33`, `:48-107`, `:123-132`, `:151-153`).
Option 2 writes one such map **per argument**. This form writes one **per
store**. The store and the bundle already keep calls as text beside rows
(`result_calls`, `TransferredCall`: section 1).

Why the frame's own JSON and not `callpbv1.Call`: the frame carries what an
ID has no place for, which is exactly option 2's list of exceptions
(`dagql/result_call_saved_form.go:25-39`): a sensitive argument's mark,
`ProfileSkip`, `FollowsFromInputs`, the content-preferred digest. Written as
frames, those stop being exceptions, and there is nothing to decode and
compare. (Reusing `callpbv1.Call` instead would keep the exceptions; that is
the trade to weigh: **a question for Alex's "no parallel formats" taste**. The
frame JSON is the format the store already uses for frames, so it is not a new
one.)

Still written nested, as today: an inline call that names a result by number
(two calls of one digest can name different rows, so a digest-keyed table
cannot hold a row number), and the detach stub (it shares its digest with the
real call). Both are small.

### What it touches

| Part | Today (evidence) | Change |
| --- | --- | --- |
| Writer | `written.savedForm(ctx)` then `json.Marshal` (`dagql/cache_persistence_worker.go:252-266`). | Walk the frame's inline calls once (as `savedFormCalls.collect` does, `result_call_saved_form.go:254-273`), write each as JSON with digest references, `INSERT OR IGNORE` by digest. A call's digest needs no cache when it names no row (`:480` does the same). |
| Count of what is still nested | `savedInlineCallBytes` (`:109-121`), read per entry on every save (`dagql/cache_persistence_walk.go:328-339`). | Same walk, simpler rule for what is left out of the count. |
| Reader | Each row is decoded alone, then `loadCallIDs` (`dagql/cache_persistence_import.go:834-846`). | Read `recipe_calls` first into one map `digest -> frame`, linking references through the same map; then each row's digest references are map lookups. One frame per digest for the whole store. |
| Cleanup of calls no frame names | Does not exist. Other per-entry rows go with their entry (`ON DELETE CASCADE`, `dagql/persistdb/schema.sql:26-31`, `:71-88`). | New, and the one real cost. The save already walks every entry's frame each time (`cache_persistence_walk.go:335`), so it can collect the digests still named and delete the rest at the end of a full save. A save of retained roots only (`:160-165`) must not delete. |
| Old engines, without a schema bump | Option 2 makes an old engine refuse the record through a reference to row `^uint64(0)` (`result_call_saved_form.go:41-48`), because otherwise it "would read an argument that names nothing, and find that out only where it derives a digest". | The same trap exists: an old engine drops the unknown `"digest"` key and gets a reference that names nothing (`ResultCallRef.Validate`, `dagql/result_call_frame.go:1405-1417`). Either keep the marker trick, or **bump the schema version to 28**, which is what every earlier format change did (`dagql/cache.go:222-270`) and makes old and new engines start cold on each other's stores. The new table itself is invisible to old engines. |
| Lookups, ownership, prune, estimate, merge, sessions | | Nothing. No new kind of entry exists. |

(All "Change" cells are **Inferred**: a design.)

### Against option 3

```
                      option 3 (rows)                    calls by digest
disk bytes            each call once, store-wide         each call once, store-wide
memory                shared across holders              unchanged; shared after a
                                                         restart if the reader shares
what must learn it    every path that answers with a     the save's writer and reader
                      row; codec; import; merge; Cloud;
                      estimate; ~40 no-value checks
lifetime of a call    free: dependency edges             new: a sweep at full saves
the 15bba91 invariant must be enforced by rule           holds by shape, as today
renumbering           rows are renumbered per cache      digests need none
                      and per bundle (existing code)
```

### Is it the natural Cloud bundle form?

Likely yes (**Inferred**; Erik's call). Reasons, from the code:

- A bundle already renumbers every row reference (`SenderNumbers`, ordinals:
  `dagql/cache_transfer_types.go:88-93`). A call named by digest needs no
  renumbering and means the same in every cache.
- A bundle already has a list of calls beside its values
  (`ValueBundle.Calls`, `:302-305`).
- The Cloud never decodes a value and keeps records as saved
  (`dagql/cache_persistence_import.go:261-263`). A call by digest is opaque
  data with one rule: keep it while a stored frame names it.
- It would let rows with lazy arguments travel at all, which they do not
  today (section 5).

What is not known: how the Cloud would hold the table in memory beside its
compressed records, and how it would decide which calls a bundle carries.

## 7. What happens to option 2's code

Option 2 is `dagql/result_call_saved_form.go` (495 lines), the `CallID` field
(`dagql/result_call_frame.go:181-190`), two call sites
(`dagql/cache_persistence_worker.go:255-261`,
`dagql/cache_persistence_import.go:842-845`) and its tests
(`dagql/cache_saved_frame_test.go`).

| Piece of option 2 | Under option 3 | Under calls by digest |
| --- | --- | --- |
| `CallID` on a literal, `savedCallIDRow` marker | Deleted: a lazy argument names a row. | Replaced by a digest on the reference; marker deleted if the schema is bumped. |
| `savedForm`, `savedFormCalls` | Deleted. | Kept in shape, rewritten: same walk, writes table rows. |
| `callsAsIDs` (which calls an ID can stand for) | Deleted. | Shrunk to two cases: names a row, or is a detach stub. |
| `encodedCallID`, `sameCalls`, `contentPreferred` (decode and compare on every save) | Deleted. | Deleted: nothing is lost in the frame's own JSON, so nothing to check. |
| `callFromEncodedID`, `loadCallIDs` | Deleted. | Replaced by the map lookup at import. |
| `maxSavedCallIDBytes` (8 MiB an ID) | Deleted. | Deleted: no single value grows with the recipe. |
| `inlineCallCounter`, `maxSavedInlineCallBytes`, "leave out a frame too large to write" (`cache_persistence_walk.go:171-181`, `:328-339`) | **Kept** as a guard: inline calls still exist (detach stubs, results with no row: `dagql/call_request_input.go:59-61`). | **Kept**, for what is still nested. |
| Export block (`dagql/cache_value_capture.go:242-248`) | Lifted once merge and the Cloud know recipe rows. | Kept until bundles carry calls by digest. |
| New code | Recipe-row kind, its index, creation at publication, codec kind, import, merge, estimate, the audit. | One table, writer, reader, sweep. |

(**Inferred** throughout: a reading of what each piece is for.)

## 8. The experiment

Question: can a registered result with a frame and no value exist today
without a lookup serving it as a cache hit?

**No. It exists, and it is served.** (**Verified**: ran.)

Test: `dagql/zz_option3_study_throwaway_test.go` on this branch, in its own
commit, not for merging. Run with
`go test ./dagql -run '^TestOption3StudyFrameWithoutValueIsServed$' -count=1 -v`.
It passes, and prints:

```
sizeof: sharedResult=568 ResultCall=352 ResultCallArg=40 ResultCallLiteral=192
        ResultCallRef=24 ResultCallType=32 ResultCallModule=56 resultLazy=80 egraphTerm=72
row 1: hasValue=false self=<nil> persistedEnvelope=false frame=true
registered=true noValueLocked=false estimate={ResultCount:1 TermCount:1 ClassSlotCount:1 ... EstimatedBytes:9472}
lookupCacheForDigests: hit=true
  served row 1, value <nil>
second call: resolver ran 1 time(s) in all, served row 1, value <nil>, hitCache=true
```

Read as:

- The only way the cache makes such a row today is a call answered with
  nothing. The row has a frame, `hasValue=false`, no envelope.
- A lookup by its recipe digest from another session **hits** it.
- The same call made again, with a resolver that would return 5, **does not
  run**: it is answered with the cached nothing.
- `noValueLocked` is false for it: that predicate needs another cache's
  holding, which an engine's own rows do not have.
- The estimate counts it as a whole entry: 8192 + 512 + 768 = 9472 bytes.

So a recipe row needs a mark that is not "has no value", in memory and on
disk, and every place that serves a row must read the mark.

## Side by side

| | Option 2 (built, deployed) | Option 3: rows | Calls by digest |
| --- | --- | --- | --- |
| A lazy argument's recipe, in memory | Inline frames, one copy per holder | Entries with a frame and no value, shared | Inline frames, as option 2 |
| On disk | An encoded ID per argument, each call once inside it | Ordinary rows, each call once in the store | One table, each call once in the store |
| On the Cloud | Left out, with the roots that reach it | Rows, once merge and the Cloud know the kind | A list of calls beside the rows (to design) |
| New notion in the cache | None | A third kind of entry: never valued, never looked up, never filled | None |
| The `15bba91` invariant | Holds by shape | Must be enforced by rule, in two places | Holds by shape |
| Code that must change | (done) | Publication, lookup filter, load by number, codec, import, merge, Cloud, estimate, about 40 no-value checks | Save writer, save reader, a sweep |
| Still written nested | Receiver/module position, sensitive args, field marks, row references, detach stub | Detach stub, results with no row | Row references, detach stub |
| Check on every save | Encode, decode, compare | None | None |
| Old engines | Refuse the record through a marker row; no schema bump | Schema 27 -> 28, envelope 5 -> 6, bundle 13 -> 14 | Marker as option 2, or schema 27 -> 28 |
| Lifetime of a recipe's calls | With the holder's frame | Dependency edges (existing) | A sweep at full saves (new) |
| Memory, measured session (inferred) | 6 - 9 MB, not counted by the estimate | 1 - 5 MB, counted (too high unless taught) | As option 2; 0.6 - 3 MB after a restart if the reader shares |
| Disk, measured session | 10 - 16 MB (given) | 0.5 - 5 MB (inferred) | 0.5 - 5 MB (inferred) |
| Growth per new step's recipe | The whole recipe again | Only its new calls | Only its new calls |
| The LLM payload's own copy of the recipe | Untouched | Untouched, unless payloads name the row too | Untouched, unless payloads name the digest too |
| Option 2's code | (is it) | Almost all deleted; the size guard stays | ID, compare and limits deleted; walk and guard stay |

## Verified, Inferred, Unknown

**Verified** (read at `2c90311`, or ran):

- A row with a frame and no value is served as a cache hit today, and the
  estimate counts it as a whole entry (section 8, ran).
- Struct sizes (section 8, ran).
- Such a row is saved as a `null` envelope and restored as a value.
- The Cloud's entry with no value has no frame and no dependencies, and is
  filled in place later; `noValueLocked` is never true for an engine's own row.
- A finished call fills an existing entry in place only when nothing uses it;
  an entry another entry depends on is retired instead.
- "Recipe or handle" for a lazy argument is decided by whether the frame's
  reference is a call or a row.
- Held dependencies skip session-resource requirements, are set from the
  lazy-argument mark, and are saved.
- `RecipeID`, recipe digests and the telemetry walk go through a row using
  only its frame.
- Every `withTools` row has its own copy of its recipe's frames, before and
  after a restart; the estimate does not count frames.
- The LLM payload writes each unloaded tool's recipe ID again, for all
  bindings, on each `withTools` row.
- A term cannot be turned back into a call.
- Exports block rows whose frames nest more than 1 MiB; bundles write no IDs.
- The store and the bundle already carry calls as `callpbv1.Call` text
  (`result_calls`, `TransferredCall`); a recipe ID is a map of calls by digest.
- Schema version bumps wipe old stores and are the usual way to change the
  format; option 2 avoided one with a marker row.

**Inferred** (reasoned, not run):

- Filling a recipe row in place would bring back the `15bba91` regression;
  "the result sits beside it" is the only safe filling.
- The invariant can be kept with one predicate plus `lazyIDFromResultCallRef`.
- Recipe rows are best made at publication and kept out of the e-graph.
- A frame is about 1.2 KB, a recipe row about 2.0 KB.
- All session totals in sections 4 and 5 (they rest on `d`, the calls new per
  step, and on a guessed JSON size per frame).
- Sharing one inline frame between two entries is safe when the frame names
  no row.
- Calls by digest touches only the save's writer and reader, plus a sweep.
- Calls by digest is the natural bundle form.
- What each piece of option 2 becomes (section 7).
- A restored tool binding is loaded from its recipe ID on first use (given as
  background; the core code was not read).

**Unknown**:

- `d`: how many calls differ between one step's recipe and the next. It
  decides every saving above.
- How the ~300 rows split between the 13 large recipes, the ~60 small ones,
  and repeats.
- Whether the 10-16 MB figure includes `self_payload`.
- The size of one frame as JSON with references by number or by digest.
- Whether the LLM values of successive steps share their `call.ID`s in memory.
- Whether the Cloud could carry recipe rows as opaque records; what its pool,
  sizes, placement and held rows would make of them.
- What the ~40 other `noValueLocked` sites would do with an entry that has a
  frame and dependencies.
- Whether anything mutates a stored inline frame after publication.
- Merge on an engine (`dagql/cache_value_merge.go`) was not read beyond its
  no-value checks.

## Open questions for Erik Sipsma

1. **A third kind of entry.** Would you accept an entry that has a frame,
   dependencies and owners but never a value, that no lookup or load may
   return, and that is never filled? If yes: widen `noValueLocked`, or keep
   such entries out of the e-graph and the digest postings altogether, with a
   digest index of their own?
2. **The Cloud and recipe rows.** Could the Cloud store one as an ordinary
   opaque record, or would the pool, the sizes, placement and held rows each
   need to know it has no value?
3. **Calls by digest in a bundle.** Would you rather a bundle carried a list
   of calls by digest beside its values (as it carries `Calls` today), with
   frames naming them by digest? How would the Cloud hold and drop them?
4. **One table or two.** `result_calls` is already "a call's text, by request
   digest, linked to an entry". Should a `recipe_calls` table and it be the
   same table of calls, with `result_calls` only the link?
5. **Sharing frames in memory.** Is it safe for two entries' stored frames to
   point at the same inline `*ResultCall` when that frame names no row? The
   comments say frames are "frozen provenance"
   (`dagql/result_call_frame.go:95-104`) and that such a frame computes the
   same content-preferred digest everywhere
   (`dagql/result_call_saved_form.go:468-473`). What, if anything, writes to a
   stored frame besides its memo fields (`result_call_frame.go:287-314`)?
6. **The estimate.** May an entry's frame count toward its payload bytes
   (`dagql/cache.go:8616`), or should inline frames be a term of their own
   beside the measured 8 KiB (`cache.go:119-136`)?
7. **Schema bump or marker.** For a second change to the saved frame, is a
   cold start on upgrade (27 -> 28) acceptable, or should the marker row of
   option 2 stay?
8. **Payloads.** `PersistEncodeContext.CallID`
   (`dagql/cache_persistence_codec.go:113-122`) is the one place a payload
   writes a recipe-form ID. Should it write into the same table of calls and
   return a digest, so that payloads stop repeating recipes too?

## Recommendation

For Alex to decide. Nothing below is built.

**Do not build option 3.** It felt more principled because every input would
be named the same way. But the thing named is not like the others: it must
never have a value, never be found and never be filled, and the cache has no
such entry today (its nearest relative lives only on the Cloud and follows the
opposite rules). The uniform frame is paid for with a special entry. The
savings it brings are available without it.

**Keep option 2 as deployed.** It is correct and bounded on disk.

**Smallest first step: make the cache count the inline frames it holds.**
Today they are outside the memory bound, and bounding memory is the point of
the whole effort.

```
where:  the two places an entry's payload bytes are set
        (dagql/cache.go:8616, dagql/cache_persistence_import.go:252)
what:   add (number of distinct frames the entry's frame names inline) x ~1.2 KB
how:    the walk exists: inlineCallCounter visits each inline frame once
        (dagql/result_call_saved_form.go:57-107)
effect: the memory prune sees these rows at their real weight;
        the debug dump gives I and, with a set of digests, D and d
        <-- replaces every guessed number in this note with a measured one
change: no format, no new notion, generic dagql
```

**Second step, if the measured memory is worth it: share inline frames by
recipe digest in memory.** One table in the cache, recipe digest -> frame,
consulted where a recipe becomes frames (`dagql/call_request_input.go:79-106`,
`dagql/result_call_saved_form.go:302-319`) and honoured when a frame is cloned
for storing (`dagql/cache.go:8627-8629`). This gives option 3's memory saving
(D frames, not I) without rows. It needs Erik's answer to question 5.

**Third step, only if disk or Cloud bytes still matter after measuring:
replace option 2's IDs with calls by digest**, in the store first, then as the
bundle form with Erik. It deletes option 2's decode-and-compare, its limits
and most of its exceptions, and it is the form that lets these rows reach the
Cloud. Take the LLM payload's copy with it (question 8), or half the bytes
stay.

Option 3 is worth reopening only if Erik wants entries without values for
reasons of his own (question 1). Then lazy references could use them, with
the rules of section 3: never filled, the result beside.
