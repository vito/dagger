# Why check runs stayed held until the session ended

Branch: `vito/dagger:tmp/check-release-study`, on top of 18c3a3b.

- `43c27ea`, `6633708`: EXPERIMENT, for this study only. They add debug
  output to `/debug/dagql/ownership`. `?claim_sites=on` counts each new edge
  claimed under a session's own scope, by `Type.field` and its first callers
  outside dagql. Every request also gets `owner_scope_list`: each owner scope
  with its edges, its pins and whether a release is waiting on a pin.
- `005f5c9`, `2857c47`: the repro test,
  `core/integration/engine_check_ownership_test.go`, run as
  `TestEngine/TestCheckRunResultsAreReleased`.

## Short answer

I could not reproduce the soak's growth at small scale. In every path I could
build, including one shaped like the real one, a check run frees its results
once the run ends. Only these stay held:

- results from the session's own client, which is by design;
- the agent's conversation;
- the per-run workspace setup.

The soak engine held roughly the full tree of every check run. In the repro,
only one setting produces that: scoped release turned off
(`?scoped_release=off`). So in the soak, the client that ran the checks most
likely claimed under the session's own scope. My tests never put it there, and
I do not know what did (Unknown). The added debug output can name the exact
claim site on the real engine.

Separately, once in about 30 agent runs, one owner scope kept a whole run's
results until the session ended. This is a real but rare leak, and its cause
is Unknown.

## The repro

The test uses a nested dev engine. A value workspace holds a Dang `suite`
module shaped like `github.com/dagger/go`'s tests:

- a `Packages` collection of two packages, each with a `Cases` collection of
  10 tests;
- each test is an object whose private fields hold the module's objects;
- the check takes its enclosing collection as an argument, as
  `GoTest.test(selection: GoPackages!)` does;
- every test makes the same shared call (`Mod.run`, like
  `GoModule.runTests`) and then runs an exec of its own;
- the base container comes from another workspace module by DAG address
  (`ws.resolve("dag://base/image").container`, like
  `base = "dag://dagger-dev/go-base"`);
- one test per package fails.

The `runner` module's `check(targets: Artifacts!)` is copied from
`vito/editor`'s check (`matched.asChecks.{{sync.{{id}}}}`, returns Void).

Each mode runs in a session of its own: one warm-up run, then 3 measured runs.
Each measured run changes the workspace, so every check runs again. After each
run the test waits until the ownership counts stop changing.

Measured: what one run of 20 checks adds to what the session holds, once
settled.

| mode | results | session edges | scoped edges | install spans | lazy spans | lazy anchors |
|---|---|---|---|---|---|---|
| agent, edits its workspace then calls `check("suite/**")` as a tool | +6 | +5 | +2* | +19 | +14 | +3 |
| same, agent spawned by a module function (like a staff worker) | +6 | +5 | +2* | +21 | +14 | +3 |
| same, narrowed selection (`suite/**?suite-case=...`) | +6 | +6 | +2* | +22 | +14 | +3 |
| module function `runner.check(targets)` called by the client | +24 | +24 | 0 | +128 | +28 | +11 |
| same, narrowed view | +25 | +25 | 0 | +134 | +29 | +11 |
| session's own client: `asChecks { sync }` (the `dagger check` path) | +165 | +165 | 0 | +461 | +169 | +11 |
| same, narrowed view | +185 | +185 | 0 | +535 | +186 | +10 |
| module function, `?scoped_release=off` (control) | +216 | +216 | 0 | +540 | +216 | +32 |
| agent spawned by a module function, 300 checks per run (150 tests per package, 2 runs) | +6 | | | | | |

\* Each run adds one owner scope for the committed conversation. Its edges
are counted in the "results" column too, so session plus scoped edges come to
more than the results added.

What stays held, by type:

- **Agent (+5–6):** `AgentMessage.message`, `LLM.withResponse`,
  `String.lastReply`, `String.transcript` (from the test reading the
  transcript), and `Module.asModule`. Nothing per check.
- **Module (+24):** per-run setup of the new workspace: `Boolean.exists`,
  `Directory.withDirectory`/`directory`, `Module.asModule`,
  `ModuleSource.asModuleSource`, `_implementationScoped`,
  `Workspace.asWorkspace`, `Artifacts.artifacts`. This does not grow with the
  number of checks (Verified: 20 or 300 checks give the same count).
- **Session's own client (about 8 per check):** `Artifact.__evaluationItems`,
  `Check.__withAddress`, `Check.verify` (the projection, like `GoTest.test`),
  `SuiteCase.get` (like `GoTests.get`), `Check.__run`, `__check_verify` (like
  `GoTest.__check_test`), and `Error.withValue` for failed checks.
- **Scoped release off (about 11 per check):** the above, plus
  `Container.withExec`, `String.stdout`, `Container.withNewFile`, `File.file`,
  `Directory.*`. This is the shape of the soak's list.

## Where each result's edge lands

```
session's own client (CLI) .......................... SESSION
 └─ agent step  scope agent/<key>/<n> ............... released after commit
     ├─ lift "go/**": LLM.artifacts.filterUri ........ step scope
     └─ Editor.check(targets)  ModuleFunction.Call, hands off its return
         └─ client C (runs the function) ............. scope "C"
             │                       released when C is reclaimed
             │                       and its caller holds the return
             ├─ Artifacts.filterTypes / items .................... C
             ├─ Artifact.__evaluationItems, Artifact.value ....... C
             │    └─ GoTests.get, GoTest.test, Check.__withAddress  C
             ├─ Check.sync -> Check.__run ......................... C
             │    └─ GoTest.__check_test on the receiver .......... C
             │        ├─ receiver -> SDK JSON ...... SESSION <-- conversion
             │        │    runs under WithSessionOwnerScope; holds only
             │        │    what the conversion attaches itself
             │        └─ client T (toolchain function) ...... scope "T"
             │             └─ Address.container, Container.withExec,
             │                Directory.*, Query.git ............... T
             │                (inside any GetOrInitArbitrary
             │                 initializer: SESSION <-- by design)
             └─ returns Void: the caller holds nothing
```

What decides each edge:

- **Every edge.** One function records all edges,
  `acquireSessionResultLocked` (dagql/cache.go:967). It records the edge under
  `ownerScope(ctx)`; an empty scope means the session's own (Verified, code).
- **Results C and T make.** A client claims under its own ID only if all of
  these hold (engine/server/client_scope.go:667-672): scoped release is on, it
  has a parent, and its call hands off its return. The scope is chosen once,
  in `initializeClientRuntime` (session.go:1822), and applied to every request
  (session.go:3306-3307). Only `ModuleFunction.Call` makes calls that hand off
  their return (core/modfunc.go:1163). A `FunctionCall` built any other way
  has no return state, so its client claims under the session's own scope.
  That covers decoded calls, and those built at
  core/sdk/dang/v2/entrypoint.go:389 and :750 (Verified, code; unit test at
  engine/server/client_result_scope_test.go:26). The scope is released after
  reclaim, once the caller holds the return (session.go:622,
  client_scope.go:680-685).
- **Results the `Check.sync` path makes in the caller.** `asChecks` selects
  `__evaluationItems` and `Artifact.value` in the caller's context
  (core/schema/artifacts.go:1408, 1424). `sync` selects `__run` there too
  (core/schema/checks.go:100), and `Check.runFunction` selects
  `__check_<fn>` (core/check_projection.go:38). All of these land in C's scope
  (Verified, measured: none of them appear among the session-scope claims in
  module or agent mode). The root mode is the same path run by the session's
  own client, so all of it lands on the session (Verified, measured).
- **What the `Artifacts`/`asChecks` code itself makes.** Same as above: the
  caller's scope (Verified, measured).
- **Paths that write to the session on purpose:**
  - `WithSessionOwnerScope` in every `GetOrInitArbitrary` initializer
    (dagql/cache_arbitrary.go:142);
  - receiver conversion (core/modfunc.go:1467);
  - the session's schema memo (core/function_arg_types.go:104);
  - the workspace-modules memo, unless scoped (core/mcp.go:594-597);
  - IDs named to the model (core/mcp.go:2077);
  - agent.go:1473.

  None of them showed per-check claims in the repro, including the narrowed
  view, where receivers are converted in an `ArtifactView` (Verified,
  measured). Whether the real `github.com/dagger/go` objects attach more
  during receiver conversion is Unknown.

## Q3: does the caller matter?

Yes, in the direction expected. A run from the session's own client, such as
`dagger check`, leaves about 8 results per check on the session: the
`Artifact`/`Check` chain the client selects itself. Its function clients'
work is still released. A run through a module function, or through an
agent's tool, leaves nothing per check (Verified, measured).

For a one-shot CLI this is harmless. In a long session, a check run that
should be released looks like the session's own client ran it, or like scoped
release was off. Which of the two happened in the soak is Unknown.

## The rare leak (Unknown cause)

In one agent session of about eight (about 1 run in 30), run 1 left an extra
owner scope holding 163 results for the rest of the session. They were that
run's `Check.__run`, `__withAddress`, `Check.verify`, `SuiteCase.get`,
`__evaluationItems` and `__check_verify`: the claims of the client running
the checks. It did not happen again in 5 repeats.

Inferred: the client running the checks was not reclaimed, or its release
waited on a pin that never cleared. A lifecycle lease that is never released
would block reclaim (client_scope.go:575). The test now logs
`owner_scope_list`, plus `/debug/client-lifecycle` whenever a scope holds 50
or more results, so the next occurrence names the scope and the client. At
the soak's scale, about 4.5k checks per hour, a rare leak like this adds up,
but as scoped edges, not session edges.

## Proposed fix

1. **First, find the site (smallest change, works for any cause).** Keep the
   claim-site counter and the scope list (commits 43c27ea and 6633708), off
   by default, and run the soak again with `?claim_sites=on`. The top sites
   name the exact code path that puts check results on the session.
   - Cost: one atomic load per new edge while off. While on, one
     `runtime.Callers` call per new edge on the session's own scope.
   - Risk: none to behaviour.
   - Not in its current form for the deploy branch: it lives in dagql but
     only reports.

2. **If the site is a nested client claiming under the session's own scope.**
   This covers a client whose call does not hand off its return, or a client
   that is not a function's. Give every nested client its own scope. When it
   is reclaimed:
   - if its caller takes the return, release the scope, as now;
   - otherwise, move its edges to its parent client's scope, which is the
     session's own for the root.

   Results then live as long as the nearest ancestor that can let them go,
   never longer than now. This needs a generic `MoveOwnerScope(session, from,
   to)` in dagql, about 25 lines (a map union under `sessionMu`), and about
   15 lines in `clientResultOwnerScope` and `finishClientRuntimeReclamation`.
   - Cost: one map union per reclaim.
   - What could break: a nested client that hands a result's ID to its
     parent by a route the engine never sees (stdout, a file), when that
     parent is a function client whose scope is released before the ID is
     used. Today the session keeps such a result. With this change it goes
     with the parent.

   Not built: the soak's site is not confirmed, and I would not ship a
   change of this reach on an inference.

3. **For the rare leak:** nothing to change until `owner_scope_list` names
   the scope.

## Not verified

- The soak's actual claim site: a real `github.com/dagger/go` +
  `vito/editor` run on a long `dagger agent` session was not reproduced.
- Host workspace (`dagger agent` in a checkout): my host-dir fixture's
  modules did not show up in the agent's artifacts, so this path is
  untested.
- Resumed or restored agents.
- Several agents running the same checks at once.
- Whether the soak engine had `?scoped_release=off` set at any point.
- The cause of the rare leak.
