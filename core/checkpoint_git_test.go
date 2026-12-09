package core

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/config"
	"github.com/dagger/dagger/engine/snapshots/testutil"
	"github.com/dagger/dagger/internal/buildkit/util/compression"
	"github.com/dagger/dagger/util/gitutil"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestCheckpointOpeningCheckout(t *testing.T) {
	f := newWorkspaceRelationFixture(t)
	store := testutil.NewStore(t)
	ctx, _, srv := transferCache(t, store, "", "opening")
	ws := gitRefWorkspace(f.gitRef("https://example.com/repo.git", shaA, shaA))
	ref, _ := ws.SourceGitRef()
	url, err := gitutil.ParseURL("https://example.com/repo.git")
	require.NoError(t, err)
	remote := &RemoteGitRepository{URL: url}
	ref.Self().Repo.Self().Backend = remote
	ref.Self().Backend = &RemoteGitRef{Ref: ref.Self().Ref, repo: remote}
	tree := func(value string) dagql.ObjectResult[*Directory] {
		snap, _ := store.BuildWith(t, nil, func(root string) {
			require.NoError(t, os.WriteFile(filepath.Join(root, "submodule-file"), []byte(value), 0644))
		})
		res, err := checkpointAttach(ctx, srv, partTestDirectory(snap, "/"))
		require.NoError(t, err)
		return res
	}
	ws.SetRootfs(tree("original"))
	match, err := checkoutMatch(ctx, ws)
	require.NoError(t, err)
	probeCtx := context.WithValue(ctx, openingBaseKey{}, match)
	require.NoError(t, CheckOpeningBaseIdentity(probeCtx, shaA, url.Remote()))
	require.ErrorContains(t, CheckOpeningBaseIdentity(probeCtx, shaB, url.Remote()), "HEAD does not match")
	require.ErrorContains(t, CheckOpeningBaseIdentity(probeCtx, shaA, "https://example.com/other"), "remote does not match")
	f.srv.InstallObject(dagql.NewClass(f.srv, dagql.ClassOpts[*Workspace]{}))
	dest, err := dagql.NewObjectResultForCall(ws, f.srv, volumeTestCall("opening", ws))
	require.NoError(t, err)
	opening := &checkpointOpeningCheckout{value: dest, match: match}
	got, err := opening.resolve(ctx, nil, match)
	require.NoError(t, err)
	require.Same(t, ws, got.Self())
	other := ws.Clone()
	other.SetRootfs(tree("different selected bytes, same commit"))
	changed, err := checkoutMatch(ctx, other)
	require.NoError(t, err)
	require.Equal(t, match.SHA, changed.SHA)
	require.NotEqual(t, match.State, changed.State)
	_, err = opening.resolve(ctx, nil, changed)
	require.ErrorContains(t, err, "does not match")
	other = ws.Clone()
	other.SetSelectedEnv("other")
	changed, err = checkoutMatch(ctx, other)
	require.NoError(t, err)
	require.NotEqual(t, match.State, changed.State)
	_, err = checkoutMatch(ctx, withOverlay(ws))
	require.ErrorContains(t, err, "clean Git snapshot")
	remote.AuthUsername = "private"
	_, err = checkoutMatch(ctx, ws)
	require.ErrorContains(t, err, "unauthenticated HTTPS")
	_, err = (*checkpointOpeningCheckout)(nil).resolve(ctx, nil, match)
	require.ErrorContains(t, err, "requires the opening client")
	require.ErrorContains(t, (&checkpointWorkspace{Opening: &match, Cwd: "other"}).checkBacking(), "replacement state")
}

func TestCheckpointOpeningCheckoutPendingEdits(t *testing.T) {
	store := testutil.NewStore(t)
	ctx, _, srv := transferCache(t, store, "", "opening-edits")
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*Workspace]{}))
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*Changeset]{}))
	snapshotClasses["FrozenWorkspace"](srv)
	cas, err := OpenCheckpointStore(filepath.Join(t.TempDir(), "cas"))
	require.NoError(t, err)
	base, _ := store.BuildWith(t, nil, func(root string) {
		require.NoError(t, os.Mkdir(filepath.Join(root, "dep"), 0755))
		for p, data := range map[string]string{"tracked": "original", "gone": "deleted", ".gitignore": "out/\n", "dep/.git": "gitdir: ../.git/modules/dep", "dep/source": "unchanged"} {
			require.NoError(t, os.WriteFile(filepath.Join(root, p), []byte(data), 0644))
		}
		// Inherited links are not in the layer and may not be followed.
		require.NoError(t, os.Symlink("/outside", filepath.Join(root, "external")))
		require.NoError(t, normalizeGitCheckoutTimes(ctx, root, ""))
	})
	binary := []byte{0xff, 0, 1, 2, 0xff}
	top, _ := store.BuildWith(t, base, func(root string) {
		// A checkout copy can give an untouched submodule file a fresh mtime.
		now := time.Now()
		require.NoError(t, os.Chtimes(filepath.Join(root, "dep/source"), now, now))
		require.NoError(t, os.WriteFile(filepath.Join(root, "tracked"), []byte("updated"), 0644))
		require.NoError(t, os.Remove(filepath.Join(root, "gone")))
		require.NoError(t, os.Mkdir(filepath.Join(root, "out"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "out", "bin"), binary, 0755))
	})
	dir := func(snap bkcache.ImmutableRef) dagql.ObjectResult[*Directory] {
		res, err := checkpointAttach(ctx, srv, partTestDirectory(snap, "/"))
		require.NoError(t, err)
		return res
	}
	before := dir(base)
	changes := func(top bkcache.ImmutableRef) dagql.ObjectResult[*Changeset] {
		ch, err := NewChangeset(ctx, before, dir(top))
		require.NoError(t, err)
		res, err := checkpointAttach(ctx, srv, ch)
		require.NoError(t, err)
		return res
	}
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*GitRepository]{}))
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*GitRef]{}))
	url, err := gitutil.ParseURL("https://example.com/repo.git")
	require.NoError(t, err)
	remote := &RemoteGitRepository{URL: url}
	repo, err := checkpointAttach(ctx, srv, &GitRepository{URL: dagql.NonNull(dagql.String(url.Remote())), Backend: remote})
	require.NoError(t, err)
	commit := &gitutil.Ref{Name: shaA, SHA: shaA}
	ref, err := checkpointAttach(ctx, srv, &GitRef{Repo: repo, Ref: commit, Backend: &RemoteGitRef{Ref: commit, repo: remote}})
	require.NoError(t, err)
	ws := gitRefWorkspace(ref.Result)
	ws.SetRootfs(before)
	ws.SetModuleClients(map[string][]string{".": {"tool"}})
	match, err := checkoutMatch(ctx, ws)
	require.NoError(t, err)
	dest, err := dagql.NewObjectResultForCall(ws, srv, volumeTestCall("opening", ws))
	require.NoError(t, err)
	opening := &checkpointOpeningCheckout{value: dest, match: match}
	w := &CheckpointSnapshotWriter{opening: opening, srv: srv, frozen: srv, store: cas, required: map[digest.Digest]bool{}}
	edited := ws.Clone()
	edited.SetSource(NewWorkspaceSourceOverlay(ws.source, nil, nil, changes(top)))
	edited.SetRootfs(dagql.ObjectResult[*Directory]{})
	frozenRow, err := w.openingWorkspace(ctx, edited)
	require.NoError(t, err)
	payload, ok := dagql.UnwrapAs[*frozen[*checkpointWorkspace]](frozenRow)
	require.True(t, ok)
	p := payload.State
	require.Equal(t, match, *p.Opening)
	require.Equal(t, map[digest.Digest]bool{p.Delta.Layer.Digest: true}, w.required)
	var names []string
	require.NoError(t, walkFilesystemTar(ctx, cas, p.Delta.Layer, func(h *tar.Header) { names = append(names, h.Name) }))
	require.ElementsMatch(t, []string{"tracked", ".wh.gone", "out/", "out/bin"}, names)
	r := &CheckpointSnapshotReader{opening: opening, srv: srv, store: cas}
	restored, err := r.workspace(ctx, p)
	require.NoError(t, err)
	require.Empty(t, restored.Self().HostPath())
	require.Equal(t, []string{"tool"}, restored.Self().ModuleClients("."))
	_, ok = restored.Self().SourceGitRef()
	require.True(t, ok)
	pending, ok := restored.Self().OverlayChanges()
	require.True(t, ok)
	require.Same(t, before.Self(), pending.Self().Before.Self())
	after, ok := pending.Self().After.Self().Snapshot.Peek()
	require.True(t, ok)
	read := func(snap bkcache.ImmutableRef, p string) []byte {
		data, err := os.ReadFile(filepath.Join(testutil.Root(t, snap), p))
		require.NoError(t, err)
		return data
	}
	require.Equal(t, "updated", string(read(after, "tracked")))
	require.Equal(t, binary, read(after, "out/bin"))
	require.NoFileExists(t, filepath.Join(testutil.Root(t, after), "gone"))
	require.Equal(t, "original", string(read(base, "tracked")))
	require.Equal(t, "deleted", string(read(base, "gone")))
	require.NoDirExists(t, filepath.Join(testutil.Root(t, base), "out"))
	_, ok = ws.OverlayChanges()
	require.False(t, ok)
	inSubmodule, _ := store.BuildWith(t, base, func(root string) {
		require.NoError(t, os.WriteFile(filepath.Join(root, "dep/source"), []byte("pending"), 0644))
	})
	_, err = w.openingDelta(ctx, changes(inSubmodule))
	require.ErrorContains(t, err, "edits to submodule")
	linked, _ := store.BuildWith(t, base, func(root string) {
		require.NoError(t, os.Link(filepath.Join(root, "tracked"), filepath.Join(root, "alias")))
	})
	_, err = w.openingDelta(ctx, changes(linked))
	require.ErrorContains(t, err, "changes project hardlinks")
	newDir, _ := store.BuildWith(t, base, func(root string) {
		p := filepath.Join(root, "tracked")
		require.NoError(t, os.Remove(p))
		require.NoError(t, os.Mkdir(p, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(p, "file"), binary, 0644))
	})
	delta, err := w.openingDelta(ctx, changes(newDir))
	require.NoError(t, err)
	flip := ws.Clone()
	require.NoError(t, r.restoreOpeningDelta(ctx, flip, delta))
	snap, ok := flip.Rootfs().Self().Snapshot.Peek()
	require.True(t, ok)
	require.Equal(t, binary, read(snap, "tracked/file"))
}

func TestCheckpointGitPackLayerTimestamp(t *testing.T) {
	ctx := t.Context()
	f := newPullFixture(t)
	data := make([]byte, 1<<20)
	rand.Read(data)
	sha := f.commit("data", string(data), "payload")
	store := testutil.NewStore(t)
	cli := gitutil.NewGitCLI(gitutil.WithDir(f.dir))
	var pack, layer digest.Digest
	for i := range 3 {
		ref, _ := store.BuildWith(t, nil, func(root string) {
			require.NoError(t, writeCheckpointGitPack(ctx, cli, sha, root, false))
			name := filepath.Join(root, "history.pack")
			b, err := os.ReadFile(name)
			require.NoError(t, err)
			got := digest.FromBytes(b)
			if i == 0 {
				pack = got
			}
			require.Equal(t, pack, got)
			info, err := os.Stat(name)
			require.NoError(t, err)
			require.Equal(t, int64(0), info.ModTime().Unix())
			if i == 2 {
				// Model the old archive made at another time: identical bytes,
				// with a different mtime as the only tar-visible difference.
				require.NoError(t, os.Chtimes(name, time.Unix(1, 0), time.Unix(1, 0)))
			}
		})
		chain, err := ref.ExportChain(ctx, config.RefConfig{Compression: compression.New(compression.Uncompressed).SetForce(true)})
		require.NoError(t, err)
		require.Len(t, chain.Layers, 1)
		d := chain.Layers[0].Descriptor
		require.NoError(t, chain.Release(ctx))
		t.Logf("sample=%d pack=%s layer=%s bytes=%d", i, pack, d.Digest, d.Size)
		if i == 0 {
			layer = d.Digest
		} else if i == 1 {
			require.Equal(t, layer, d.Digest)
		} else {
			require.NotEqual(t, layer, d.Digest)
		}
	}
}

func TestCheckpointGitPackOffline(t *testing.T) {
	ctx := t.Context()
	f := newPullFixture(t)
	base := f.git("rev-parse", "HEAD")
	f.git("switch", "source")
	wanted := f.commit("worker.txt", "from worker\n", "worker")
	f.git("switch", "main")
	receiver := f.commit("receiver.txt", "receiver\n", "receiver")
	f.git("switch", "-c", "unrelated")
	private := f.commit("private.txt", "not reachable\n", "private")
	f.git("remote", "add", "origin", "https://token:secret@example.invalid/private.git")
	f.git("gc", "--quiet") // One source pack now mixes all three histories.

	pack := func(sha string) string {
		t.Helper()
		dir := t.TempDir()
		require.NoError(t, writeCheckpointGitPack(ctx, gitutil.NewGitCLI(gitutil.WithDir(f.dir)), sha, dir, false))
		return filepath.Join(dir, "history.pack")
	}
	sourcePack, receiverPack := pack(wanted), pack(receiver)
	require.NoError(t, os.RemoveAll(f.dir))
	unpack := func(packPath, sha string) string {
		t.Helper()
		dir := t.TempDir()
		r, err := os.Open(packPath)
		require.NoError(t, err)
		defer r.Close()
		require.NoError(t, readCheckpointGitPack(ctx, r, sha, dir, false))
		require.Equal(t, sha, gitBundleTestRun(t, dir, "rev-parse", "HEAD"))
		require.Equal(t, base, gitBundleTestRun(t, dir, "rev-parse", "HEAD^"))
		require.Empty(t, gitBundleTestRun(t, dir, "remote"))
		_, err = runGitEnv(ctx, dir, "cat-file", "-e", private)
		require.Error(t, err)
		return dir
	}
	source, dest := unpack(sourcePack, wanted), unpack(receiverPack, receiver)
	worktree := t.TempDir()
	gitBundleTestRun(t, dest, "worktree", "add", "--detach", worktree, receiver)
	gitBundleTestRun(t, worktree, "fetch", "--no-tags", source, wanted)
	picks, err := foldWorkspacePull(ctx, worktree, wanted, nil, WorkspacePullOpts{MaxCommits: 10, Commits: []string{wanted}})
	require.NoError(t, err)
	require.Len(t, picks, 1)
	require.Equal(t, WorkspaceCommitPickable, picks[0].Status)
	require.Equal(t, receiver, gitBundleTestRun(t, worktree, "rev-parse", "HEAD^"))
	require.Equal(t, "from worker", gitBundleTestRun(t, worktree, "show", "HEAD:worker.txt"))
}

func TestCheckpointGitPackRefusesIncompleteHistoryAndSubmodules(t *testing.T) {
	f := newPullFixture(t)
	base := f.git("rev-parse", "HEAD")
	f.git("update-index", "--add", "--cacheinfo", "160000,"+base+",dependency")
	f.git("commit", "-m", "gitlink")
	head := f.git("rev-parse", "HEAD")
	source := gitutil.NewGitCLI(gitutil.WithDir(f.dir))
	require.ErrorContains(t, writeCheckpointGitPack(t.Context(), source, head, t.TempDir(), false), "submodules")
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, ".git", "shallow"), []byte(head+"\n"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(f.dir, ".git", "objects", base[:2], base[2:])))
	require.ErrorContains(t, writeCheckpointGitPack(t.Context(), source, head, t.TempDir(), false), "pack git bundle prerequisites")
}

func TestCheckpointGitPackRejectsNonportableHistory(t *testing.T) {
	f := newPullFixture(t)
	sha := f.commit(".gitmodules", "[submodule \"old\"]\n path = dep\n url = https://example.invalid/repo\n", "old submodule config")
	f.git("rm", ".gitmodules")
	f.git("commit", "-m", "remove submodule config")
	cli := gitutil.NewGitCLI(gitutil.WithDir(f.dir))
	require.ErrorContains(t, writeCheckpointGitPack(t.Context(), cli, f.git("rev-parse", "HEAD"), t.TempDir(), false), "submodule configuration")
	require.ErrorContains(t, checkpointGitInit(t.Context(), t.TempDir(), sha+sha[:24]), "SHA-1")
}

func TestCheckpointWorkspaceRejectsEmbeddedGit(t *testing.T) {
	for _, bare := range []bool{false, true} {
		root := t.TempDir()
		require.NoError(t, checkCheckpointWorkspaceTree(root))
		dir := filepath.Join(root, "source")
		require.NoError(t, os.Mkdir(dir, 0o700))
		args := []string{"init", "--quiet"}
		if bare {
			args = append(args, "--bare")
		}
		gitBundleTestRun(t, dir, args...)
		require.ErrorContains(t, checkCheckpointWorkspaceTree(root), "use a GitRef base")
	}
}

func checkpointTestEmptyDir(t *testing.T, ctx context.Context, srv *dagql.Server) dagql.ObjectResult[*Directory] {
	t.Helper()
	d := &Directory{Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	d.SetPath("/")
	d.SetSnapshot(nil)
	res, err := checkpointAttach(ctx, srv, d)
	require.NoError(t, err)
	return res
}

func TestCheckpointWorkspaceDirectoryAddressAcrossRestores(t *testing.T) {
	f := newWorkspaceRelationFixture(t)
	ctx := engine.ContextWithClientMetadata(f.ctx, &engine.ClientMetadata{SessionID: "workspace-relation", ClientID: "opening"})
	f.srv.InstallObject(dagql.NewClass(f.srv, dagql.ClassOpts[*Workspace]{}))
	f.srv.InstallObject(dagql.NewClass[*frozen[*checkpointFilesystem]](f.srv))
	load := func() dagql.ObjectResult[*Workspace] {
		// Model an independently thawed leaf: same content, fresh handle.
		dir := checkpointTestEmptyDir(t, ctx, f.srv)
		leaf, err := freezePayload(ctx, &CheckpointSnapshotWriter{frozen: f.srv}, &checkpointFilesystem{Kind: "Directory", Name: "/"})
		require.NoError(t, err)
		id, err := leaf.ID()
		require.NoError(t, err)
		edge := snapshotEdge{Row: id.EngineResultID(), value: leaf}
		r := &CheckpointSnapshotReader{srv: f.srv, seen: map[uint64]dagql.AnyObjectResult{edge.Row: dir}}
		res, err := r.workspace(ctx, &checkpointWorkspace{Directory: edge, Cwd: "."})
		require.NoError(t, err)
		return res
	}
	first, second := load(), load()
	firstRecipe, err := first.Self().Rootfs().RecipeDigest(ctx)
	require.NoError(t, err)
	secondRecipe, err := second.Self().Rootfs().RecipeDigest(ctx)
	require.NoError(t, err)
	require.NotEqual(t, firstRecipe, secondRecipe)
	require.Equal(t, "directory://"+digest.FromBytes(nil).String(), first.Self().Address)
	require.Equal(t, first.Self().Address, second.Self().Address)
}

func TestCheckpointWorkspaceOverlayEdges(t *testing.T) {
	f := newWorkspaceRelationFixture(t)
	ctx := engine.ContextWithClientMetadata(f.ctx, &engine.ClientMetadata{SessionID: "workspace-relation", ClientID: "opening"})
	f.srv.InstallObject(dagql.NewClass(f.srv, dagql.ClassOpts[*Workspace]{}))
	f.srv.InstallObject(dagql.NewClass(f.srv, dagql.ClassOpts[*Changeset]{}))
	before, after := checkpointTestEmptyDir(t, ctx, f.srv), checkpointTestEmptyDir(t, ctx, f.srv)
	changes, err := NewChangeset(ctx, before, after)
	require.NoError(t, err)
	ch, err := checkpointAttach(ctx, f.srv, changes)
	require.NoError(t, err)
	ws := directoryWorkspace(before, "directory://base")
	ws.Cwd, ws.ConfigFile, ws.LockFile = "sub", "sub/dagger.toml", "sub/dagger.lock"
	ws.SetSelectedEnv("development")
	ws.SetModuleClients(map[string][]string{"sub": {"original"}})
	ws.SetSource(NewWorkspaceSourceOverlay(ws.Source(), nil, nil, ch))
	obj, err := checkpointAttach(ctx, f.srv, ws)
	require.NoError(t, err)
	for _, name := range []string{"FrozenFilesystem", "FrozenChangeset", "FrozenWorkspace"} {
		snapshotClasses[name](f.srv)
	}
	w := &CheckpointSnapshotWriter{srv: f.srv, frozen: f.srv, seen: map[uint64]snapshotEdge{}, visiting: map[uint64]bool{}}
	// Focus on the workspace and changeset graph: pre-seed independently
	// projected leaves rather than needing a daemon to transfer real layers.
	for name, dir := range map[string]dagql.ObjectResult[*Directory]{"before": before, "after": after} {
		leaf, err := freezePayload(ctx, w, &checkpointFilesystem{Kind: "Directory", Name: name, Bundle: digest.FromString(name)})
		require.NoError(t, err)
		ref, err := leaf.ID()
		require.NoError(t, err)
		id, err := dir.ID()
		require.NoError(t, err)
		w.seen[id.EngineResultID()] = snapshotEdge{Row: ref.EngineResultID(), value: leaf}
	}
	root, err := w.workspace(ctx, obj)
	require.NoError(t, err)
	ws.ModuleClients("sub")[0] = "edited-after-freeze"
	bundle, err := f.cache.ExportMaterializedGraph(ctx, root, snapshotPolicy)
	require.NoError(t, err)
	// Workspace, Changeset and two leaves: Before aliases the workspace base.
	require.Len(t, bundle.Values, 4)
	wire, err := json.Marshal(bundle)
	require.NoError(t, err)
	cold := newWorkspaceRelationFixture(t)
	cold.srv.InstallObject(dagql.NewClass(cold.srv, dagql.ClassOpts[*Workspace]{}))
	cold.srv.InstallObject(dagql.NewClass(cold.srv, dagql.ClassOpts[*Changeset]{}))
	for _, name := range []string{"FrozenFilesystem", "FrozenChangeset", "FrozenWorkspace"} {
		snapshotClasses[name](cold.srv)
	}
	ctx = engine.ContextWithClientMetadata(cold.ctx, &engine.ClientMetadata{SessionID: "workspace-relation", ClientID: "opening"})
	imported, err := cold.cache.ImportMaterializedGraph(ctx, cold.srv, "workspace-relation", wire, digest.FromBytes(wire), snapshotPolicy)
	require.NoError(t, err)
	p, ok := dagql.UnwrapAs[*frozen[*checkpointWorkspace]](imported)
	require.True(t, ok)
	cp, ok := dagql.UnwrapAs[*frozen[*checkpointChangeset]](p.State.Changes.value)
	require.True(t, ok)
	r := &CheckpointSnapshotReader{srv: cold.srv, seen: map[uint64]dagql.AnyObjectResult{}}
	before, after = checkpointTestEmptyDir(t, ctx, cold.srv), checkpointTestEmptyDir(t, ctx, cold.srv)
	for name, edge := range map[string]snapshotEdge{"before": cp.State.Before, "after": cp.State.After} {
		leaf, ok := dagql.UnwrapAs[*frozen[*checkpointFilesystem]](edge.value)
		require.True(t, ok)
		require.Equal(t, digest.FromString(name), leaf.State.Bundle)
		id, err := edge.value.ID()
		require.NoError(t, err)
		if name == "before" {
			r.seen[id.EngineResultID()] = before
		} else {
			r.seen[id.EngineResultID()] = after
		}
	}
	restored, err := r.workspace(ctx, p.State)
	require.NoError(t, err)
	o, ok := restored.Self().OverlayChanges()
	require.True(t, ok)
	base, ok := restored.Self().BaseSource().(*WorkspaceSourceDirectory)
	require.True(t, ok)
	require.Same(t, before.Self(), base.Root.Self())
	require.Same(t, before.Self(), o.Self().Before.Self())
	require.Same(t, after.Self(), restored.Self().Rootfs().Self())
	require.True(t, restored.Self().IsValueWorkspace())
	require.Empty(t, restored.Self().HostPath())
	require.Equal(t, []string{"original"}, restored.Self().ModuleClients("sub"))
	restored.Self().ModuleClients("sub")[0] = "edited-after-thaw"
	require.Equal(t, []string{"original"}, p.State.ModuleClients["sub"])
	require.Equal(t, "sub", restored.Self().Cwd)
	require.Equal(t, "sub/dagger.toml", restored.Self().ConfigFile)
	require.Equal(t, "sub/dagger.lock", restored.Self().LockFile)
	require.Equal(t, "development", restored.Self().SelectedEnv())
	_, err = r.workspace(ctx, &checkpointWorkspace{Directory: p.State.Directory, Cwd: "../host"})
	require.ErrorContains(t, err, "invalid checkpoint workspace path")
}
