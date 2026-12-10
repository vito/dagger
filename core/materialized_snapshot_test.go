package core

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/plugins/content/local"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/dagger/dagger/dagql"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/config"
	"github.com/dagger/dagger/engine/snapshots/testutil"
	"github.com/dagger/dagger/internal/buildkit/util/compression"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func putSnapshotTestBlob(blobs content.Ingester) func(context.Context, oci.Descriptor, io.Reader) error {
	return func(ctx context.Context, desc oci.Descriptor, r io.Reader) error {
		return content.WriteBlob(ctx, blobs, desc.Digest.String(), r, desc)
	}
}

func TestStandaloneSnapshotValue(t *testing.T) {
	root := t.TempDir()
	blobs, err := local.NewStore(root)
	require.NoError(t, err)
	var wire []byte
	var layer digest.Digest
	t.Run("export", func(t *testing.T) {
		// Both the producer's engine cache and snapshot store are gone at
		// the end of this subtest. Only the bundle and copied bytes escape.
		producer := testutil.NewStore(t)
		ctx, cache, srv := transferCache(t, producer, "", "producer")
		ref, _ := producer.Build(t, nil, "contents", "exact snapshot bytes")
		dir := attachTransferObject(t, ctx, cache, srv, "producer", "producerOnly", partTestDirectory(ref, "/"))
		require.NoError(t, cache.Evaluate(ctx, dir))
		// A prior export may have recorded a compressed blob for this ref.
		prior, err := ref.ExportChain(ctx, config.RefConfig{Compression: compression.New(compression.Gzip)})
		require.NoError(t, err)
		require.NoError(t, prior.Release(ctx))
		b, err := cache.ExportSnapshotValue(ctx, dir, dagql.PersistedPartAddress{Part: "snapshot"}, config.RefConfig{}, putSnapshotTestBlob(blobs))
		require.NoError(t, err)
		wire, err = json.Marshal(b)
		require.NoError(t, err)
		layer = b.Outputs[0].Chain.Layers[0].Descriptor.Digest
	})
	require.NotEmpty(t, wire)
	consumer := testutil.NewStore(t)
	ctx := t.Context()
	d := digest.FromBytes(wire)
	// No schema or result cache exists on the consumer, so no producer
	// selector can be resolved, even as a fallback.
	value, ref, err := dagql.ImportSnapshotValue(ctx, wire, d, blobs, consumer.Manager)
	require.NoError(t, err)
	require.Equal(t, "directory", value.Kind)
	require.Equal(t, "/", value.Path)
	testutil.CheckFile(t, ref, "contents", "exact snapshot bytes")
	defer ref.Release(ctx)

	for _, tc := range []struct {
		name string
		edit func(*dagql.ValueBundle)
	}{
		{"held", func(b *dagql.ValueBundle) { b.Values[0].Held = d }},
		{"missing output", func(b *dagql.ValueBundle) { b.Outputs = nil }},
		{"pending", func(b *dagql.ValueBundle) { b.Outputs[0].State = "pending" }},
		{"subpath", func(b *dagql.ValueBundle) { b.Outputs[0].Value.Path = "/only" }},
		{"record path", func(b *dagql.ValueBundle) {
			var payload persistedDirectoryPayload
			require.NoError(t, json.Unmarshal(b.Values[0].Record.Envelope.ObjectJSON, &payload))
			payload.Dir = "/elsewhere"
			b.Values[0].Record.Envelope.ObjectJSON, err = json.Marshal(payload)
			require.NoError(t, err)
		}},
		{"platform", func(b *dagql.ValueBundle) { b.Outputs[0].Value.Platform.OS = "other" }},
		{"dependency", func(b *dagql.ValueBundle) { b.Values[0].DependencyIDs = []uint64{99} }},
		{"authority", func(b *dagql.ValueBundle) { b.Values[0].Record.Envelope.BoundSession = "producer" }},
		{"expired", func(b *dagql.ValueBundle) { b.Roots[0].ExpiresAtUnix = 1 }},
		{"remote", func(b *dagql.ValueBundle) {
			b.Outputs[0].Chain.Addresses = map[digest.Digest]dagql.BlobAddress{layer: dagql.ImageBlobAddress(layer)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b dagql.ValueBundle
			require.NoError(t, json.Unmarshal(wire, &b))
			tc.edit(&b)
			raw, err := json.Marshal(b)
			require.NoError(t, err)
			_, r, err := dagql.ImportSnapshotValue(ctx, raw, digest.FromBytes(raw), blobs, consumer.Manager)
			require.Error(t, err)
			require.Nil(t, r)
		})
	}
	for _, bad := range []digest.Digest{"", digest.FromString("other bundle")} {
		_, r, err := dagql.ImportSnapshotValue(ctx, wire, bad, blobs, consumer.Manager)
		require.Error(t, err)
		require.Nil(t, r)
	}
	// Warm engine state must not mask corrupt or missing bytes. Alter
	// one actual blob without changing its size or descriptor.
	filename := filepath.Join(root, "blobs", layer.Algorithm().String(), layer.Encoded())
	require.NoError(t, os.Chmod(filename, 0o600))
	f, err := os.OpenFile(filename, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteAt([]byte{0xff}, 0)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	_, r, err := dagql.ImportSnapshotValue(ctx, wire, d, blobs, consumer.Manager)
	require.ErrorContains(t, err, "does not match descriptor")
	require.Nil(t, r)
	require.NoError(t, blobs.Delete(ctx, layer))
	_, r, err = dagql.ImportSnapshotValue(ctx, wire, d, blobs, consumer.Manager)
	require.ErrorContains(t, err, layer.String())
	require.Nil(t, r)
}

func TestStandaloneSnapshotDetachedIdentity(t *testing.T) {
	store := testutil.NewStore(t)
	blobs, err := local.NewStore(t.TempDir())
	require.NoError(t, err)
	export := func(ref bkcache.ImmutableRef) (string, []byte) {
		t.Helper()
		bundle, err := dagql.ExportDetachedSnapshotValue(t.Context(), partTestDirectory(ref, "/"), ref, putSnapshotTestBlob(blobs))
		require.NoError(t, err)
		wire, err := json.Marshal(bundle)
		require.NoError(t, err)
		return bundle.Values[0].Record.Call.SyntheticOp, wire
	}
	ref, _ := store.Build(t, nil, "file", "stable")
	frame, first := export(ref)
	_, warm := export(ref)
	require.Equal(t, string(first), string(warm))
	equal, _ := store.Build(t, nil, "file", "stable")
	_, fresh := export(equal)
	require.Equal(t, string(first), string(fresh))
	different, _ := store.Build(t, nil, "file", "changed")
	changed, _ := export(different)
	require.NotEqual(t, frame, changed)
}

func TestStandaloneSnapshotValueScratch(t *testing.T) {
	producer := testutil.NewStore(t)
	ctx, cache, srv := transferCache(t, producer, "", "producer")
	scratch, err := producer.Manager.Scratch(ctx)
	require.NoError(t, err)
	dir := attachTransferObject(t, ctx, cache, srv, "producer", "empty", partTestDirectory(scratch, "/"))
	require.NoError(t, cache.Evaluate(ctx, dir))
	blobs, err := local.NewStore(t.TempDir())
	require.NoError(t, err)
	b, err := cache.ExportSnapshotValue(ctx, dir, dagql.PersistedPartAddress{Part: "snapshot"}, config.RefConfig{}, putSnapshotTestBlob(blobs))
	require.NoError(t, err)
	require.Empty(t, b.Outputs[0].Chain.Layers)
	wire, err := json.Marshal(b)
	require.NoError(t, err)
	consumer := testutil.NewStore(t)
	_, ref, err := dagql.ImportSnapshotValue(t.Context(), wire, digest.FromBytes(wire), blobs, consumer.Manager)
	require.NoError(t, err)
	require.NoError(t, ref.Release(t.Context()))
}
