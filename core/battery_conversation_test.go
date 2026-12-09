package core

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/stretchr/testify/require"
)

func TestBatteryRecordingOnly(t *testing.T) {
	t.Setenv("_DAGGER_BATTERY_DIR", t.TempDir())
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

func TestBatteryLiveConversation(t *testing.T) {
	t.Setenv("_DAGGER_BATTERY_DIR", "")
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
	llm, err := q.NewLLM(src, "source-model", "source-provider")
	require.NoError(t, err)
	llm.Messages = llmTestHistory()
	llm.reasoningEffort = "source-effort"
	llm.endpoint = &LLMEndpoint{Key: "source-key", AuthToken: "source-token", BaseURL: "https://source.invalid"}
	llm.endpointSessionID = "source-session"
	llm.endpointConfigRevision = "source-revision"
	source, err := batteryAttach(src, srv, llm)
	require.NoError(t, err)
	f, err := frozenSchema(src, q)
	require.NoError(t, err)
	w := &BatteryWriter{frozen: f}
	_, err = w.conversation(src, source)
	require.ErrorContains(t, err, "keyless recording")
	row, err := w.conversation(WithBatteryModel(src, "", ""), source)
	require.NoError(t, err)
	wire, err := json.Marshal(row.Unwrap())
	require.NoError(t, err)
	require.NotContains(t, string(wire), "source-")
	require.NotContains(t, string(wire), "source.invalid")
	var snapshot frozen[*batteryConversation]
	require.NoError(t, decodeSnapshotJSON(wire, &snapshot))
	require.True(t, snapshot.State.Live)

	dst, env, _, srv := newSession("destination-session")
	const uri = "env://ANTHROPIC_AUTH_TOKEN"
	env.set(uri, "destination-token")
	env.anthropic.BaseURL = "http://127.0.0.1:1"
	r := &BatteryReader{srv: srv}
	_, err = r.conversation(dst, snapshot.State)
	require.ErrorContains(t, err, "requires a local destination")
	for _, model := range []string{"", "explicit-model"} {
		provider, want := "anthropic", model
		if model == "" {
			provider, want = "", env.anthropic.Model
		}
		reads := env.readCount(uri)
		restored, err := r.conversation(WithBatteryModel(dst, model, provider), snapshot.State)
		require.NoError(t, err)
		l := restored.Self()
		require.Equal(t, want, l.model)
		require.Equal(t, "anthropic", l.provider)
		require.Equal(t, llm.Messages, l.Messages)
		require.Empty(t, l.reasoningEffort)
		require.Nil(t, l.endpoint)
		require.Equal(t, reads, env.readCount(uri), "restore must not resolve a credential")
		ep, err := l.Endpoint(dst) // constructs a client but does not send a request
		require.NoError(t, err)
		require.Equal(t, "destination-token", ep.AuthToken)
		require.Equal(t, env.anthropic.BaseURL, ep.BaseURL)
	}
	bad := *snapshot.State
	bad.Model = "unexpected-model"
	_, err = r.conversation(WithBatteryModel(dst, "", ""), &bad)
	require.ErrorContains(t, err, "unexpected source route")
}
