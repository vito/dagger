package core

import (
	"testing"

	"github.com/dagger/dagger/engine"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
)

func TestCheckpointProjectionMemoScope(t *testing.T) {
	f := newWorkspaceRelationFixture(t)
	ctx := engine.ContextWithClientMetadata(f.ctx, &engine.ClientMetadata{SessionID: "workspace-relation", ClientID: "main"})
	dir := checkpointTestEmptyDir(t, ctx, f.srv)
	other := checkpointTestEmptyDir(t, ctx, f.srv) // same path, different result
	desc := oci.Descriptor{MediaType: oci.MediaTypeImageLayer, Digest: digest.FromString("layer"), Size: 23}
	rev := digest.FromString("revision")
	ars := NewAgentRuntimes()
	w := &CheckpointSnapshotWriter{next: checkpointProjections{}, required: map[digest.Digest]bool{desc.Digest: true}}
	w.rememberWorkspaceBase(dir, desc)
	sameCut, ok := w.cachedWorkspaceBase(dir)
	require.True(t, ok)
	require.Equal(t, desc, sameCut)
	// Abandoned output not covered by the receipt.
	orphan := desc
	orphan.Digest = digest.FromString("orphan")
	w.rememberWorkspaceBase(other, orphan)
	ars.rememberProjections("save", rev, w)
	require.Nil(t, ars.previousProjections("other", rev))
	require.Nil(t, ars.previousProjections("save", digest.FromString("older")))
	require.Nil(t, NewAgentRuntimes().previousProjections("save", rev))
	w.previous, w.next = ars.previousProjections("save", rev), checkpointProjections{}
	_, ok = w.cachedWorkspaceBase(other)
	require.False(t, ok)
	_, ok = w.previous[projectionKey(dir, "git-pack")]
	require.False(t, ok)
	got, ok := w.cachedWorkspaceBase(dir)
	require.True(t, ok)
	require.Equal(t, desc, got)
	require.Len(t, w.next, 1)
	for i := range maxCheckpointProjections * 2 {
		w.next.record(checkpointProjectionKey{result: uint64(i + 1), kind: "bounded"}, checkpointProjection{layer: desc.Digest})
	}
	require.Len(t, w.next, maxCheckpointProjections)
	ars.rememberProjections("new", rev, w)
	require.Nil(t, ars.previousProjections("save", rev))
}
