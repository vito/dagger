package core

import (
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
	_, err = w.edge(ctx, file)
	require.ErrorIs(t, err, errCheckpointPendingProducer)
	require.Empty(t, w.required, "selection cannot widen the cut to its parent")
	_, err = w.edge(ctx, parent)
	require.NoError(t, err)
	edge, err := w.edge(ctx, file)
	require.NoError(t, err)
	p, ok := dagql.UnwrapAs[*frozen[*checkpointSelection]](edge.value)
	require.True(t, ok)
	require.Equal(t, "file", p.State.Path)
	r := &CheckpointSnapshotReader{srv: ds, store: store, seen: map[uint64]dagql.AnyObjectResult{}}
	restored, err := thawEdge[*File](dst, r, edge)
	require.NoError(t, err)
	require.True(t, dagql.HasPendingLazyComputation(restored), "replay is lazy")
	b, err := restored.Self().Contents(dst, restored, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "source bytes", string(b))
	for _, path := range []string{"../sibling", "/absolute", "dir/../sibling", "", "."} {
		invalid := *p.State
		invalid.Path = path
		_, err = r.selection(dst, &invalid)
		require.ErrorContains(t, err, "invalid checkpoint filesystem selection")
	}
}
