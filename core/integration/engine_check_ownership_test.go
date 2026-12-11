package core

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"dagger.io/dagger"
	"dagger.io/dagger/core"
	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
)

// checkSuiteModule is a workspace module with collections of checks shaped
// as github.com/dagger/go's tests are: packages, each with a collection of
// tests, each test an object whose private fields hold the module's objects
// (its source and base container), and whose check runs one call that all of
// a package's tests share, then an exec of its own. Every run of the suite in
// a new workspace runs every check anew.
const checkSuiteModule = `type Suite {
  packages(ws: Workspace!): Packages! {
    let src = ws.directory(".")
    let base = ws.resolve("dag://base/image").container.withDirectory("/src", src)
    Packages(paths: ["p0", "p1"], module: Mod(source: src, base: base))
  }
}
type Packages @collection {
  pub paths: [String!]! @keys
  pub selection: CollectionDelta @delta
  let module: Mod!
  get(path: String!): Package! @get {
    Package(path: path, tests: Cases(
      names: [%[1]s],
      module: module,
      inputs: Inputs(source: module.source.directory("."), data: module.source.file("input.txt"), dir: path),
    ))
  }
}
type Package {
  pub path: String!
  pub tests: Cases!
}
type Cases @collection {
  pub names: [String!]! @keys
  pub selection: CollectionDelta @delta
  let module: Mod!
  let inputs: Inputs!
  get(name: String!): Case! @get { Case(name: name, module: module, inputs: inputs) }
}
type Case {
  pub name: String!
  let module: Mod!
  let inputs: Inputs!
  pub verify(selection: Packages!): Void @check {
    module.run(inputs).withExec(["sh", "-c", "test -s /in && test " + name + " != c00"]).stdout
    null
  }
}
type Mod {
  pub source: Directory!
  let base: Container!
  pub run(inputs: Inputs!): Container! {
    base.withNewFile("/in", inputs.data.contents + "-" + inputs.dir)
  }
}
type Inputs {
  let source: Directory!
  let data: File!
  let dir: String!
}
`

// checkBaseModule is the workspace module the suite takes its base container
// from by DAG address, as github.com/dagger/go takes its base from
// dag://dagger-dev/go-base.
const checkBaseModule = `type Base {
  pub image: Container! { container.from("%s").withEnvVariable("BASE", "1") }
}
`

// checkHirerModule spawns an agent from a module function, as a staff spawns
// its workers.
const checkHirerModule = `type Hirer {
  pub hire(base: LLM!): Agent! {
    base.spawn(name: "worker")
  }
}
`

// checkRunnerModule runs the checks it is given, as an agent's check tool
// does (github.com/vito/editor's check).
const checkRunnerModule = `type Runner {
  pub check(targets: Artifacts!): Void {
    let matched = targets.filterTypes(["Check"])
    matched.asChecks.{{sync.{{id}}}}
    null
  }
}
`

// topSites returns the n keys of counts with the highest counts.
func topSites(counts map[string]int, n int) []string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > n {
		keys = keys[:n]
	}
	return keys
}

type checkRunOwnership struct {
	Results      int `json:"results"`
	SessionEdges int `json:"session_edges"`
	OwnerScopes  int `json:"owner_scopes"`
	ScopedEdges  int `json:"scoped_edges"`
	InstallSpans int `json:"install_spans"`
	LazySpans    int `json:"lazy_spans"`
	LazyAnchors  int `json:"lazy_anchors"`
}

func (o checkRunOwnership) String() string {
	return fmt.Sprintf("results=%d session_edges=%d owner_scopes=%d scoped_edges=%d install_spans=%d lazy_spans=%d lazy_anchors=%d",
		o.Results, o.SessionEdges, o.OwnerScopes, o.ScopedEdges, o.InstallSpans, o.LazySpans, o.LazyAnchors)
}

// A session that runs a workspace's check collection again and again, as an
// agent does after each edit, should not hold each run's work until it ends.
// This measures what each run leaves the session holding, once every function
// call's client is gone: run through a module function (as an agent's check
// tool runs them), with and without the scoped release, and by the session's
// own client (as `dagger check` runs them).
func (EngineSuite) TestCheckRunResultsAreReleased(ctx context.Context, t *testctx.T) {
	outer := connect(ctx, t)
	e := startClientEngine(ctx, t, outer, "check-ownership")

	const (
		items = 10
		runs  = 3
	)
	var names []string
	for i := range items {
		names = append(names, fmt.Sprintf("%q", fmt.Sprintf("c%02d", i)))
	}
	suite := fmt.Sprintf(checkSuiteModule, strings.Join(names, ", "))
	base := fmt.Sprintf(checkBaseModule, alpineImage)

	read := func(t *testctx.T, query string) checkRunOwnership {
		t.Helper()
		var snapshot struct {
			ScopedResultRelease bool                `json:"scoped_result_release"`
			Sessions            []checkRunOwnership `json:"sessions"`
		}
		require.NoError(t, json.Unmarshal([]byte(e.debugGet(ctx, t, outer, "/debug/dagql/ownership"+query)), &snapshot))
		require.Len(t, snapshot.Sessions, 1)
		return snapshot.Sessions[0]
	}
	// settled is what the session holds once the counts stop changing: every
	// function call's client reclaimed, every deferred release done. The
	// workspace module memo's owner scopes stay.
	settled := func(t *testctx.T) checkRunOwnership {
		t.Helper()
		last := read(t, "")
		stable := 0
		for range 60 {
			time.Sleep(time.Second)
			next := read(t, "")
			if next == last {
				if stable++; stable == 2 {
					return next
				}
			} else {
				stable = 0
			}
			last = next
		}
		require.FailNow(t, "the session's holdings never settled", "%+v", last)
		return last
	}

	type growth struct {
		mode     string
		perRun   []checkRunOwnership
		before   checkRunOwnership
		after    checkRunOwnership
		addTypes map[string]int
	}
	// session runs the suite a warm-up time and then runs times in a session
	// of its own: by the session's own client ("root"), through the runner
	// module's check function ("module"), or by an agent that edits its
	// workspace and then calls the runner's check as a tool ("agent").
	session := func(t *testctx.T, mode, kind string) growth {
		t.Helper()
		client := e.connect(ctx, t, t.TempDir())
		defer func() { require.NoError(t, client.Close()) }()
		runner := core.NewQuery(client).Directory().
			WithNewFile("dagger.json", `{"name":"runner","engineVersion":"latest","sdk":{"source":"dang"}}`).
			WithNewFile("main.dang", checkRunnerModule)
		require.NoError(t, runner.AsModule().Serve(ctx))
		workspace := func(tag string) *core.Directory {
			return core.NewQuery(client).Directory().
				WithNewFile("dagger.toml", "[modules.suite]\nsource = \"./suite\"\n[modules.base]\nsource = \"./base\"\n").
				WithNewFile("suite/dagger-module.toml", "name = \"suite\"\nengineVersion = \"latest\"\n[runtime]\nsource = \"dang\"\n").
				WithNewFile("suite/main.dang", suite).
				WithNewFile("base/dagger-module.toml", "name = \"base\"\nengineVersion = \"latest\"\n[runtime]\nsource = \"dang\"\n").
				WithNewFile("base/main.dang", base).
				WithNewFile("input.txt", tag)
		}

		// A "-narrow" mode selects some of each package's tests, as an agent
		// selects "go/test?go-test=TestX": the checks then run in a filtered
		// view of the collections.
		narrow := strings.HasSuffix(mode, "-narrow")
		var keys []string
		for i := range items - 1 {
			keys = append(keys, fmt.Sprintf("suite-case=c%02d", i))
		}
		filter := "?" + strings.Join(keys, "&")

		var run func(tag string)
		if kind == "agent" || kind == "hired" {
			// The agent's model, recorded: each turn it edits the
			// workspace, then runs the checks with the runner's check tool,
			// as an agent runs github.com/vito/editor's check.
			edits := core.NewQuery(client).Directory().
				WithNewFile("dagger.json", `{"name":"edits","engineVersion":"latest","sdk":{"source":"dang"}}`).
				WithNewFile("main.dang", editsModule)
			require.NoError(t, edits.AsModule().Serve(ctx))
			wsID, err := workspace(mode).AsWorkspace().ID(ctx)
			require.NoError(t, err)
			tags := []string{mode + "-warm"}
			for i := range runs {
				tags = append(tags, fmt.Sprintf("%s-%d", mode, i))
			}
			script := core.NewQuery(client).LLM()
			for _, tag := range tags {
				script = script.WithPrompt("run " + tag)
				editArgs, err := json.Marshal(map[string]string{"tag": tag})
				require.NoError(t, err)
				edit := core.LLMContentBlockInput{Kind: core.LLMContentBlockKindToolCall, CallID: "call_edit_" + tag, ToolName: "edit", Arguments: core.JSON(editArgs)}
				script = script.WithResponse([]core.LLMContentBlockInput{edit}).WithToolResult(edit.CallID, "", false)
				targets := "suite/**"
				if narrow {
					targets += filter
				}
				checkArgs, err := json.Marshal(map[string]string{"targets": targets})
				require.NoError(t, err)
				check := core.LLMContentBlockInput{Kind: core.LLMContentBlockKindToolCall, CallID: "call_check_" + tag, ToolName: "check", Arguments: core.JSON(checkArgs)}
				script = script.WithResponse([]core.LLMContentBlockInput{check}).WithToolResult(check.CallID, "", false)
				script, err = script.WithResponse([]core.LLMContentBlockInput{{Kind: core.LLMContentBlockKindText, Text: "done " + tag}}).Sync(ctx)
				require.NoError(t, err)
			}
			opts := spawnOpts{
				name:    mode,
				model:   cannedRecordingModel(ctx, t, client, script),
				wsID:    wsID,
				toolIDs: []core.ID{queryID(ctx, t, client, `{ edits { id } }`, "edits.id"), queryID(ctx, t, client, `{ runner { id } }`, "runner.id")},
			}
			var agent *agentHandle
			if kind == "agent" {
				agent = spawnAgent(ctx, t, client, opts)
			} else {
				// Spawned by a module function, as a staff worker is
				// (github.com/vito/agents/staff's spawn).
				hirer := core.NewQuery(client).Directory().
					WithNewFile("dagger.json", `{"name":"hirer","engineVersion":"latest","sdk":{"source":"dang"}}`).
					WithNewFile("main.dang", checkHirerModule)
				require.NoError(t, hirer.AsModule().Serve(ctx))
				var base struct {
					LLM struct {
						WithWorkspace struct {
							WithTools struct {
								WithTools struct{ ID string }
							}
						}
					}
				}
				require.NoError(t, client.Do(ctx, &dagger.Request{
					Query: `query($model: String!, $ws: ID!, $t0: ID!, $t1: ID!) { llm(model: $model) { withWorkspace(workspace: $ws) { withTools(object: $t0) { withTools(object: $t1) { id } } } } }`,
					Variables: map[string]any{"model": opts.model, "ws": string(opts.wsID), "t0": string(opts.toolIDs[0]), "t1": string(opts.toolIDs[1])},
				}, &dagger.Response{Data: &base}))
				var hired struct{ Hirer struct{ Hire struct{ ID string } } }
				require.NoError(t, client.Do(ctx, &dagger.Request{
					Query:     `query($base: ID!) { hirer { hire(base: $base) { id } } }`,
					Variables: map[string]any{"base": base.LLM.WithWorkspace.WithTools.WithTools.ID},
				}, &dagger.Response{Data: &hired}))
				agent = ownedAgent(ctx, t, client, hired.Hirer.Hire.ID)
			}
			run = func(tag string) {
				t.Helper()
				_, got, err := agent.sendAndWait(ctx, t, "run "+tag)
				require.NoError(t, err)
				require.Equal(t, "done "+tag, got)
				transcript, _ := agent.snapshot(ctx, t)
				if tag == mode+"-warm" {
					t.Logf("%s: transcript after the warm-up turn: %s", mode, transcript)
				}
				require.NotContains(t, transcript, "no artifact matches")
			}
		}
		if run == nil {
		run = func(tag string) {
			t.Helper()
			artifacts := workspace(tag).AsWorkspace().Artifacts()
			checks := 2 * items
			if narrow {
				artifacts = artifacts.FilterURI(filter)
				checks = 2 * (items - 1)
			}
			id, err := artifacts.ID(ctx)
			require.NoError(t, err)
			vars := map[string]any{"id": id}
			if kind == "module" {
				var res struct{ Runner struct{ Check *string } }
				require.NoError(t, client.Do(ctx, &dagger.Request{
					Query:     `query($id: ID!) { runner { check(targets: $id) } }`,
					Variables: vars,
				}, &dagger.Response{Data: &res}))
				return
			}
			var res struct {
				Node struct {
					FilterTypes struct {
						AsChecks []struct{ Sync struct{ Pass bool } }
					}
				}
			}
			require.NoError(t, client.Do(ctx, &dagger.Request{
				Query:     `query($id: ID!) { node(id: $id) { ... on Artifacts { filterTypes(types: ["Check"]) { asChecks { sync { pass } } } } } }`,
				Variables: vars,
			}, &dagger.Response{Data: &res}))
			require.Len(t, res.Node.FilterTypes.AsChecks, checks)
			passed := 0
			for _, check := range res.Node.FilterTypes.AsChecks {
				if check.Sync.Pass {
					passed++
				}
			}
			// c00 fails in each package, as some tests do while an agent
			// works.
			require.Equal(t, checks-2, passed)
		}
		}

		run(mode + "-warm")
		before := settled(t)
		heldBefore := e.heldSnapshot(ctx, t, outer)
		out := growth{mode: mode, before: before}
		// EXPERIMENT (check-release-study): count where the runs' claims
		// under the session's own scope are made.
		e.debugGet(ctx, t, outer, "/debug/dagql/ownership?claim_sites=on")
		for i := range runs {
			run(fmt.Sprintf("%s-%d", mode, i))
			out.perRun = append(out.perRun, settled(t))
			// EXPERIMENT (check-release-study): the owner scopes still
			// holding results, and the clients, when one holds many.
			var scopes struct {
				List []string `json:"owner_scope_list"`
			}
			require.NoError(t, json.Unmarshal([]byte(e.debugGet(ctx, t, outer, "/debug/dagql/ownership")), &scopes))
			t.Logf("%s: after run %d, owner scopes: %s", mode, i+1, strings.Join(scopes.List, "; "))
			for _, scope := range scopes.List {
				var n int
				if _, err := fmt.Sscanf(scope[strings.Index(scope, " edges=")+1:], "edges=%d", &n); err == nil && n >= 50 {
					lifecycle := e.debugGet(ctx, t, outer, "/debug/client-lifecycle")
					if len(lifecycle) > 6000 {
						lifecycle = lifecycle[:6000]
					}
					t.Logf("%s: a scope holds %d results; client lifecycle: %s", mode, n, lifecycle)
					break
				}
			}
		}
		out.after = out.perRun[len(out.perRun)-1]
		var sites struct {
			Sites map[string]int `json:"session_claim_sites"`
		}
		require.NoError(t, json.Unmarshal([]byte(e.debugGet(ctx, t, outer, "/debug/dagql/ownership")), &sites))
		e.debugGet(ctx, t, outer, "/debug/dagql/ownership?claim_sites=off")
		t.Logf("%s: claims under the session's own scope in %d runs, by site:", mode, runs)
		for _, site := range topSites(sites.Sites, 25) {
			t.Logf("%s:   %5d %s", mode, sites.Sites[site], site)
		}
		heldAfter := e.heldSnapshot(ctx, t, outer)
		out.addTypes = map[string]int{}
		for id := range heldAfter.held {
			if !heldBefore.held[id] {
				out.addTypes[heldAfter.results[id].kind()]++
			}
		}
		for id := range heldBefore.held {
			if !heldAfter.held[id] {
				out.addTypes[heldBefore.results[id].kind()]--
			}
		}
		t.Logf("%s: before: %s", mode, before)
		for i, o := range out.perRun {
			t.Logf("%s: after run %d: %s", mode, i+1, o)
		}
		t.Logf("%s: per run of %d checks: %+.1f results, %+.1f session edges, %+.1f scoped edges, %+.1f install spans, %+.1f lazy spans, %+.1f lazy anchors",
			mode, 2*items,
			float64(out.after.Results-before.Results)/runs,
			float64(out.after.SessionEdges-before.SessionEdges)/runs,
			float64(out.after.ScopedEdges-before.ScopedEdges)/runs,
			float64(out.after.InstallSpans-before.InstallSpans)/runs,
			float64(out.after.LazySpans-before.LazySpans)/runs,
			float64(out.after.LazyAnchors-before.LazyAnchors)/runs)
		t.Logf("%s: held after %d runs and not before, by type and field: %s", mode, runs, formatHeldTypes(out.addTypes, 40))
		return out
	}

	require.Len(t, names, items)
	rootNarrow := session(t, "root-narrow", "root")
	moduleNarrow := session(t, "module-narrow", "module")
	agentNarrow := session(t, "agent-narrow", "agent")
	hired := session(t, "hired", "hired")
	agent := session(t, "agent", "agent")
	cli := session(t, "root", "root")
	module := session(t, "module", "module")
	e.debugGet(ctx, t, outer, "/debug/dagql/ownership?scoped_release=off")
	off := session(t, "module-off", "module")
	e.debugGet(ctx, t, outer, "/debug/dagql/ownership?scoped_release=on")

	perRun := func(g growth) float64 { return float64(g.after.Results-g.before.Results) / runs }
	t.Logf("results added per run: root-narrow=%.1f module-narrow=%.1f agent-narrow=%.1f hired=%.1f agent=%.1f module=%.1f root=%.1f module-off=%.1f",
		perRun(rootNarrow), perRun(moduleNarrow), perRun(agentNarrow), perRun(hired), perRun(agent), perRun(module), perRun(cli), perRun(off))
}
