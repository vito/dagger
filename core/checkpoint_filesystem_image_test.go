package core

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/dagger/dagger/engine/snapshots/testutil"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
)

func TestCheckpointFilesystemImage(t *testing.T) {
	// Only the checkpoint store is shared with the empty import engine. No
	// image pull, source snapshot, lease, or producer recipe is available.
	ctx, _, _ := transferCache(t, testutil.NewStore(t), "", "images")
	store, err := agentcheckpoint.Open(filepath.Join(t.TempDir(), "cas"))
	require.NoError(t, err)
	w := &CheckpointSnapshotWriter{store: store, required: map[digest.Digest]bool{}}
	layer := func(files ...string) oci.Descriptor {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for i := 0; i < len(files); i += 2 {
			body := []byte(files[i+1])
			require.NoError(t, tw.WriteHeader(&tar.Header{Name: files[i], Size: int64(len(body)), Mode: 0644, Typeflag: tar.TypeReg}))
			_, err := tw.Write(body)
			require.NoError(t, err)
		}
		require.NoError(t, tw.Close())
		// Common tar writers pad their final record with zero blocks.
		b.Write(make([]byte, 512))
		n := int64(b.Len())
		d, err := store.PutBlob(ctx, &b)
		require.NoError(t, err)
		return oci.Descriptor{MediaType: oci.MediaTypeImageLayer, Size: n, Digest: d}
	}
	base := layer("obsolete", "old", "unchanged", "keep")
	delta := layer(".wh.obsolete", "", "new", "added")
	plat := Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}
	last := layer("independent", "last")
	// Materialize a previous manifest in the same CAS. The new scope must
	// depend on its layer bytes, but not on its config or manifest.
	prev, err := w.writeFilesystemImage(ctx, []oci.Descriptor{base, delta}, plat)
	require.NoError(t, err)
	clear(w.required)
	layers := []oci.Descriptor{base, delta, last}
	desc, err := w.writeFilesystemImage(ctx, layers, plat)
	require.NoError(t, err)
	var m oci.Manifest
	wire, err := readCheckpointBlob(ctx, store, desc.Digest)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(wire, &m))
	require.Equal(t, 2, m.SchemaVersion)
	require.Equal(t, oci.MediaTypeImageManifest, m.MediaType)
	require.Equal(t, layers, m.Layers)
	var cfg oci.Image
	wire, err = readCheckpointBlob(ctx, store, m.Config.Digest)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(wire, &cfg))
	require.Equal(t, oci.Image{Platform: plat.Spec(), RootFS: oci.RootFS{Type: "layers", DiffIDs: []digest.Digest{base.Digest, delta.Digest, last.Digest}}}, cfg)

	// Exercise the actual scoped store, including rejection of surplus pins.
	s := store.WithVerifier(func(ctx context.Context, b []byte, blobs agentcheckpoint.BlobReader) error {
		var d oci.Descriptor
		if err := decodeSnapshotJSON(b, &d); err != nil {
			return err
		}
		_, err := verifyFilesystemImage(ctx, blobs, d)
		return err
	})
	manifest, err := json.Marshal(desc)
	require.NoError(t, err)
	pins := slices.Collect(maps.Keys(w.required))
	require.ElementsMatch(t, []digest.Digest{desc.Digest, m.Config.Digest, base.Digest, delta.Digest, last.Digest}, pins)
	rev, err := s.Commit(ctx, "image", "", manifest, pins)
	require.NoError(t, err)
	_, _, scoped, err := s.LoadScoped(ctx, "image")
	require.NoError(t, err)
	_, err = scoped.OpenBlob(ctx, prev.Digest)
	require.ErrorIs(t, err, agentcheckpoint.ErrCorrupt)
	r := &CheckpointSnapshotReader{store: scoped}
	img, err := r.readFilesystemImage(ctx, desc, true)
	require.NoError(t, err)
	require.Equal(t, plat, img.platform)
	for _, full := range []bool{false, true} {
		ref, err := img.importRoot(ctx, full)
		require.NoError(t, err)
		root := testutil.Root(t, ref)
		read := func(name string) string {
			b, err := os.ReadFile(filepath.Join(root, name))
			require.NoError(t, err)
			return string(b)
		}
		require.Equal(t, "keep", read("unchanged"))
		if !full {
			require.Equal(t, "old", read("obsolete"))
			require.NoFileExists(t, filepath.Join(root, "new"))
		} else {
			require.NoFileExists(t, filepath.Join(root, "obsolete"))
			require.Equal(t, "added", read("new"))
			require.Equal(t, "last", read("independent"))
		}
		require.NoError(t, ref.Release(ctx))
	}
	// Both endpoints are installed. A fresh receipt reader still verifies
	// every tar through its scope before reusing any snapshot.
	reads := countedCheckpointReads{scoped, map[digest.Digest]int{}}
	warm := &CheckpointSnapshotReader{store: reads}
	img, err = warm.readFilesystemImage(ctx, desc, true)
	require.NoError(t, err)
	for _, full := range []bool{false, true} {
		ref, err := img.importRoot(ctx, full)
		require.NoError(t, err)
		require.NoError(t, ref.Release(ctx))
	}
	require.Equal(t, 1, reads.count[base.Digest])
	require.Equal(t, 1, reads.count[delta.Digest])
	require.Equal(t, 1, reads.count[last.Digest])
	_, err = s.Commit(ctx, "image", rev, manifest, append(slices.Clone(pins), prev.Digest))
	require.ErrorIs(t, err, agentcheckpoint.ErrCorrupt)
	for _, d := range pins {
		incomplete := slices.DeleteFunc(slices.Clone(pins), func(p digest.Digest) bool { return p == d })
		_, err = s.Commit(ctx, "image", rev, manifest, incomplete)
		require.ErrorIs(t, err, agentcheckpoint.ErrCorrupt)
	}
	// The missing intermediate layer is installed locally. No endpoint
	// may be returned without first checking the entire scoped closure.
	missing := slices.DeleteFunc(slices.Clone(pins), func(p digest.Digest) bool { return p == delta.Digest })
	_, err = store.Commit(ctx, "legacy", "", manifest, missing)
	require.NoError(t, err)
	_, _, scoped, err = store.LoadScoped(ctx, "legacy")
	require.NoError(t, err)
	r = &CheckpointSnapshotReader{store: scoped}
	_, err = r.readFilesystemImage(ctx, desc, true)
	require.ErrorIs(t, err, agentcheckpoint.ErrCorrupt)

	t.Run("bounded workspace shape", func(t *testing.T) {
		r := &CheckpointSnapshotReader{store: store}
		empty := layer()
		layers := []oci.Descriptor{base}
		for len(layers) <= maxWorkspaceImageLayers {
			d, err := w.writeFilesystemImage(ctx, layers, plat)
			require.NoError(t, err)
			overlay := len(layers) > 1
			_, err = r.readFilesystemImage(ctx, d, overlay)
			require.NoError(t, err)
			_, err = r.readFilesystemImage(ctx, d, !overlay)
			require.ErrorContains(t, err, "does not match workspace")
			layers = append(layers, empty)
		}
		_, err := w.writeFilesystemImage(ctx, layers, plat)
		require.ErrorContains(t, err, "invalid filesystem image layers")
		// The read-side cap also applies to hand-authored manifests,
		// independent of how many *distinct* blobs are pinned.
		oversize := m
		oversize.Layers = layers
		d, err := w.putFilesystemMetadata(ctx, oci.MediaTypeImageManifest, oversize)
		require.NoError(t, err)
		_, err = r.readFilesystemImage(ctx, d, true)
		require.ErrorContains(t, err, "invalid filesystem image manifest")
	})

	t.Run("independent delta profile", func(t *testing.T) {
		for _, edit := range []oci.Descriptor{
			layer("new", "updated"), layer(".wh.new", ""), layer("obsolete", "back"),
		} {
			d, err := w.writeFilesystemImage(ctx, []oci.Descriptor{base, delta, edit}, plat)
			require.NoError(t, err)
			_, err = verifyFilesystemImage(ctx, store, d)
			require.ErrorIs(t, err, errWorkspaceAppendProfile)
		}
		var p workspaceAppendProfile
		dir := &tar.Header{Name: "dir/", Typeflag: tar.TypeDir}
		require.True(t, p.add(1, dir))
		require.True(t, p.add(1, &tar.Header{Name: "dir/first", Typeflag: tar.TypeReg}))
		require.False(t, p.add(2, &tar.Header{Name: "dir", Typeflag: tar.TypeReg}))
		require.True(t, p.add(2, dir))
		require.False(t, p.add(2, &tar.Header{Name: "dir/first/", Typeflag: tar.TypeDir}))
		require.True(t, p.add(2, &tar.Header{Name: "dir/second", Typeflag: tar.TypeReg}))
	})

	t.Run("shared base", func(t *testing.T) {
		clean, err := w.writeFilesystemImage(ctx, []oci.Descriptor{base}, plat)
		require.NoError(t, err)
		reads := countedCheckpointReads{store, map[digest.Digest]int{}}
		tars := filesystemTarSizes{}
		_, err = tars.verifyFilesystemImage(ctx, reads, clean)
		require.NoError(t, err)
		_, err = tars.verifyFilesystemImage(ctx, reads, desc)
		require.NoError(t, err)
		require.Equal(t, 1, reads.count[base.Digest])
		bad := m
		bad.Layers = slices.Clone(m.Layers)
		bad.Layers[0].Size += 512
		d, err := w.putFilesystemMetadata(ctx, oci.MediaTypeImageManifest, bad)
		require.NoError(t, err)
		_, err = tars.verifyFilesystemImage(ctx, reads, d)
		require.ErrorContains(t, err, "size mismatch")
	})
	t.Run("padding", func(t *testing.T) {
		b, err := readCheckpointBlob(ctx, store, base.Digest)
		require.NoError(t, err)
		for _, trim := range []int{1024, 1536} { // remove padding and one or both terminator blocks
			short := b[:len(b)-trim]
			d := base
			d.Digest, err = store.PutBlob(ctx, bytes.NewReader(short))
			require.NoError(t, err)
			d.Size = int64(len(short))
			require.ErrorContains(t, verifyFilesystemTar(ctx, store, d), "terminator")
		}
		b[len(b)-1] = 1
		d := base
		d.Digest, err = store.PutBlob(ctx, bytes.NewReader(b))
		require.NoError(t, err)
		require.ErrorContains(t, verifyFilesystemTar(ctx, store, d), "trailing bytes")
	})
	t.Run("portable tar members", func(t *testing.T) {
		for _, hdr := range []*tar.Header{
			{Name: "entry", Typeflag: tar.TypeFifo},
			{Name: "nested/.Git/config", Typeflag: tar.TypeReg},
			{Name: "entry", Typeflag: tar.TypeLink, Linkname: ".git/config"},
			{Name: "entry", Typeflag: tar.TypeReg, PAXRecords: map[string]string{"SCHILY.xattr.user.example": "test"}},
		} {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			require.NoError(t, tw.WriteHeader(hdr))
			require.NoError(t, tw.Close())
			d := base
			d.Size = int64(b.Len())
			d.Digest, err = store.PutBlob(ctx, &b)
			require.NoError(t, err)
			require.Error(t, verifyFilesystemTar(ctx, store, d))
		}
	})
	t.Run("unrepresentable platform", func(t *testing.T) {
		p := plat
		p.OSFeatures = []string{}
		_, err := w.writeFilesystemImage(ctx, []oci.Descriptor{base}, p)
		require.ErrorContains(t, err, "not representable")
	})
	for _, tc := range []struct {
		name   string
		change func(*oci.Manifest, *oci.Image)
	}{
		{"manifest-media-type", func(m *oci.Manifest, _ *oci.Image) { m.MediaType = oci.MediaTypeImageIndex }},
		{"subject", func(m *oci.Manifest, _ *oci.Image) { m.Subject = &desc }},
		{"layer-media-type", func(m *oci.Manifest, _ *oci.Image) { m.Layers[1].MediaType = oci.MediaTypeImageLayerGzip }},
		{"alternate-source", func(m *oci.Manifest, _ *oci.Image) { m.Layers[0].URLs = []string{"unused"} }},
		{"wrong-size", func(m *oci.Manifest, _ *oci.Image) { m.Layers[1].Size++ }},
		{"diff-id", func(_ *oci.Manifest, c *oci.Image) { c.RootFS.DiffIDs[0] = delta.Digest }},
		{"missing-layer", func(m *oci.Manifest, _ *oci.Image) { m.Layers = m.Layers[:1] }},
		{"runtime-config", func(_ *oci.Manifest, c *oci.Image) { c.Config.Cmd = []string{"unused"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badM, badC := m, cfg
			badM.Layers = slices.Clone(m.Layers)
			badC.RootFS.DiffIDs = slices.Clone(cfg.RootFS.DiffIDs)
			tc.change(&badM, &badC)
			badM.Config, err = w.putFilesystemMetadata(ctx, oci.MediaTypeImageConfig, badC)
			require.NoError(t, err)
			bad, err := w.putFilesystemMetadata(ctx, oci.MediaTypeImageManifest, badM)
			require.NoError(t, err)
			_, err = verifyFilesystemImage(ctx, store, bad)
			require.Error(t, err)
		})
	}
}
