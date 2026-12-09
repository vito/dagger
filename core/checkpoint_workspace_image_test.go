package core

import (
	"archive/tar"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	continuityfs "github.com/containerd/continuity/fs"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/testutil"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
)

func TestCheckpointWorkspaceImage(t *testing.T) {
	cas, err := agentcheckpoint.Open(filepath.Join(t.TempDir(), "cas"))
	require.NoError(t, err)
	writer := &CheckpointSnapshotWriter{store: cas, required: map[digest.Digest]bool{}}
	platform := Platform{OS: "linux", Architecture: "amd64"}
	var image, noOp oci.Descriptor
	var views []workspaceImageView
	const unchanged = "unchanged"
	populate := func(dir string) {
		require.NoError(t, os.MkdirAll(dir, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tool"), []byte("executable"), 0755))
		for name, val := range map[string]string{"same-size": "abc", "gone": "rm", "tree/a": "old", "touch-dir/a": "keep", "links/a": "same", "links/b": "same", unchanged: "unchanged base content"} {
			p := filepath.Join(dir, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(p), 0755))
			require.NoError(t, os.WriteFile(p, []byte(val), 0644))
			require.NoError(t, os.Chtimes(p, time.Unix(1, 5), time.Unix(1, 5)))
		}
	}
	t.Run("export selected workspace delta", func(t *testing.T) {
		store := testutil.NewStore(t)
		ctx, _, srv := transferCache(t, store, "", "source")
		srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*Changeset]{}))
		base, _ := store.BuildWith(t, nil, func(dir string) {
			populate(filepath.Join(dir, "selected"))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "sibling"), []byte("never export this"), 0600))
		})
		top, _ := store.BuildWith(t, base, func(dir string) {
			selected := filepath.Join(dir, "selected")
			p := filepath.Join(selected, "same-size")
			require.NoError(t, os.WriteFile(p, []byte("xyz"), 0644))
			require.NoError(t, os.Chtimes(p, time.Unix(1, 5), time.Unix(1, 5)))
			require.NoError(t, os.Remove(filepath.Join(selected, "gone")))
			require.NoError(t, os.RemoveAll(filepath.Join(selected, "tree")))
			require.NoError(t, os.WriteFile(filepath.Join(selected, "tree"), []byte("now file"), 0755))
			require.NoError(t, os.Symlink("tree", filepath.Join(selected, "link")))
			require.NoError(t, os.Remove(filepath.Join(selected, "links/b")))
			require.NoError(t, os.Link(filepath.Join(selected, "links/a"), filepath.Join(selected, "links/b")))
			require.NoError(t, os.Chtimes(filepath.Join(selected, "touch-dir"), time.Unix(42, 0), time.Unix(42, 0)))
		})
		dir := func(ref bkcache.ImmutableRef) dagql.ObjectResult[*Directory] {
			d := partTestDirectory(ref, "/selected")
			d.Platform = platform
			res, err := checkpointAttach(ctx, srv, d)
			require.NoError(t, err)
			return res
		}
		before, after := dir(base), dir(top)
		change, err := NewChangeset(ctx, before, after)
		require.NoError(t, err)
		ch, err := checkpointAttach(ctx, srv, change)
		require.NoError(t, err)
		overlay := &WorkspaceSourceOverlay{Changes: ch}
		_, err = writer.gitWorkspaceImage(ctx, after, before, overlay, &views)
		require.ErrorContains(t, err, "does not match pinned Git tree")
		image, err = writer.gitWorkspaceImage(ctx, before, before, overlay, &views)
		require.NoError(t, err)
		img, err := verifyFilesystemImage(ctx, cas, image)
		require.NoError(t, err)
		require.Len(t, img.chain.Layers, 2)
		clean, err := writer.gitWorkspaceImage(ctx, before, before, nil, new([]workspaceImageView))
		require.NoError(t, err)
		baseImg, err := verifyFilesystemImage(ctx, cas, clean)
		require.NoError(t, err)
		require.Len(t, baseImg.chain.Layers, 1)
		require.Equal(t, img.chain.Layers[0].Descriptor, baseImg.chain.Layers[0].Descriptor)
		// Append a second delta. Pending changes after restore must still
		// include tombstones from the first delta.
		last, _ := store.BuildWith(t, top, func(dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "selected", "last"), []byte("last"), 0644))
			require.NoError(t, os.Chtimes(filepath.Join(dir, "selected", "touch-dir"), time.Unix(43, 0), time.Unix(43, 0)))
		})
		final := filepath.Join(testutil.Root(t, last), "selected")
		delta, err := writer.putWorkspaceImageLayer(ctx, final, func(emit continuityfs.ChangeFunc) error {
			for _, p := range []string{"/last", "/touch-dir"} {
				f, err := os.Stat(filepath.Join(final, p))
				if err != nil {
					return err
				}
				if err := emit(continuityfs.ChangeKindModify, p, f, nil); err != nil {
					return err
				}
			}
			return nil
		})
		require.NoError(t, err)
		var manifest oci.Manifest
		require.NoError(t, readFilesystemMetadata(ctx, cas, image, oci.MediaTypeImageManifest, &manifest))
		image, err = writer.writeFilesystemImage(ctx, append(manifest.Layers, delta), platform)
		require.NoError(t, err)
		views[1], err = (workspaceImageTree{last, "/selected", platform}).view(final)
		require.NoError(t, err)
		emptyDir := t.TempDir()
		empty, err := writer.workspaceImageLayer(ctx, emptyDir, emptyDir)
		require.NoError(t, err)
		blob, err := cas.OpenBlob(ctx, empty.Digest)
		require.NoError(t, err)
		_, err = tar.NewReader(blob).Next()
		require.ErrorIs(t, err, io.EOF)
		require.NoError(t, blob.Close())
		noOp, err = writer.writeFilesystemImage(ctx, []oci.Descriptor{manifest.Layers[0], empty}, platform)
		require.NoError(t, err)
		img, err = verifyFilesystemImage(ctx, cas, image)
		require.NoError(t, err)
		require.Len(t, img.chain.Layers, 3)
		for i, layer := range img.chain.Layers {
			b, err := cas.OpenBlob(ctx, layer.Descriptor.Digest)
			require.NoError(t, err)
			tr := tar.NewReader(b)
			var paths []string
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				require.NoError(t, err)
				paths = append(paths, h.Name)
			}
			require.NoError(t, b.Close())
			require.NotContains(t, strings.Join(paths, "/"), "sibling")
			if i == 1 {
				require.Contains(t, paths, ".wh.gone")
				require.NotContains(t, paths, unchanged)
			}
		}
	})
	t.Run("thaw pending changes against exact base", func(t *testing.T) {
		store := testutil.NewStore(t)
		ctx, _, srv := transferCache(t, store, "", "restore")
		srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*Changeset]{}))
		// A remote source was checked out with 0022; the same pack
		// reopens locally under 0000. Use explicit modes to make the
		// regression independent of the test process's own umask.
		base, _ := store.BuildWith(t, nil, func(dir string) {
			populate(dir)
			require.NoError(t, os.Chmod(filepath.Join(dir, "gone"), 0666))
			require.NoError(t, os.Chmod(filepath.Join(dir, "tool"), 0777))
		})
		d := partTestDirectory(base, "/")
		d.Platform = platform
		root, err := checkpointAttach(ctx, srv, d)
		require.NoError(t, err)
		ws := &Workspace{rootfs: root, source: &WorkspaceSourceGitRef{}}
		r := &CheckpointSnapshotReader{store: cas, srv: srv}
		noOpWS := &Workspace{rootfs: root, source: &WorkspaceSourceGitRef{}}
		require.NoError(t, r.restoreGitWorkspaceImage(ctx, noOpWS, &checkpointWorkspace{Image: &noOp, Overlay: true}))
		_, pendingNoOp := noOpWS.OverlayChanges()
		require.True(t, pendingNoOp)
		require.NoError(t, r.restoreGitWorkspaceImage(ctx, ws, &checkpointWorkspace{Image: &image, Overlay: true, Views: views}))
		pending, ok := ws.OverlayChanges()
		require.True(t, ok)
		require.Same(t, ws.rootfs.Self(), pending.Self().Before.Self())
		before, ok := pending.Self().Before.Self().Snapshot.Peek()
		require.True(t, ok)
		after, ok := pending.Self().After.Self().Snapshot.Peek()
		require.True(t, ok)
		contents := func(ref bkcache.ImmutableRef, name, want string) {
			b, err := os.ReadFile(filepath.Join(testutil.Root(t, ref), "selected", name))
			require.NoError(t, err)
			require.Equal(t, want, string(b))
		}
		contents(before, "gone", "rm")
		for name, want := range map[string]os.FileMode{"gone": 0644, "tool": 0755} {
			info, err := os.Stat(filepath.Join(testutil.Root(t, before), "selected", name))
			require.NoError(t, err)
			require.Equal(t, want, info.Mode().Perm())
		}
		pendingSource := ws.source.(*WorkspaceSourceOverlay)
		resaved, err := writer.gitWorkspaceImage(ctx, root, pending.Self().Before, pendingSource, new([]workspaceImageView))
		require.NoError(t, err)
		require.NotEmpty(t, resaved.Digest)
		contents(after, "same-size", "xyz")
		contents(after, "tree", "now file")
		contents(after, "last", "last")
		contents(after, "link", "now file")
		final := filepath.Join(testutil.Root(t, after), "selected")
		info, err := os.Stat(final)
		require.NoError(t, err)
		require.True(t, info.ModTime().Equal(views[1].Mtime))
		selected, ok := pending.Self().After.Self().Dir.Peek()
		require.True(t, ok)
		require.Equal(t, "/selected", selected)
		a, err := os.Stat(filepath.Join(final, "links/a"))
		require.NoError(t, err)
		b, err := os.Stat(filepath.Join(final, "links/b"))
		require.NoError(t, err)
		require.True(t, os.SameFile(a, b))
		touch, err := os.Stat(filepath.Join(final, "touch-dir"))
		require.NoError(t, err)
		require.True(t, touch.ModTime().Equal(time.Unix(43, 0)))
		require.NoFileExists(t, filepath.Join(final, "gone"))
		require.NoFileExists(t, filepath.Join(final, "sibling"))
		info, err = os.Stat(filepath.Join(final, "tree"))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0755), info.Mode().Perm())
	})
}

func TestCheckpointWorkspaceImageAppend(t *testing.T) {
	cas, err := agentcheckpoint.Open(filepath.Join(t.TempDir(), "cas"))
	require.NoError(t, err)
	s := testutil.NewStore(t)
	ctx, _, srv := transferCache(t, s, "", "append")
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*Changeset]{}))
	dir := func(ref bkcache.ImmutableRef, selected string) dagql.ObjectResult[*Directory] {
		d := partTestDirectory(ref, selected)
		d.Platform = Platform{OS: "linux", Architecture: "amd64"}
		r, err := checkpointAttach(ctx, srv, d)
		require.NoError(t, err)
		return r
	}
	base, _ := s.Build(t, nil, "view/tracked", "HEAD")
	before := dir(base, "/view")
	type saved struct {
		memo     checkpointProjections
		required map[digest.Digest]bool
		image    oci.Descriptor
		layers   []oci.Descriptor
	}
	save := func(prev saved, ref bkcache.ImmutableRef, selection, owner string, pinned dagql.ObjectResult[*Directory]) saved {
		w := &CheckpointSnapshotWriter{agentHandle: owner, store: cas, required: map[digest.Digest]bool{}, previous: prev.memo, next: checkpointProjections{}}
		ch, err := NewChangeset(ctx, before, dir(ref, selection))
		require.NoError(t, err)
		obj, err := checkpointAttach(ctx, srv, ch)
		require.NoError(t, err)
		image, err := w.gitWorkspaceImage(ctx, pinned, before, &WorkspaceSourceOverlay{Changes: obj}, new([]workspaceImageView))
		require.NoError(t, err)
		var m oci.Manifest
		require.NoError(t, readFilesystemMetadata(ctx, cas, image, oci.MediaTypeImageManifest, &m))
		for _, d := range m.Layers {
			require.True(t, w.required[d.Digest], "layer must be in this receipt")
		}
		return saved{w.next, w.required, image, m.Layers}
	}
	const body = "uncommitted binary sentinel"
	first, _ := s.Build(t, base, "view/bin", body)
	dirty := save(saved{}, first, "/view", "a", before)
	require.Len(t, dirty.layers, 2)
	next, _ := s.Build(t, first, "view/tracked", "new")
	follow := save(dirty, next, "/view", "a", before)
	require.Len(t, follow.layers, 3)
	require.Equal(t, dirty.layers, follow.layers[:2])
	t.Run("compact when history is no longer authorized", func(t *testing.T) {
		del, _ := s.BuildWith(t, next, func(root string) { require.NoError(t, os.Remove(filepath.Join(root, "view/bin"))) })
		replaced, _ := s.Build(t, next, "view/bin", "safe bytes")
		sibling, _ := s.Build(t, base, "view/other", "safe bytes")
		otherView, _ := s.Build(t, next, "other/view/other", "safe bytes")
		for _, c := range []struct {
			ref  bkcache.ImmutableRef
			path string
		}{{del, "/view"}, {replaced, "/view"}, {sibling, "/view"}, {otherView, "/other/view"}} {
			out := save(follow, c.ref, c.path, "a", before)
			require.Len(t, out.layers, 2)
			require.False(t, out.required[dirty.layers[1].Digest])
			for _, layer := range out.layers {
				r, err := cas.OpenBlob(ctx, layer.Digest)
				require.NoError(t, err)
				bytes, err := io.ReadAll(r)
				require.NoError(t, r.Close())
				require.NoError(t, err)
				require.NotContains(t, string(bytes), body)
			}
		}
	})
	t.Run("re-add after cumulative whiteout", func(t *testing.T) {
		removed, _ := s.BuildWith(t, first, func(root string) { require.NoError(t, os.Remove(filepath.Join(root, "view/tracked"))) })
		old := save(saved{}, removed, "/view", "a", before)
		back, _ := s.Build(t, removed, "view/tracked", "back")
		out := save(old, back, "/view", "a", before)
		require.Len(t, out.layers, 2)
		require.False(t, out.required[old.layers[1].Digest])
		require.Len(t, out.required, 4) // no abandoned candidate layer
		_, err := verifyFilesystemImage(ctx, cas, out.image)
		require.NoError(t, err)
	})
	t.Run("multiple tips sharing a base", func(t *testing.T) {
		sibling, _ := s.Build(t, base, "view/sibling", "different artifact")
		other := save(saved{}, sibling, "/view", "a", before)
		cut := saved{memo: maps.Clone(other.memo)}
		maps.Copy(cut.memo, dirty.memo)
		for _, c := range []struct {
			parent bkcache.ImmutableRef
			prefix saved
		}{{sibling, other}, {first, dirty}} {
			child, _ := s.Build(t, c.parent, "view/edit", "x")
			out := save(cut, child, "/view", "a", before)
			require.Len(t, out.layers, 3)
			require.Equal(t, c.prefix.layers, out.layers[:2])
		}
	})
	t.Run("other agent or checkout", func(t *testing.T) {
		require.Len(t, save(dirty, next, "/view", "b", before).layers, 2)
		require.Len(t, save(dirty, next, "/view", "a", dir(base, "/view")).layers, 2)
	})
	t.Run("cap", func(t *testing.T) {
		ref, out := next, follow
		for n := 4; n <= maxWorkspaceImageLayers; n++ {
			ref, _ = s.Build(t, ref, fmt.Sprintf("view/add-%d", n), "x")
			grown := save(out, ref, "/view", "a", before)
			require.Len(t, grown.layers, n)
			require.Equal(t, out.layers, grown.layers[:n-1])
			out = grown
		}
		require.Equal(t, out.image, save(out, ref, "/view", "a", before).image)
		// Different snapshot; selected bytes unchanged.
		noop, _ := s.Build(t, ref, "outside", "not selected")
		same := save(out, noop, "/view", "a", before)
		require.Equal(t, out.image, same.image)
		compact, _ := s.Build(t, noop, "view/last", "z")
		result := save(same, compact, "/view", "a", before)
		require.Len(t, result.layers, 2)
		require.False(t, result.required[out.layers[1].Digest])
	})
}

func TestIndependentWorkspaceLinkedEdits(t *testing.T) {
	// WithFile can link an artifact to another path outside the selection.
	// Both that case and a stable group inside the view can skip the body;
	// changing the bytes or splitting/joining paths in the group cannot.
	tree := func(aliases bool, body string) string {
		root := t.TempDir()
		view := filepath.Join(root, "view")
		require.NoError(t, os.Mkdir(view, 0755))
		write := func(name string) {
			p := filepath.Join(view, name)
			require.NoError(t, os.WriteFile(p, []byte(body), 0644))
			require.NoError(t, os.Chtimes(p, testutil.FileTime, testutil.FileTime))
		}
		write("a")
		require.NoError(t, os.Link(filepath.Join(view, "a"), filepath.Join(root, "outside")))
		if aliases {
			require.NoError(t, os.Link(filepath.Join(view, "a"), filepath.Join(view, "b")))
		} else {
			write("b")
		}
		return view
	}
	base := t.TempDir()
	for _, grouped := range []bool{false, true} {
		previous := tree(grouped, "binary")
		next := tree(grouped, "binary")
		changes, ok := independentWorkspaceEdit(t.Context(), base, previous, next, false)
		require.True(t, ok)
		require.Empty(t, changes)
		require.NoError(t, os.WriteFile(filepath.Join(next, "small"), []byte("new"), 0644))
		changes, ok = independentWorkspaceEdit(t.Context(), base, previous, next, true)
		require.True(t, ok)
		require.Len(t, changes, 1)
		require.Equal(t, "/small", changes[0].path)
		_, ok = independentWorkspaceEdit(t.Context(), base, previous, tree(!grouped, "binary"), true)
		require.False(t, ok)
		_, ok = independentWorkspaceEdit(t.Context(), base, previous, tree(grouped, "edited"), true)
		require.False(t, ok)
	}
}

func TestCheckpointWorkspaceImageRejectsBaseDrift(t *testing.T) {
	store := testutil.NewStore(t)
	base, _ := store.BuildWith(t, nil, func(root string) {
		p := filepath.Join(root, "file")
		require.NoError(t, os.WriteFile(p, []byte("aaa"), 0640))
		require.NoError(t, os.Chmod(p, 0640))
	})
	orig := workspaceImageTree{snap: base, path: "/"}
	for _, tc := range []struct {
		name string
		edit func(string) error
	}{
		{"executable", func(p string) error { return os.Chmod(filepath.Join(p, "file"), 0755) }},
		{"permission", func(p string) error { return os.Chmod(filepath.Join(p, "file"), 0600) }},
		{"content", func(p string) error { return os.WriteFile(filepath.Join(p, "file"), []byte("bbb"), 0640) }},
		{"extra empty directory", func(p string) error { return os.Mkdir(filepath.Join(p, "extra"), 0755) }},
		{"symlink replacing file", func(p string) error {
			f := filepath.Join(p, "file")
			if err := os.Remove(f); err != nil {
				return err
			}
			return os.Symlink("elsewhere", f)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed, _ := store.BuildWith(t, base, func(root string) { require.NoError(t, tc.edit(root)) })
			require.ErrorContains(t, orig.checkGitBase(t.Context(), workspaceImageTree{snap: changed, path: "/"}), "does not match pinned Git tree")
		})
	}
}

func TestCheckpointWorkspaceImageOpensOnlyStoredSnapshot(t *testing.T) {
	store := testutil.NewStore(t)
	ctx, _, srv := transferCache(t, store, "", "stored")
	snap, _ := store.Build(t, nil, "selected/file", "body")
	d := partTestDirectory(nil, "/selected")
	d.Snapshot = new(LazyAccessor[bkcache.ImmutableRef, *Directory])
	d.stored = &storedSnapshot{SnapshotID: snap.SnapshotID()}
	d.storedDiagnostics = newStoredSnapshotDiagnostics()
	d.Lazy = &DirectoryRestoreLazy{LazyState: NewLazyState()}
	obj, err := checkpointAttach(ctx, srv, d)
	require.NoError(t, err)
	got, err := workspaceImageSelection(ctx, obj)
	require.NoError(t, err)
	require.Equal(t, "/selected", got.path)
	require.Equal(t, snap.SnapshotID(), got.snap.SnapshotID())
	// A part demand may win the race with whole-value restore. Opening
	// the lazy body afterwards must not acquire and overwrite its handle.
	other := partTestDirectory(nil, "/selected")
	other.Snapshot = new(LazyAccessor[bkcache.ImmutableRef, *Directory])
	other.stored = d.stored
	other.storedDiagnostics = newStoredSnapshotDiagnostics()
	other.Lazy = &DirectoryRestoreLazy{LazyState: NewLazyState()}
	require.NoError(t, other.OpenPart(ctx, dagql.PersistedPartAddress{Part: "snapshot"}))
	opened, _ := other.Snapshot.Peek()
	require.NoError(t, other.Lazy.Evaluate(ctx, other))
	active, _ := other.Snapshot.Peek()
	require.Same(t, opened, active)
	require.NoError(t, other.OnRelease(ctx))
	pending := partTestDirectory(nil, "/")
	pending.Lazy = &DirectoryGitTreeLazy{LazyState: NewLazyState()}
	result, err := dagql.NewObjectResultForCall(pending, srv, volumeTestCall("pending", pending))
	require.NoError(t, err)
	_, err = workspaceImageSelection(ctx, result)
	require.ErrorContains(t, err, "pending")
	require.False(t, pending.Lazy.IsEvaluated())
}

func TestCheckpointWorkspaceImageBacking(t *testing.T) {
	edge := snapshotEdge{Row: 1}
	img := &oci.Descriptor{MediaType: oci.MediaTypeImageManifest, Digest: digest.FromString("image"), Size: 123}
	for _, p := range []checkpointWorkspace{{Git: edge, Overlay: true}, {Directory: edge, Image: img}, {Git: edge, Image: img, Changes: edge}} {
		require.Error(t, p.snapshotImages(func(oci.Descriptor, bool) error { t.Fatal("invalid backing opened an image"); return nil }))
	}
	for _, p := range []checkpointWorkspace{{Git: edge}, {Git: edge, Changes: edge}, {Directory: edge, Changes: edge}} {
		require.NoError(t, p.snapshotImages(func(oci.Descriptor, bool) error { t.Fatal("legacy backing opened an image"); return nil }))
	}
}
