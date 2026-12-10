package core

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/stretchr/testify/require"
)

// A fresh composition can retain a capability before any user turn. Knowing
// which tool holds it helps diagnose the failed cut, but is not permission to
// discard that requirement: the very same Secret may have affected messages.
func TestCheckpointConversationWithCredentialedTool(t *testing.T) {
	const session = "fixture-source"
	const handle = dagql.SessionResourceHandle("a-fixture-credential-handle")
	ctx, _ := newLLMEndpointTestClientCtx(t, &engine.ClientMetadata{ClientID: session, SessionID: session})
	q, err := CurrentQuery(ctx)
	require.NoError(t, err)
	cache, err := dagql.EngineCache(ctx)
	require.NoError(t, err)
	srv, err := dagql.NewServer(ctx, q)
	require.NoError(t, err)
	srv.InstallObject(dagql.NewClass[*LLM](srv))
	srv.InstallObject(dagql.NewClass[*Secret](srv))
	holder := &ModuleObject{TypeDef: &ObjectTypeDef{Name: "CredentialedTool"}}
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*ModuleObject]{Typed: holder}))
	const plaintext = "fixture-sensitive-message"
	require.NoError(t, cache.BindSessionResource(ctx, session, session, handle, &Secret{PlaintextVal: []byte(plaintext)}))
	secret := (&persistedFamiliesTestEnv{session: session}).attachWithResourceHandle(t, ctx, cache, srv, "fixtureSecret", &Secret{Handle: handle}, handle).(dagql.ObjectResult[*Secret])
	holder.Fields = map[string]any{"privateSlot": secret}
	tool, err := checkpointAttach(ctx, srv, holder)
	require.NoError(t, err)
	seed, err := q.NewLLM(ctx, "test-model", "")
	require.NoError(t, err)
	seed = seed.WithTools(tool, srv.Schema(), nil)
	value, err := secret.Self().Plaintext(ctx)
	require.NoError(t, err)
	for _, l := range []*LLM{seed, seed.WithSystemPrompt(string(value))} {
		tip, err := checkpointAttach(ctx, srv, l)
		require.NoError(t, err)
		reqs, err := cache.RequiredSessionResources(ctx, tip)
		require.NoError(t, err)
		require.Equal(t, []dagql.SessionResourceHandle{handle}, reqs)
		w := &CheckpointSnapshotWriter{visiting: map[uint64]bool{}}
		out, err := w.edge(ctx, tip)
		require.ErrorIs(t, err, errCheckpointSessionResource)
		require.EqualError(t, err, "checkpoint: LLM needs nonportable session resources: bound tool CredentialedTool retains a Secret")
		require.True(t, out.Empty())
	}
	// Do not classify an invalid agent reference as the ordinary resource
	// refusal, even when the same row also needs a Secret.
	const malformed = dagql.SessionResourceHandle("agent-reference:missing-handle:")
	require.NoError(t, cache.BindSessionResource(ctx, session, session, malformed, true))
	bad := (&persistedFamiliesTestEnv{session: session}).attachWithResourceHandle(t, ctx, cache, srv, "invalidPeer", &Secret{Handle: malformed}, malformed)
	mixed := &ModuleObject{TypeDef: holder.TypeDef, Fields: map[string]any{"privateSlot": secret, "other": bad}}
	mixedTool, err := checkpointAttach(ctx, srv, mixed)
	require.NoError(t, err)
	tip, err := checkpointAttach(ctx, srv, seed.WithTools(mixedTool, srv.Schema(), nil))
	require.NoError(t, err)
	w := &CheckpointSnapshotWriter{visiting: map[uint64]bool{}}
	_, err = w.edge(ctx, tip)
	require.ErrorContains(t, err, "malformed agent resource")
	require.NotErrorIs(t, err, errCheckpointSessionResource)
}

func TestCheckpointUnavailableSkill(t *testing.T) {
	const session = "unavailable-skill"
	ctx, _ := newLLMEndpointTestClientCtx(t, &engine.ClientMetadata{ClientID: session, SessionID: session})
	q, err := CurrentQuery(ctx)
	require.NoError(t, err)
	cache, err := dagql.EngineCache(ctx)
	require.NoError(t, err)
	srv, err := dagql.NewServer(ctx, q)
	require.NoError(t, err)
	srv.InstallObject(dagql.NewClass[*LLM](srv))
	srv.InstallObject(dagql.NewClass[*Directory](srv))
	f, err := frozenSchema(ctx, q)
	require.NoError(t, err)
	const handle = dagql.SessionResourceHandle("source-only-credential")
	require.NoError(t, cache.BindSessionResource(ctx, session, session, handle, true))
	dir := (&persistedFamiliesTestEnv{session: session}).attachWithResourceHandle(t, ctx, cache, srv, "sensitiveProducer", &Directory{}, handle).(dagql.ObjectResult[*Directory])
	l, err := q.NewLLM(ctx, "recording/W10=", "")
	require.NoError(t, err)
	l.Messages = llmTestHistory()
	tip, err := checkpointAttach(ctx, srv, l.WithSkillsOwner(dir, "owner"))
	require.NoError(t, err)
	w := &CheckpointSnapshotWriter{srv: srv, frozen: f, visiting: map[uint64]bool{}}
	_, err = w.conversation(ctx, tip)
	require.ErrorIs(t, err, errCheckpointSessionResource, "offline codec is unchanged")
	w.opening = new(checkpointOpeningCheckout)
	// No matching tool maps this credential. Even on an automatic cut the
	// outer LLM check must refuse the whole row: it cannot prove that the
	// capability only influenced the directory, not messages or tools.
	_, err = w.edge(ctx, tip)
	require.ErrorIs(t, err, errCheckpointSessionResource)
	// Exercise the slot projection after the outer gate. The away probe
	// covers that gate accepting the real configured tool and skill.
	row, err := w.conversation(ctx, tip)
	require.NoError(t, err)
	stored, ok := dagql.UnwrapAs[*frozen[*checkpointConversation]](row)
	require.True(t, ok)
	require.Equal(t, []checkpointSkill{{Owner: "owner", Unavailable: true}}, stored.State.Skills)
	r := &CheckpointSnapshotReader{srv: srv}
	restored, err := r.conversation(ctx, stored.State)
	require.NoError(t, err)
	require.Equal(t, l.Messages, restored.Self().Messages)
	sources := restored.Self().mcp.skillSources()
	_, err = readSkill(ctx, sources, "missing", "")
	require.ErrorContains(t, err, "skill directory unavailable after checkpoint")
	sources = append(sources, embeddedSkillSource{fsys: testSkillsFS(), allow: []string{"builtin-dsl"}})
	text, err := readSkill(ctx, sources, "builtin-dsl", "")
	require.NoError(t, err)
	require.Contains(t, text, "Contributor skill.")
	require.Contains(t, text, "next available source")
	again, err := w.conversation(ctx, restored)
	require.NoError(t, err)
	saved, _ := dagql.UnwrapAs[*frozen[*checkpointConversation]](again)
	require.Equal(t, stored.State.Skills, saved.State.Skills)
	stored.State.Skills[0].Value.Row = 42
	require.ErrorContains(t, stored.State.snapshotEdges(func(*snapshotEdge, string) error { return nil }), "unavailable skill directory carries a value")
}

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
