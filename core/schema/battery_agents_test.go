package schema

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dagger/dagger/core"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
	"github.com/stretchr/testify/require"
)

// Runtime/codec boundary test, not a fixture for staff or workspace persistence.
// The codec callback uses a fresh owner-marked conversation in another cache.
func TestBatteryAgentsFreshRegistry(t *testing.T) {
	makeCache := func() *dagql.Cache {
		cache, err := dagql.NewCache(t.Context(), "", nil, nil)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, cache.Close(context.Background())) })
		return cache
	}
	srcCtx, src, ars := agentIdentitySession(t, makeCache(), "battery-source")
	chief, err := spawnIdentityAgent(srcCtx, src, agentIdentityLLM(t, srcCtx, src), dagql.NamedInput{Name: "name", Value: dagql.Opt(dagql.String("chief"))})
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
		h, err := core.BatteryAgentHandle(srcCtx, id)
		require.NoError(t, err)
		require.Equal(t, agent.Self().Handle, h)
		recipe, err := agent.RecipeID(srcCtx)
		require.NoError(t, err)
		h, err = core.BatteryAgentHandle(srcCtx, recipe)
		require.NoError(t, err)
		require.Equal(t, agent.Self().Handle, h)
	}
	put := func(llm dagql.ObjectResult[*core.LLM]) (string, error) { return llm.Self().OwnerAgentHandle, nil }
	var cut []byte
	require.Eventually(t, func() bool { cut, err = core.CaptureBatteryAgents(srcCtx, put); return err == nil }, time.Second, 5*time.Millisecond, "%v", err)
	destCache := makeCache()
	dstCtx, dst, dstArs := agentIdentitySession(t, destCache, "battery-dest")
	// No partially restored peers, even when get needs a cyclic reference or
	// aborts on the second member. A retry in the same empty registry is OK.
	var n int
	var peerID, abortedID *call.ID
	var peerRecipe *call.ID
	broken := errors.New("missing conversation")
	open := func(ctx context.Context, h string) (dagql.ObjectResult[*core.LLM], error) {
		for _, member := range []string{chief.Self().Handle, worker.Self().Handle} {
			id, err := core.BatteryAgentID(ctx, member)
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
		return core.WithLLMOwnerAgent(ctx, agentIdentityLLM(t, ctx, dst), h)
	}
	err = core.RestoreBatteryAgents(dstCtx, cut, func(ctx context.Context, h string) (dagql.ObjectResult[*core.LLM], error) {
		n++
		if n == 2 {
			return dagql.ObjectResult[*core.LLM]{}, broken
		}
		return open(ctx, h)
	})
	require.ErrorIs(t, err, broken)
	abortedID = peerID
	_, err = dst.Load(dstCtx, abortedID)
	require.Error(t, err, "a failed stage must not leave an agent authority")
	require.NoError(t, core.RestoreBatteryAgents(dstCtx, cut, open))
	_, err = dst.Load(dstCtx, abortedID)
	require.Error(t, err, "a successful retry must not revive the aborted grant")
	for _, id := range []*call.ID{peerRecipe, peerID} {
		h, err := core.BatteryAgentHandle(dstCtx, id)
		require.NoError(t, err)
		require.Equal(t, worker.Self().Handle, h)
	}
	strangerCtx, stranger, _ := agentIdentitySession(t, destCache, "battery-stranger")
	_, err = stranger.Load(strangerCtx, peerID)
	require.Error(t, err, "same engine cache is not a peer grant")
	inc := peerRecipe.Arg("incarnation").Value().ToInput().(string)
	resource := dagql.SessionResourceHandle("agent-reference:" + inc + ":" + worker.Self().Handle)
	_, err = destCache.ResolveSessionResource(dstCtx, "battery-dest", "battery-dest", resource)
	require.NoError(t, err)
	require.ErrorContains(t, core.RestoreBatteryAgents(dstCtx, cut, open), "empty open registry")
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
	again, err := core.CaptureBatteryAgents(dstCtx, put)
	require.NoError(t, err)
	require.JSONEq(t, string(cut), string(again), "dormant restore must not consume or re-notify")
}
