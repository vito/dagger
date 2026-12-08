package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/util/gitutil"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestBatteryGitPackOffline(t *testing.T) {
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
		require.NoError(t, writeBatteryGitPack(ctx, gitutil.NewGitCLI(gitutil.WithDir(f.dir)), sha, dir))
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
		require.NoError(t, readBatteryGitPack(ctx, r, sha, dir))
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

func TestBatteryGitPackRefusesIncompleteHistoryAndSubmodules(t *testing.T) {
	f := newPullFixture(t)
	base := f.git("rev-parse", "HEAD")
	f.git("update-index", "--add", "--cacheinfo", "160000,"+base+",dependency")
	f.git("commit", "-m", "gitlink")
	head := f.git("rev-parse", "HEAD")
	source := gitutil.NewGitCLI(gitutil.WithDir(f.dir))
	require.ErrorContains(t, writeBatteryGitPack(t.Context(), source, head, t.TempDir()), "submodules")
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, ".git", "shallow"), []byte(head+"\n"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(f.dir, ".git", "objects", base[:2], base[2:])))
	require.ErrorContains(t, writeBatteryGitPack(t.Context(), source, head, t.TempDir()), "pack git bundle prerequisites")
}

func TestBatteryGitPackRejectsNonportableHistory(t *testing.T) {
	f := newPullFixture(t)
	sha := f.commit(".gitmodules", "[submodule \"old\"]\n path = dep\n url = https://example.invalid/repo\n", "old submodule config")
	f.git("rm", ".gitmodules")
	f.git("commit", "-m", "remove submodule config")
	cli := gitutil.NewGitCLI(gitutil.WithDir(f.dir))
	require.ErrorContains(t, writeBatteryGitPack(t.Context(), cli, f.git("rev-parse", "HEAD"), t.TempDir()), "submodule configuration")
	require.ErrorContains(t, batteryGitInit(t.Context(), t.TempDir(), sha+sha[:24]), "SHA-1")
}

func TestBatteryWorkspaceRejectsEmbeddedGit(t *testing.T) {
	for _, bare := range []bool{false, true} {
		root := t.TempDir()
		require.NoError(t, checkBatteryWorkspaceTree(root))
		dir := filepath.Join(root, "source")
		require.NoError(t, os.Mkdir(dir, 0o700))
		args := []string{"init", "--quiet"}
		if bare {
			args = append(args, "--bare")
		}
		gitBundleTestRun(t, dir, args...)
		require.ErrorContains(t, checkBatteryWorkspaceTree(root), "use a GitRef base")
	}
}

func batteryTestEmptyDir(t *testing.T, ctx context.Context, srv *dagql.Server) dagql.ObjectResult[*Directory] {
	t.Helper()
	d := &Directory{Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	d.SetPath("/")
	d.SetSnapshot(nil)
	res, err := batteryAttach(ctx, srv, d)
	require.NoError(t, err)
	return res
}

func TestBatteryWorkspaceDirectoryAddressAcrossRestores(t *testing.T) {
	f := newWorkspaceRelationFixture(t)
	ctx := engine.ContextWithClientMetadata(f.ctx, &engine.ClientMetadata{SessionID: "workspace-relation", ClientID: "opening"})
	f.srv.InstallObject(dagql.NewClass(f.srv, dagql.ClassOpts[*Workspace]{}))
	load := func() dagql.ObjectResult[*Workspace] {
		// Model an independently thawed leaf: same content, fresh handle.
		dir := batteryTestEmptyDir(t, ctx, f.srv)
		id, err := dir.ID()
		require.NoError(t, err)
		edge := snapshotEdge{Row: id.EngineResultID(), value: dir}
		r := &BatteryReader{srv: f.srv, seen: map[uint64]dagql.AnyObjectResult{edge.Row: dir}}
		res, err := r.workspace(ctx, &batteryWorkspace{Directory: edge, Cwd: "."})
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

func TestBatteryWorkspaceOverlayEdges(t *testing.T) {
	f := newWorkspaceRelationFixture(t)
	ctx := engine.ContextWithClientMetadata(f.ctx, &engine.ClientMetadata{SessionID: "workspace-relation", ClientID: "opening"})
	f.srv.InstallObject(dagql.NewClass(f.srv, dagql.ClassOpts[*Workspace]{}))
	f.srv.InstallObject(dagql.NewClass(f.srv, dagql.ClassOpts[*Changeset]{}))
	before, after := batteryTestEmptyDir(t, ctx, f.srv), batteryTestEmptyDir(t, ctx, f.srv)
	changes, err := NewChangeset(ctx, before, after)
	require.NoError(t, err)
	ch, err := batteryAttach(ctx, f.srv, changes)
	require.NoError(t, err)
	ws := directoryWorkspace(before, "directory://base")
	ws.Cwd, ws.ConfigFile = "sub", "sub/dagger.toml"
	ws.SetSource(NewWorkspaceSourceOverlay(ws.Source(), nil, nil, ch))
	obj, err := batteryAttach(ctx, f.srv, ws)
	require.NoError(t, err)
	for _, name := range []string{"FrozenFilesystem", "FrozenChangeset", "FrozenWorkspace"} {
		snapshotClasses[name](f.srv)
	}
	w := &BatteryWriter{srv: f.srv, frozen: f.srv, seen: map[uint64]snapshotEdge{}, visiting: map[uint64]bool{}}
	r := &BatteryReader{srv: f.srv, seen: map[uint64]dagql.AnyObjectResult{}}
	// Focus on the workspace and changeset graph: pre-seed independently
	// projected leaves rather than needing a daemon to transfer real layers.
	for _, dir := range []dagql.ObjectResult[*Directory]{before, after} {
		leaf, err := freezePayload(ctx, w, &batteryFilesystem{})
		require.NoError(t, err)
		ref, err := leaf.ID()
		require.NoError(t, err)
		id, err := dir.ID()
		require.NoError(t, err)
		w.seen[id.EngineResultID()] = snapshotEdge{Row: ref.EngineResultID(), value: leaf}
		r.seen[ref.EngineResultID()] = dir
	}
	root, err := w.workspace(ctx, obj)
	require.NoError(t, err)
	bundle, err := f.cache.ExportMaterializedGraph(ctx, root, snapshotPolicy)
	require.NoError(t, err)
	// Workspace, Changeset and two leaves: Before aliases the workspace base.
	require.Len(t, bundle.Values, 4)
	p, ok := dagql.UnwrapAs[*frozen[*batteryWorkspace]](root)
	require.True(t, ok)
	restored, err := r.workspace(ctx, p.State)
	require.NoError(t, err)
	o, ok := restored.Self().OverlayChanges()
	require.True(t, ok)
	require.Equal(t, before.Self(), o.Self().Before.Self())
	require.Equal(t, after.Self(), restored.Self().Rootfs().Self())
	require.True(t, restored.Self().IsValueWorkspace())
	require.Empty(t, restored.Self().HostPath())
	require.Equal(t, "sub", restored.Self().Cwd)
	require.Equal(t, "sub/dagger.toml", restored.Self().ConfigFile)
	_, err = r.workspace(ctx, &batteryWorkspace{Directory: p.State.Directory, Cwd: "../host"})
	require.ErrorContains(t, err, "invalid checkpoint workspace path")
}
