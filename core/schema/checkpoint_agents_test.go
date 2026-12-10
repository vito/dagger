package schema

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/containerd/containerd/v2/core/leases"
	"github.com/dagger/dagger/core"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
	"github.com/dagger/dagger/engine/snapshots"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

// Runtime/codec boundary test, not a fixture for staff or workspace persistence.
// The codec callback uses a fresh owner-marked conversation in another cache.
func TestCheckpointAgentsFreshRegistry(t *testing.T) {
	testCheckpointRegistry(t, core.CaptureCheckpointAgents, core.RestoreCheckpointAgents)
}

// Exercise the operator path without a provider or trace archive. Two resumed
// sessions may both read the same receipt, but only one can advance it.
func TestAutomaticAgentCheckpoint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	t.Setenv("_DAGGER_AGENT_CHECKPOINT_DIR", dir)
	// This writer-lifetime test has no live provider. Classify the seed
	// unambiguously as a recording even before its first model step.
	t.Setenv("_DAGGER_RECORDING_CHECKPOINT_DIR", t.TempDir())
	const tid = "1234567890abcdef1234567890abcdef"
	const fork = "abcdefabcdef1234567890abcdef1234"
	store, err := core.OpenCheckpointStore(dir)
	require.NoError(t, err)
	session := func(name, traceID string) (context.Context, *dagql.Server, *core.Query, *core.AgentRuntimes) {
		cache, err := dagql.NewCache(t.Context(), "", nil, nil)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, cache.Close(context.Background())) })
		ctx, srv, ars := agentIdentitySession(t, cache, name)
		id, err := trace.TraceIDFromHex(traceID)
		require.NoError(t, err)
		ctx = trace.ContextWithSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{TraceID: id, SpanID: trace.SpanID{1}}))
		q, err := core.CurrentQuery(ctx)
		require.NoError(t, err)
		return ctx, srv, q, ars
	}
	start := func(ctx context.Context, q *core.Query) {
		on, err := core.StartAgentCheckpoint(ctx, q)
		require.NoError(t, err)
		require.True(t, on)
	}
	ctx, srv, q, src := session("fresh", tid)
	var oldClientStarted dagql.Boolean
	require.NoError(t, srv.Select(ctx, srv.Root(), &oldClientStarted, dagql.Selector{Field: "__agentCheckpointStart"}))
	require.False(t, bool(oldClientStarted), "old clients do not report their save boundaries")
	noWriter, err := core.FlushAgentCheckpoint(ctx, q)
	require.NoError(t, err)
	require.Empty(t, noWriter)
	// Saving outlives Start's resolver lease. It must both mask the released
	// lazy scope and acquire/release an independent scope on every capture.
	var acquired, released atomic.Int32
	registration := dagql.ContextWithOperationLeaseProvider(ctx, dagql.OperationLeaseProviderFunc(func(ctx context.Context) (context.Context, func(context.Context) error, error) {
		if snapshots.HasLazyLease(ctx) {
			return ctx, nil, errors.New("inherited stale operation lease")
		}
		acquired.Add(1)
		return leases.WithLease(ctx, "save"), func(context.Context) error { released.Add(1); return nil }, nil
	}))
	registration, releaseRequest, err := snapshots.WithLazyLease(registration, struct{ leases.Manager }{})
	require.NoError(t, err)
	start(registration, q)
	require.NoError(t, releaseRequest(ctx))
	var seed dagql.ObjectResult[*core.LLM]
	require.NoError(t, srv.Select(ctx, srv.Root(), &seed, dagql.Selector{Field: "llm", Args: []dagql.NamedInput{{Name: "model", Value: dagql.Opt(dagql.String("recording/W10="))}}}))
	agent, err := spawnIdentityAgent(ctx, srv, seed)
	require.NoError(t, err)
	// A safe boundary publishes automatically, with no flush or save call.
	require.Eventually(t, func() bool {
		_, _, err := store.Load(core.WithCheckpointModel(ctx, "", ""), "trace-"+tid)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	settled, err := core.FlushAgentCheckpoint(ctx, q)
	require.NoError(t, err)
	runtime, err := src.Require(ctx, agent)
	require.NoError(t, err)
	_, err = runtime.BeginConversationEdit(ctx, "unfinished")
	require.NoError(t, err)
	_, err = core.FlushAgentCheckpoint(ctx, q)
	require.ErrorContains(t, err, "committed turn boundary")
	require.NoError(t, src.KillAll(ctx, errors.New("disconnect")))
	require.GreaterOrEqual(t, acquired.Load(), int32(2))
	require.Equal(t, acquired.Load(), released.Load())
	first, _, err := store.Load(core.WithCheckpointModel(ctx, "", ""), "trace-"+tid)
	require.NoError(t, err)
	require.Equal(t, settled, first.String(), "a failed cut must leave the last valid head intact")
	a, _, qa, _ := session("unpark", tid)
	b, _, qb, _ := session("stale", tid)
	c, _, qc, _ := session("fork", fork)
	for _, s := range []struct {
		ctx context.Context
		q   *core.Query
	}{{a, qa}, {c, qc}} {
		rev, err := core.RestoreAgentCheckpoint(s.ctx, s.q, tid)
		require.NoError(t, err)
		require.Equal(t, first.String(), rev)
	}
	start(a, qa)
	rev, err := core.FlushAgentCheckpoint(a, qa)
	require.NoError(t, err)
	require.NotEqual(t, first.String(), rev)
	// The head advanced while b was parked. Rejoin must install exactly the
	// approved revision or refuse before installing anything. Explicit
	// resume still restores the newer head.
	rejoined, err := core.RejoinAgentCheckpoint(b, qb, tid, first.String())
	require.ErrorContains(t, err, "head changed")
	require.Empty(t, rejoined)
	explicit, _, qe, _ := session("explicit", fork)
	latest, err := core.RestoreAgentCheckpoint(explicit, qe, tid)
	require.NoError(t, err)
	require.Equal(t, rev, latest)
	// Refusal did not partially install the stale roster. Rejoin can still
	// install a matching receipt into the same destination registry.
	rejoined, err = core.RejoinAgentCheckpoint(b, qb, tid, latest)
	require.NoError(t, err)
	require.Equal(t, latest, rejoined)
	// If a different writer wins after the read, the synchronous rejoin
	// flush must refuse before the CLI attaches any conversations.
	rev, err = core.FlushAgentCheckpoint(a, qa)
	require.NoError(t, err)
	start(b, qb)
	_, err = core.FlushAgentCheckpoint(b, qb)
	require.ErrorContains(t, err, "head changed")
	start(c, qc)
	_, err = core.FlushAgentCheckpoint(c, qc)
	require.NoError(t, err)
	last, _, err := store.Load(core.WithCheckpointModel(a, "", ""), "trace-"+tid)
	require.NoError(t, err)
	require.Equal(t, rev, last.String())
	// Only the absence of a head allows fallback; a torn/corrupt head never does.
	d, _, qd, _ := session("damaged", fork)
	const missing = "11111111111111111111111111111111"
	rev, err = core.RestoreAgentCheckpoint(d, qd, missing)
	require.NoError(t, err)
	require.Empty(t, rev)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "heads", "trace-"+missing), []byte("bad"), 0600))
	_, err = core.RestoreAgentCheckpoint(d, qd, missing)
	require.ErrorContains(t, err, "corrupt checkpoint")
}

// Infer core's private roster and edge types. The fixture assigns each tip a
// test-only row, never a source engine ID; the runtime test needn't export or
// duplicate the projection codec.
func testCheckpointRegistry[R any, E comparable](t *testing.T,
	capture func(context.Context, func(string, dagql.AnyObjectResult) (E, error)) (*R, error),
	restore func(context.Context, *R, func(context.Context, E) (dagql.ObjectResult[*core.LLM], error), func(context.Context, E) (dagql.ObjectResult[*core.Workspace], error)) error,
) {
	makeCache := func() *dagql.Cache {
		cache, err := dagql.NewCache(t.Context(), "", nil, nil)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, cache.Close(context.Background())) })
		return cache
	}
	srcCtx, src, ars := agentIdentitySession(t, makeCache(), "checkpoint-source")
	workspace := func(ctx context.Context, srv *dagql.Server) dagql.ObjectResult[*core.Workspace] {
		dagql.Fields[*core.Query]{dagql.Func("__testWorkspace", func(context.Context, *core.Query, struct{}) (*core.Workspace, error) {
			return &core.Workspace{Cwd: "."}, nil
		})}.Install(srv)
		var ws dagql.ObjectResult[*core.Workspace]
		require.NoError(t, srv.Select(ctx, srv.Root(), &ws, dagql.Selector{Field: "__testWorkspace"}))
		return ws
	}
	wsID, err := workspace(srcCtx, src).ID()
	require.NoError(t, err)
	var bound dagql.ObjectResult[*core.LLM]
	require.NoError(t, src.Select(srcCtx, agentIdentityLLM(t, srcCtx, src), &bound, dagql.Selector{Field: "withWorkspace", Args: []dagql.NamedInput{{Name: "workspace", Value: dagql.NewID[*core.Workspace](wsID)}}}))
	chief, err := spawnIdentityAgent(srcCtx, src, bound, dagql.NamedInput{Name: "name", Value: dagql.Opt(dagql.String("chief"))})
	require.NoError(t, err)
	worker, err := spawnIdentityAgent(core.AgentToContext(srcCtx, chief), src, agentIdentityLLM(t, srcCtx, src), dagql.NamedInput{Name: "name", Value: dagql.Opt(dagql.String("worker"))})
	require.NoError(t, err)
	wr, err := ars.Require(srcCtx, worker)
	require.NoError(t, err)
	require.NoError(t, wr.Pause())
	require.NoError(t, ars.Notify(srcCtx, worker, chief, []core.AgentState{core.AgentStateIdle}))
	msg, err := ars.Send(core.AgentToContext(srcCtx, chief), worker, "queued once", "")
	require.NoError(t, err)
	require.Equal(t, "#1", msg.Ref)
	for _, agent := range []dagql.ObjectResult[*core.Agent]{chief, worker} {
		id, err := agent.ID()
		require.NoError(t, err)
		h, err := core.CheckpointAgentHandle(srcCtx, id)
		require.NoError(t, err)
		require.Equal(t, agent.Self().Handle, h)
		recipe, err := agent.RecipeID(srcCtx)
		require.NoError(t, err)
		h, err = core.CheckpointAgentHandle(srcCtx, recipe)
		require.NoError(t, err)
		require.Equal(t, agent.Self().Handle, h)
	}
	owners := map[E]string{}
	put := func(h string, value dagql.AnyObjectResult) (E, error) {
		switch v := value.(type) {
		case dagql.ObjectResult[*core.LLM]:
			require.Equal(t, h, v.Self().OwnerAgentHandle)
		case dagql.ObjectResult[*core.Workspace]:
			require.Equal(t, chief.Self().Handle+":baseline", h)
		default:
			t.Fatalf("unexpected projection %T", v)
		}
		for edge, owner := range owners {
			if h == owner {
				return edge, nil
			}
		}
		var edge E
		err := json.Unmarshal([]byte(fmt.Sprintf(`{"row":%d}`, len(owners)+1)), &edge)
		owners[edge] = h
		return edge, err
	}
	var cut *R
	require.Eventually(t, func() bool { cut, err = capture(srcCtx, put); return err == nil }, time.Second, 5*time.Millisecond, "%v", err)
	destCache := makeCache()
	dstCtx, dst, dstArs := agentIdentitySession(t, destCache, "checkpoint-dest")
	// No partially restored peers, even when get needs a cyclic reference or
	// aborts on the second member. A retry in the same empty registry is OK.
	newWorkspace := workspace(dstCtx, dst)
	openWorkspace := func(_ context.Context, edge E) (dagql.ObjectResult[*core.Workspace], error) {
		require.Equal(t, chief.Self().Handle+":baseline", owners[edge])
		return newWorkspace, nil
	}
	var n int
	var peerID, abortedID *call.ID
	var peerRecipe *call.ID
	broken := errors.New("missing conversation")
	open := func(ctx context.Context, edge E) (dagql.ObjectResult[*core.LLM], error) {
		for _, member := range []string{chief.Self().Handle, worker.Self().Handle} {
			id, err := core.CheckpointAgentID(ctx, member)
			require.NoError(t, err)
			obj, err := dagql.NewID[*core.Agent](id).Load(ctx, dst)
			require.NoError(t, err)
			_, found, err := dstArs.Get(ctx, obj)
			require.NoError(t, err)
			require.False(t, found)
			require.Equal(t, member, obj.Self().Handle)
			peerID = id
			peerRecipe, err = obj.RecipeID(ctx)
			require.NoError(t, err)
		}
		return core.WithLLMOwnerAgent(ctx, agentIdentityLLM(t, ctx, dst), owners[edge])
	}
	err = restore(dstCtx, cut, func(ctx context.Context, edge E) (dagql.ObjectResult[*core.LLM], error) {
		n++
		if n == 2 {
			return dagql.ObjectResult[*core.LLM]{}, broken
		}
		return open(ctx, edge)
	}, openWorkspace)
	require.ErrorIs(t, err, broken)
	abortedID = peerID
	_, err = dst.Load(dstCtx, abortedID)
	require.Error(t, err, "a failed stage must not leave an agent authority")
	require.NoError(t, restore(dstCtx, cut, open, openWorkspace))
	_, err = dst.Load(dstCtx, abortedID)
	require.Error(t, err, "a successful retry must not revive the aborted grant")
	for _, id := range []*call.ID{peerRecipe, peerID} {
		h, err := core.CheckpointAgentHandle(dstCtx, id)
		require.NoError(t, err)
		require.Equal(t, worker.Self().Handle, h)
	}
	strangerCtx, stranger, _ := agentIdentitySession(t, destCache, "checkpoint-stranger")
	_, err = stranger.Load(strangerCtx, peerID)
	require.Error(t, err, "same engine cache is not a peer grant")
	inc := peerRecipe.Arg("incarnation").Value().ToInput().(string)
	resource := dagql.SessionResourceHandle("agent-reference:" + inc + ":" + worker.Self().Handle)
	_, err = destCache.ResolveSessionResource(dstCtx, "checkpoint-dest", "checkpoint-dest", resource)
	require.NoError(t, err)
	require.ErrorContains(t, restore(dstCtx, cut, open, openWorkspace), "empty open registry")
	restored, err := core.AgentReference(dstCtx, worker.Self().Handle)
	require.NoError(t, err)
	runtime, err := dstArs.Require(dstCtx, restored)
	require.NoError(t, err)
	require.Equal(t, core.AgentStatePaused, runtime.State())
	require.Equal(t, chief.Self().Handle, runtime.ParentHandle())
	rmsg, err := dstArs.LookupMessage(dstCtx, restored, "#1")
	require.NoError(t, err)
	d, err := dstArs.MessageDelivery(dstCtx, rmsg)
	require.NoError(t, err)
	require.Equal(t, core.AgentMessageQueued, d)
	again, err := capture(dstCtx, put)
	require.NoError(t, err)
	require.Equal(t, cut, again, "dormant restore must not consume or re-notify")
}
