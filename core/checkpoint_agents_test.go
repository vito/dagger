package core

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/stretchr/testify/require"
)

// No provider is involved: exercise the actual mailbox pop -> prompt commit ->
// turn settlement paths, supplying the deterministic assistant reply directly.
func TestCheckpointMailboxCommittedCut(t *testing.T) {
	ctx := engine.ContextWithClientMetadata(t.Context(), &engine.ClientMetadata{SessionID: "mail", ClientID: "client"})
	cache, err := dagql.NewCache(ctx, "", nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cache.Close(context.Background())) })
	ctx = dagql.ContextWithCache(ctx, cache)
	srv := newCoreDagqlServerForTest(t, &Query{})
	ctx = dagql.ContextWithServer(ctx, srv)
	srv.InstallObject(dagql.NewClass[*LLM](srv))
	dagql.Fields[*LLM]{dagql.Func("withPrompt", func(_ context.Context, llm *LLM, args struct{ Prompt string }) (*LLM, error) {
		return llm.WithPrompt(args.Prompt), nil
	})}.Install(srv)
	result := func(llm *LLM, name string) dagql.ObjectResult[*LLM] {
		res, err := dagql.NewObjectResultForCall(llm, srv, &dagql.ResultCall{Kind: dagql.ResultCallKindSynthetic, SyntheticOp: name, Type: dagql.NewResultCallType(llm.Type())})
		require.NoError(t, err)
		resAny, err := cache.AttachResult(ctx, "mail", srv, res)
		require.NoError(t, err)
		return resAny.(dagql.ObjectResult[*LLM])
	}
	llm := result(&LLM{OwnerAgentHandle: "worker", endpointMtx: &sync.Mutex{}, mcp: newMCP()}, "mail_seed")
	fresh := func() *AgentRuntime {
		return &AgentRuntime{key: "worker", name: "worker", stateChanged: make(chan struct{}), wake: make(chan struct{}, 1), messages: map[string]*agentMessageRecord{}, seed: llm, last: llm, paused: true, lastEventState: AgentStatePaused}
	}
	source := fresh()
	ref, err := source.enqueue("known message", &LLMMessageOrigin{Kind: LLMMessageOriginUser}, "")
	require.NoError(t, err)
	require.Equal(t, "#1", ref)
	cut := func(rt *AgentRuntime) checkpointAgent {
		a, err := rt.checkpointAgentLocked()
		require.NoError(t, err)
		a.Conversation = snapshotEdge{Row: 1}
		g := checkpointRoster{Version: checkpointRosterVersion, Agents: []checkpointAgent{a}}
		require.NoError(t, g.validate())
		raw, err := json.Marshal(g)
		require.NoError(t, err)
		var decoded checkpointRoster
		require.NoError(t, json.Unmarshal(raw, &decoded))
		return decoded.Agents[0]
	}
	dst := fresh()
	dst.restoreCheckpointMailbox(cut(source))
	require.False(t, dst.started)
	require.NoError(t, dst.drainMailbox(ctx))
	require.Empty(t, dst.last.Self().Messages, "restore stays parked")
	dst.paused = false
	require.NoError(t, dst.drainMailbox(ctx))
	require.NoError(t, dst.drainMailbox(ctx))
	require.Len(t, dst.last.Self().Messages, 1)
	require.Equal(t, "known message", dst.last.Self().Messages[0].TextContent())
	require.Len(t, dst.consumed, 1)
	_, err = dst.checkpointAgentLocked()
	require.ErrorContains(t, err, "boundary", "cannot save a popped message between prompt commit and reply")
	answer := result(dst.last.Self().WithResponse([]*LLMContentBlock{{Kind: LLMContentText, Text: "ack"}}, LLMTokenUsage{}), "mail_ack")
	dst.commitLast(ctx, answer)
	require.False(t, dst.continueTurnOrSettle(ctx))
	ack, err := dst.awaitMessage(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, "ack", ack)
	// A later cut captures the reply instead of resurrecting its message.
	after := fresh()
	after.last = answer
	after.restoreCheckpointMailbox(cut(dst))
	require.Empty(t, after.mailbox)
	ack, err = after.awaitMessage(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, "ack", ack)
	next, err := after.enqueue("next", nil, "")
	require.NoError(t, err)
	require.Equal(t, "#2", next)
}

func TestCheckpointPausedInputBoundary(t *testing.T) {
	rt, tip := editTestRuntime(t)
	rt.key = "worker"
	rt.paused = true
	rt.last = tip("pending", true)
	rt.last.Self().OwnerAgentHandle = rt.key
	_, err := rt.checkpointAgentLocked()
	require.ErrorContains(t, err, "unheld pending")
	rt.held = true
	_, err = rt.checkpointAgentLocked()
	require.NoError(t, err)
}

func TestCheckpointRefusesUnsafeCut(t *testing.T) {
	for name, set := range map[string]func(*AgentRuntime){"composing": func(rt *AgentRuntime) { rt.composing = true }, "dispatching": func(rt *AgentRuntime) { rt.eventDispatchRunning = true }, "popped": func(rt *AgentRuntime) { rt.draining = true }, "paused turn": func(rt *AgentRuntime) { rt.turnOpen = true }, "stepping": func(rt *AgentRuntime) { rt.stepping = true }, "editing": func(rt *AgentRuntime) { rt.edit = &agentConversationEdit{} }} {
		t.Run(name, func(t *testing.T) {
			rt := &AgentRuntime{paused: true}
			set(rt)
			_, err := rt.checkpointAgentLocked()
			require.ErrorContains(t, err, "boundary")
		})
	}
}
