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
- The **memory** problem is separate, and none of the three forms fixes it by
  itself: today every `withTools` row holds its own copy of its recipe's
  frames, and the cache's memory estimate does not count them. (Section 4.)

Recommendation, in one line: **do not build option 3; count and share the
inline frames in memory first (small, no format change); if disk or Cloud
bytes still matter, replace option 2's IDs with calls by digest.** Details in
the last section. Alex decides.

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

<!-- more sections follow -->
