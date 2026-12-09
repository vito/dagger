package core

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/stretchr/testify/require"
)

func TestCheckpointRecordingOnly(t *testing.T) {
	t.Setenv("_DAGGER_RECORDING_CHECKPOINT_DIR", t.TempDir())
	m := &LLM{model: "recording/W10="}
	endpoint, err := m.Endpoint(t.Context())
	require.NoError(t, err)
	require.IsType(t, (*RecordedResponseProvider)(nil), endpoint.Client)
	m.provider = "openai"
	_, err = m.Endpoint(t.Context())
	require.Error(t, err)
	m.provider = ""
	m.model = "recording/invalid"
	_, err = m.Endpoint(t.Context())
	require.Error(t, err)
	m.model = "live-model"
	_, err = m.Endpoint(t.Context())
	require.Error(t, err)
}

func TestCheckpointLiveConversation(t *testing.T) {
	t.Setenv("_DAGGER_RECORDING_CHECKPOINT_DIR", "")
	newSession := func(name string) (context.Context, *llmEnv, *Query, *dagql.Server) {
		ctx, env := newLLMEndpointTestClientCtx(t, &engine.ClientMetadata{ClientID: name, SessionID: name})
		q, err := CurrentQuery(ctx)
		require.NoError(t, err)
		srv, err := dagql.NewServer(ctx, q)
		require.NoError(t, err)
		srv.InstallObject(dagql.NewClass[*LLM](srv))
		return ctx, env, q, srv
	}
	src, _, q, srv := newSession("source-session")
	llm, err := q.NewLLM(src, "recording-source-model", "openai")
	require.NoError(t, err)
	llm.Messages = llmTestHistory()
	llm.reasoningEffort = "source-effort"
	llm.endpoint = &LLMEndpoint{Key: "source-key", AuthToken: "source-token", BaseURL: "https://source.invalid"}
	llm.endpointSessionID = "source-session"
	llm.endpointConfigRevision = "source-revision"
	source, err := checkpointAttach(src, srv, llm)
	require.NoError(t, err)
	f, err := frozenSchema(src, q)
	require.NoError(t, err)
	w := &CheckpointSnapshotWriter{frozen: f}
	_, err = w.conversation(src, source)
	require.ErrorContains(t, err, "keyless recording")
	row, err := w.conversation(WithCheckpointModel(src, "", ""), source)
	require.NoError(t, err)
	wire, err := json.Marshal(row.Unwrap())
	require.NoError(t, err)
	require.NotContains(t, string(wire), "source-")
	require.NotContains(t, string(wire), "source.invalid")
	var snapshot frozen[*checkpointConversation]
	require.NoError(t, decodeSnapshotJSON(wire, &snapshot))
	require.True(t, snapshot.State.Live)

	// An unpinned tip could have used a different client's recording.
	// Don't turn it into a live checkpoint or substitute a new recording.
	defaultModel, err := checkpointAttach(src, srv, llm.WithModel("", ""))
	require.NoError(t, err)
	_, err = w.conversation(WithCheckpointModel(src, "", ""), defaultModel)
	require.ErrorContains(t, err, "pin source model and provider")
	ambiguous, err := checkpointAttach(src, srv, llm.WithModel("recording/W10=", ""))
	require.NoError(t, err)
	_, err = w.conversation(WithCheckpointModel(src, "", ""), ambiguous)
	require.ErrorContains(t, err, "ambiguous recording-shaped model")

	dst, env, _, srv := newSession("destination-session")
	dmd, err := engine.ClientMetadataFromContext(dst)
	require.NoError(t, err)
	dmd.LLMConfig.DefaultModel = "claude" // alias must infer Anthropic before pinning
	const uri = "env://ANTHROPIC_AUTH_TOKEN"
	env.set(uri, "destination-token")
	env.anthropic.BaseURL = "http://127.0.0.1:1"
	r := &CheckpointSnapshotReader{srv: srv}
	_, err = r.conversation(dst, snapshot.State)
	require.ErrorContains(t, err, "requires a local destination")
	for _, model := range []string{"", "explicit-model"} {
		provider, want := "anthropic", model
		if model == "" {
			provider, want = "", modelDefaultAnthropic
		}
		reads := env.readCount(uri)
		restored, err := r.conversation(WithCheckpointModel(dst, model, provider), snapshot.State)
		require.NoError(t, err)
		l := restored.Self()
		require.Equal(t, "anthropic", l.provider)
		require.Equal(t, llm.Messages, l.Messages)
		require.Empty(t, l.reasoningEffort)
		require.Nil(t, l.endpoint)
		require.Equal(t, reads, env.readCount(uri), "restore must not resolve a credential")
		ep, err := l.Endpoint(dst) // constructs a client but does not send a request
		require.NoError(t, err)
		require.Equal(t, want, ep.Model)
		require.Equal(t, "destination-token", ep.AuthToken)
		require.Equal(t, env.anthropic.BaseURL, ep.BaseURL)
	}
	r = &CheckpointSnapshotReader{srv: srv} // a fresh restore takes a new destination config snapshot
	dmd.LLMConfig.DefaultProvider = "local"
	dmd.LLMConfig.DefaultModel = "llama" // aliases behave as on an ordinary llm()
	dmd.LLMConfig.Providers["local"] = &engine.LLMProviderConfig{Model: "local-test-model", BaseURL: "http://127.0.0.1:1", APICompat: "openai"}
	restored, err := r.conversation(WithCheckpointModel(dst, "", ""), snapshot.State)
	require.NoError(t, err)
	dmd.LLMConfig.Providers["local"].Model = "new-default"
	route, err := restored.Self().Route(dst)
	require.NoError(t, err)
	require.Equal(t, Local, route.Provider)
	require.Equal(t, modelDefaultMeta, route.Model)
	dmd.LLMConfig.DefaultProvider, dmd.LLMConfig.DefaultModel = "anthropic", "next-model"
	second, err := r.conversation(WithCheckpointModel(dst, "", ""), snapshot.State)
	require.NoError(t, err)
	require.Equal(t, restored.Self().model, second.Self().model)
	require.Equal(t, restored.Self().provider, second.Self().provider)

	// A destination recording has no provider string. A later change to
	// the local backend must not start sending that recording's history.
	restored, err = r.conversation(WithCheckpointModel(dst, "recording/W10=", ""), snapshot.State)
	require.NoError(t, err)
	dmd.LLMConfig.Providers["local"].Model = "recording/W10="
	route, err = restored.Self().Route(dst)
	require.NoError(t, err)
	require.IsType(t, (*RecordedResponseProvider)(nil), route.Client)

	bad := *snapshot.State
	bad.Model = "unexpected-model"
	_, err = r.conversation(WithCheckpointModel(dst, "", ""), &bad)
	require.ErrorContains(t, err, "unexpected source route")

	// The legacy engine-wide offline restriction wins even if the new
	// auto-checkpoint path is also enabled.
	t.Setenv("_DAGGER_RECORDING_CHECKPOINT_DIR", t.TempDir())
	_, err = r.conversation(WithCheckpointModel(dst, "claude", "anthropic"), snapshot.State)
	require.ErrorContains(t, err, "recording-only engine")
	_, err = w.conversation(WithCheckpointModel(src, "", ""), source)
	require.ErrorContains(t, err, "keyless recording")
}
