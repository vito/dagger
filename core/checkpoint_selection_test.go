package core

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/dagger/dagger/engine/snapshots/testutil"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestCheckpointPendingSelection(t *testing.T) {
	src := testutil.NewStore(t)
	ctx, cache, srv := transferCache(t, src, "", "source")
	dst, _, ds := transferCache(t, testutil.NewStore(t), "", "destination")
	q, err := CurrentQuery(ctx)
	require.NoError(t, err)
	frozenSrv, err := frozenSchema(ctx, q)
	require.NoError(t, err)
	store, err := agentcheckpoint.Open(filepath.Join(t.TempDir(), "parts"))
	require.NoError(t, err)
	w := &CheckpointSnapshotWriter{srv: srv, frozen: frozenSrv, opening: new(checkpointOpeningCheckout), seen: map[uint64]snapshotEdge{}, visiting: map[uint64]bool{}, store: store, required: map[digest.Digest]bool{}}
	snap, _ := src.Build(t, nil, "saved/file", "source bytes")
	parent := attachTransferObject(t, ctx, cache, srv, "source", "parent", partTestDirectory(snap, "/saved"))
	raw, err := parent.Self().Subfile(ctx, parent, "file")
	require.NoError(t, err)
	file, err := checkpointAttach(ctx, srv, raw)
	require.NoError(t, err)
	_, err = w.bindingEdge(ctx, file)
	require.ErrorIs(t, err, errCheckpointPendingProducer)
	require.Empty(t, w.required, "selection cannot widen the cut to its parent")
	_, err = w.edge(ctx, parent)
	require.NoError(t, err)
	_, err = w.bindingEdge(ctx, file)
	require.ErrorIs(t, err, errCheckpointPendingProducer, "prior capture alone is not this conversation's operand")
	parentID, err := parent.ID()
	require.NoError(t, err)
	ctx = context.WithValue(ctx, checkpointSelectionRoots{}, map[uint64]bool{parentID.EngineResultID(): true})
	edge, err := w.bindingEdge(ctx, file)
	require.NoError(t, err)
	p, ok := dagql.UnwrapAs[*frozen[*checkpointSelection]](edge.value)
	require.True(t, ok)
	require.Equal(t, "file", p.State.Path)
	_, err = w.edge(ctx, file)
	require.ErrorContains(t, err, "not materialized", "an eager operand must not get a memoized binding selection")
	r := &CheckpointSnapshotReader{srv: ds, store: store, seen: map[uint64]dagql.AnyObjectResult{}}
	restored, err := thawEdge[*File](dst, r, edge)
	require.NoError(t, err)
	require.True(t, dagql.HasPendingLazyComputation(restored), "replay is lazy")
	b, err := restored.Self().Contents(dst, restored, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "source bytes", string(b))
	// Dropping the parent binding on a later turn must not turn an
	// already-completed file back into an unsaveable pending producer.
	require.NoError(t, cache.Evaluate(ctx, file))
	completed, err := w.bindingEdge(ctx, file)
	require.NoError(t, err)
	ready, err := thawEdge[*File](dst, r, completed)
	require.NoError(t, err)
	require.False(t, dagql.HasPendingLazyComputation(ready))
	// These operands occur leaf first. Both ancestors are independently
	// installed, so freeze them on demand without changing skill order.
	srv.InstallObject(dagql.NewClass[*LLM](srv))
	w.seen = map[uint64]snapshotEdge{}
	middle, err := parent.Self().Subdirectory(ctx, parent, "a", false)
	require.NoError(t, err)
	a, err := checkpointAttach(ctx, srv, middle)
	require.NoError(t, err)
	leaf, err := middle.Subdirectory(ctx, a, "./b", false)
	require.NoError(t, err)
	bdir, err := checkpointAttach(ctx, srv, leaf)
	require.NoError(t, err)
	seed, err := q.NewLLM(ctx, "recording/W10=", "")
	require.NoError(t, err)
	tip, err := checkpointAttach(ctx, srv, seed.WithSkills(bdir).WithSkills(a).WithSkills(parent))
	require.NoError(t, err)
	conv, err := w.edge(ctx, tip)
	require.NoError(t, err)
	saved, ok := dagql.UnwrapAs[*frozen[*checkpointConversation]](conv.value)
	require.True(t, ok)
	require.Len(t, saved.State.Skills, 3)
	for i, want := range []string{"a/b", "a"} {
		p, ok := dagql.UnwrapAs[*frozen[*checkpointSelection]](saved.State.Skills[i].Value.value)
		require.True(t, ok)
		require.Equal(t, want, p.State.Path)
		require.Equal(t, saved.State.Skills[2].Value.Row, p.State.Parent.Row)
	}
	for _, path := range []string{"../sibling", "/absolute", "dir/../sibling", "", "."} {
		invalid := *p.State
		invalid.Path = path
		_, err = r.selection(dst, &invalid)
		require.ErrorContains(t, err, "invalid checkpoint filesystem selection")
	}
}
