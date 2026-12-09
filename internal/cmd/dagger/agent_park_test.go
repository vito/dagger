package daggercmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dagger.io/dagger"

	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/agentcontrol"
	"github.com/dagger/dagger/engine/client"
	"github.com/stretchr/testify/require"
)

func TestCheckpointConnectionIgnoresCheckoutModules(t *testing.T) {
	const otherModule = "github.com/example/B@main"
	t.Setenv("DAGGER_MODULE", otherModule)
	params, err := engineClientParams(client.Params{
		ExtraModules:         []engine.ExtraModule{{Ref: "./B"}},
		LoadWorkspaceModules: true, WorkspaceModuleScope: "B",
		LLMConfig: &engine.LLMConfig{},
	})
	require.NoError(t, err)
	require.Equal(t, otherModule, params.Module, "ordinary session honors DAGGER_MODULE")
	// Inspect the parameters actually handed to the fresh session opener,
	// including when the previous session had an explicit main module.
	e := &commandEngine{ctx: t.Context(), params: params, open: func(_ context.Context, p client.Params, _ engineSessionOpts) (*engineSession, error) {
		require.Empty(t, p.Module)
		require.Empty(t, p.ExtraModules)
		require.Empty(t, p.WorkspaceModuleScope)
		require.True(t, p.SkipWorkspaceModules)
		require.False(t, p.LoadWorkspaceModules)
		require.Same(t, params.LLMConfig, p.LLMConfig)
		return &engineSession{}, nil
	}}
	_, err = e.connect(t.Context(), true)
	require.NoError(t, err)
	e.endSess(nil)

	// Shell startup must introspect only core and start at cwd, even if
	// DAGGER_MODULE isn't a local directory. The stub rejects every load,
	// discovery or module serve request.
	dag := checkpointTestClient(t, func(q dagger.Request) (int, string) {
		require.Equal(t, loadTypeDefsQuery, q.Query)
		return 200, `{"data":{"typeDefs":[{"name":"Query","kind":"OBJECT_KIND","asObject":{"name":"Query"}}]}}`
	})
	h := newInteractivePromptHandler(dag, interactivePromptModeOpts{restore: traceRestore{traceID: "trace"}})
	require.NoError(t, h.loadInitialDefs(t.Context(), true))
	cwd, err := os.Getwd()
	require.NoError(t, err)
	require.Equal(t, cwd, h.Pwd())
}

func TestCheckpointShellRetainsOnlyLocalPaths(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, name), 0700))
	}
	src := localSourceContext{Root: dir}
	local := func(path string) shellWorkdir { return shellWorkdir{Context: src, Path: path, Module: "old"} }
	h := &shellCallHandler{moduleURL: "https://example.com/B", initwd: local("/"), wd: local("/b"), oldwd: local("/a"), state: NewStateStore(nil)}
	h.modDefs.Store("old", &moduleDef{})
	key := h.state.Store(ShellState{ModDigest: "old"})
	coreKey := h.state.Store(ShellState{Calls: []FunctionCall{{Name: "version"}}})
	def := &moduleDef{}
	require.NoError(t, h.useCheckpointShell(def))
	require.True(t, h.noModule)
	require.Nil(t, h.loadModDef("old"))
	require.Equal(t, filepath.Join(dir, "b"), h.Pwd())
	require.NoError(t, h.ChangeDir(t.Context(), "-"))
	require.Equal(t, filepath.Join(dir, "a"), h.Pwd())
	require.Same(t, def, h.GetDef(nil))
	_, err := h.state.Load(key)
	require.ErrorContains(t, err, "previous engine session")
	_, err = h.state.Load(coreKey)
	require.NoError(t, err)
	// Removed and remote workdirs fall back to the initial local one,
	// not a dangling oldwd whose Context panics on the next cd -.
	h.wd, h.oldwd = local("/removed"), shellWorkdir{Context: gitSourceContext{Root: "https://example.com/repo"}}
	require.NoError(t, h.useCheckpointShell(def))
	require.Equal(t, dir, h.Pwd())
	require.NoError(t, h.ChangeDir(t.Context(), "-"))
	require.Equal(t, dir, h.Pwd())
}

func TestRetireSessionWhilePromptRemainsOpen(t *testing.T) {
	prompt := t.Context()
	for range 10 {
		s, err := newRestoringLLMSession(prompt, nil, nil, nil)
		require.NoError(t, err)
		s.retire()
		require.Error(t, s.plumbingCtx.Err())
		require.NoError(t, prompt.Err())
	}
}

func TestAgentRotateTurns(t *testing.T) {
	require.Equal(t, 10, agentRotateTurns(""))
	for _, v := range []string{"0", "-1", "never", "999999999999999999999999"} {
		require.Zero(t, agentRotateTurns(v))
	}
	require.Equal(t, 10, agentRotateTurns("10"))
	p := &agentParker{rotateTurns: 10, active: 1, engine: &commandEngine{}}
	for range 9 {
		p.completedTurn()
	}
	p.leave()
	require.Nil(t, p.timer, "idle disabled and not due")
	h := &shellCallHandler{parker: p}
	release := h.reserveRotationWork()
	leave, err := p.enter(t.Context())
	require.NoError(t, err)
	p.completedTurn()
	leave()
	require.Nil(t, p.timer, "an already scheduled async edit holds the session open")
	release()
	require.NotNil(t, p.timer, "last admission schedules the due rotation even with idle disabled")
	p.stop()
}

func TestParkSealAbandonedBeforeAdmission(t *testing.T) {
	for _, lostSealReply := range []bool{false, true} {
		p := &agentParker{ctx: t.Context(), handler: &shellCallHandler{}}
		var aborts int
		p.handler.dag = checkpointTestClient(t, func(req dagger.Request) (int, string) {
			require.Contains(t, req.Query, "__agentParkFinish")
			vars := req.Variables.(map[string]any)
			require.Equal(t, "approved", vars["revision"])
			if vars["seal"] == true {
				if lostSealReply {
					return 200, `{"data":{}}`
				}
				p.mu.Lock()
				p.generation++ // work announced during the successful seal
				p.mu.Unlock()
			} else {
				aborts++
				if aborts <= 2 {
					return 200, `{"data":{}}` // abort acknowledgement also lost
				}
			}
			return 200, `{"data":{"ok":true}}`
		})
		p.connMu.Lock()
		p.mu.Lock()
		err := p.sealParkLocked(p.generation, "approved")
		p.mu.Unlock()
		p.connMu.Unlock()
		require.Error(t, err)
		require.Equal(t, "approved", p.abortRevision)
		_, err = p.enter(t.Context())
		require.Error(t, err, "do not admit work with an uncertain writer")
		require.Zero(t, p.active)
		leave, err := p.enter(t.Context())
		require.NoError(t, err)
		require.Empty(t, p.abortRevision)
		require.Equal(t, 3, aborts)
		leave()
	}
}

func TestRotationDefersPassiveLogWake(t *testing.T) {
	r := &commandReads{}
	r.rotationParked.Store(true)
	r.wake() // no engine, no goroutine and no attempt to reconnect
	require.False(t, r.waking.Load())
}

func TestRotationKeepsAcceptedFollowupAlive(t *testing.T) {
	s, agents := testSession(t, "chief")
	a := agents[0]
	rt := runtimeOf(t, a)
	rt.delivered = make(chan string) // block the accepted send past the turn boundary
	p := &agentParker{rotateTurns: 1, active: 1, engine: &commandEngine{}}
	s.shell = &shellCallHandler{parker: p}
	a.beginTurn(func(error) {})
	require.True(t, a.Submit("follow-up"))
	a.endTurn()
	p.completedTurn()
	p.leave()
	p.mu.Lock()
	active, armed := p.active, p.timer != nil
	p.mu.Unlock()
	require.Equal(t, 1, active)
	require.False(t, armed)
	require.Equal(t, "follow-up", rt.awaitSend(t))
	require.Eventually(t, func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.active == 0 && p.timer != nil }, time.Second, time.Millisecond)
	p.stop()
}

func TestCheckRotationRoster(t *testing.T) {
	const route = `{"model":"local","provider":"openai","reasoningEffort":"low"}`
	for _, tc := range []struct {
		state, route string
		safe         bool
	}{
		{"IDLE", route, true}, {"RUNNING", route, false}, {"PAUSED", route, false}, {"FAILED", route, false}, {"STOPPED", route, false},
		{"IDLE", `{ "model":"other","provider":"openai","reasoningEffort":"low" }`, false},
		{"IDLE", `{ "model":"local","provider":"other","reasoningEffort":"low" }`, false},
		{"IDLE", `{ "model":"local","provider":"openai","reasoningEffort":"high" }`, false},
	} {
		dag := checkpointTestClient(t, func(req dagger.Request) (int, string) {
			require.Contains(t, req.Query, "__agentCheckpointAgents")
			return 200, fmt.Sprintf(`{"data":{"servicesIdle":true,"default":%s,"agents":[{"state":"IDLE","baseline":{"kind":"Workspace"},"snapshot":%s},{"state":%q,"baseline":{"kind":"Workspace"},"snapshot":%s}]}}`, route, route, tc.state, tc.route)
		})
		err := checkRotationRoster(t.Context(), dag)
		if tc.safe {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}
}

func TestRotationRefusesUnknownWorkspaceBoundary(t *testing.T) {
	dag := checkpointTestClient(t, func(req dagger.Request) (int, string) {
		require.Contains(t, req.Query, "__agentWorkspaceBaseline")
		return 200, `{"data":{"servicesIdle":true,"default":{"model":"m","provider":"p"},"agents":[{"state":"IDLE","snapshot":{"model":"m","provider":"p"},"baseline":null}]}}`
	})
	require.ErrorContains(t, checkRotationRoster(t.Context(), dag), "no authoritative workspace save baseline")
}

type fakeAgentControl struct {
	agents []agentcontrol.Agent
	edges  []agentcontrol.Subscription
}

func (f fakeAgentControl) AgentControl() ([]agentcontrol.Agent, []agentcontrol.Subscription, error) {
	return f.agents, f.edges, nil
}

func parkTestAgent(session, incarnation, handle, state string, rev int64, at time.Time) agentcontrol.Agent {
	return agentcontrol.Agent{
		Key: agentcontrol.Key{
			Namespace: agentcontrol.Namespace{Session: session, Trace: "trace", Incarnation: incarnation},
			Handle:    handle,
		},
		Revision: rev, Name: handle, State: state, Digest: "xxh3:" + handle, Activity: at,
	}
}

// TestParkedAgentsSelectsTheClosedSession: a rejoin restores the agents of
// the session it closed, by their latest records, and the subscriptions
// between them; another session's records in the same trace (an earlier
// one, before an earlier rejoin) are left alone.
func TestParkedAgentsSelectsTheClosedSession(t *testing.T) {
	t0 := time.Unix(1000, 0)
	earlier := parkTestAgent("s1", "i1", "chief", "STOPPED", 9, t0)
	earlier.StopReason, earlier.PreTeardownState = "SESSION", "IDLE"
	chief := parkTestAgent("s2", "i2", "chief", "RUNNING", 3, t0.Add(time.Minute))
	chiefIdle := parkTestAgent("s2", "i2", "chief", "IDLE", 4, t0.Add(2*time.Minute))
	worker := parkTestAgent("s2", "i2", "worker", "IDLE", 2, t0.Add(time.Minute))
	otherTrace := parkTestAgent("s2", "i2", "stray", "IDLE", 1, t0)
	otherTrace.Trace = "elsewhere"

	ns := chief.Namespace
	edge := agentcontrol.Subscription{EdgeKey: agentcontrol.EdgeKey{Namespace: ns, Watched: "worker", Subscriber: "chief"}, Revision: 1, States: []string{"IDLE"}}
	removed := agentcontrol.Subscription{EdgeKey: agentcontrol.EdgeKey{Namespace: ns, Watched: "chief", Subscriber: "worker"}, Revision: 2}
	oldEdge := agentcontrol.Subscription{EdgeKey: agentcontrol.EdgeKey{Namespace: earlier.Namespace, Watched: "worker", Subscriber: "chief"}, Revision: 1, States: []string{"IDLE"}}

	agents, edges := parkedAgents(fakeAgentControl{
		agents: []agentcontrol.Agent{earlier, chief, worker, chiefIdle, otherTrace},
		edges:  []agentcontrol.Subscription{edge, removed, oldEdge},
	}, "s2", "trace")

	require.Len(t, agents, 2)
	require.Equal(t, "chief", agents[0].Handle)
	require.Equal(t, "IDLE", agents[0].State, "the latest record wins")
	require.Equal(t, int64(4), agents[0].Revision)
	require.Equal(t, "worker", agents[1].Handle)
	require.Equal(t, []agentcontrol.Subscription{edge}, edges,
		"only the session's live edges: no removal tombstones, no other session's edges")
}

// TestCarryConversationState: what only the client knows about a
// conversation follows it into the session that replaced the closed one.
func TestCarryConversationState(t *testing.T) {
	old := &LLMSession{}
	prev := old.newAgent("agent")
	prev.agentHandle = "h1"
	prev.autoCompact = false
	prev.references = []referenceInfo{{original: "~/notes.md", mount: ".refs/~/notes.md"}}
	prev.prevContextTokens, prev.prevStepContext = 1200, 300
	old.agents = []*sessionAgent{prev}

	s := &LLMSession{}
	placeholder := s.newAgent("agent")
	restored := s.newAgent("agent")
	restored.agentHandle = "h1"
	unrelated := s.newAgent("worker")
	unrelated.agentHandle = "h2"
	s.agents = []*sessionAgent{placeholder, restored, unrelated}

	carryConversationState(old, s)

	require.False(t, restored.ShouldAutocompact())
	require.Equal(t, prev.references, restored.references)
	require.Equal(t, 1200, restored.prevContextTokens)
	require.Equal(t, 300, restored.prevStepContext)
	require.True(t, unrelated.ShouldAutocompact(), "a conversation with no predecessor keeps its defaults")
	require.True(t, placeholder.ShouldAutocompact())
}
