package core

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

// This exercises the actual domain encoder, including a shared child and
// literal text resembling an object ID, without an agent loop or a provider.
func TestFrozenCheckpointValue(t *testing.T) {
	session := func(id string) (context.Context, *dagql.Cache, *dagql.Server) {
		c, err := dagql.NewCache(t.Context(), "", nil, nil)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, c.Close(context.Background())) })
		ctx := engine.ContextWithClientMetadata(dagql.ContextWithCache(t.Context(), c), &engine.ClientMetadata{ClientID: id, SessionID: id})
		q := &Query{}
		base, err := dagql.NewServer(ctx, q)
		require.NoError(t, err)
		s, err := frozenSchema(ctx, q)
		require.NoError(t, err)
		_, published := base.ObjectType("FrozenConversation")
		require.False(t, published)
		return ctx, c, s
	}
	ctx, live, _ := session("live")
	graphCtx, c, src := session("writer")
	w := &CheckpointSnapshotWriter{frozen: src, graphCache: c}
	child, err := freezePayload(ctx, w, &checkpointConversation{Owner: `{"row":1234}`})
	require.NoError(t, err)
	id, err := child.ID()
	require.NoError(t, err)
	edge := snapshotEdge{value: child, Row: id.EngineResultID()}
	root, err := freezePayload(ctx, w, &checkpointRoster{Version: checkpointRosterVersion, Agents: []checkpointAgent{{Conversation: edge}, {Conversation: edge}}})
	require.NoError(t, err)
	require.Zero(t, live.MetadataEstimate().ResultCount, "frozen records must not accumulate in the live cache")
	bundle, err := c.ExportMaterializedGraph(graphCtx, root, snapshotPolicy)
	require.NoError(t, err)
	require.Len(t, bundle.Values, 2)
	wire, err := json.Marshal(bundle)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "checkpointState")
	require.NotContains(t, string(wire), "\"slots\"")
	ctx, c, dst := session("reader")
	obj, err := c.ImportMaterializedGraph(ctx, dst, "reader", wire, digest.FromBytes(wire), snapshotPolicy)
	require.NoError(t, err)
	f, ok := dagql.UnwrapAs[*frozen[*checkpointRoster]](obj)
	require.True(t, ok)
	a := f.State.Agents
	require.Len(t, a, 2)
	require.Equal(t, a[0].Conversation.Row, a[1].Conversation.Row)
	conv, ok := dagql.UnwrapAs[*frozen[*checkpointConversation]](a[0].Conversation.value)
	require.True(t, ok)
	require.Equal(t, `{"row":1234}`, conv.State.Owner)
}

func TestFrozenValueStrictSchema(t *testing.T) {
	var family frozen[*checkpointConversation]
	for _, bad := range []string{`{"state":{"unknown":3}}`, `{"state":null}`, `{"state":{}} {}`, `{"state":{},"slots":{}}`} {
		_, err := family.VisitPersistedReferences(dagql.PersistedPayloadVisit{Payload: json.RawMessage(bad)}, nil)
		require.Error(t, err)
	}
}
