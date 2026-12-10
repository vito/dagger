package core

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/containerd/errdefs"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/testutil"
	"github.com/dagger/dagger/util/gitutil"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

// Observe the actual immutable handles returned to the saver. Holding the Go
// interface here doesn't retain its underlying ref after Release.
type checkpointExportRefTracker struct {
	bkcache.SnapshotManager
	committed []bkcache.ImmutableRef
}

type checkpointExportMutable struct {
	bkcache.MutableRef
	tracker *checkpointExportRefTracker
}

func (s *checkpointExportRefTracker) New(ctx context.Context, parent bkcache.ImmutableRef, opts ...bkcache.RefOption) (bkcache.MutableRef, error) {
	ref, err := s.SnapshotManager.New(ctx, parent, opts...)
	if err != nil {
		return nil, err
	}
	return &checkpointExportMutable{ref, s}, nil
}

func (r *checkpointExportMutable) Commit(ctx context.Context) (bkcache.ImmutableRef, error) {
	ref, err := r.MutableRef.Commit(ctx)
	if err == nil {
		r.tracker.committed = append(r.tracker.committed, ref)
	}
	return ref, err
}

// Count only the caller's real synthetic Directory/File rows. Thaws also
// create such rows: sample deltas within the save-only interval.
func checkpointExportSessionRows(t testing.TB, c *dagql.Cache, session string) int {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, c.WriteDebugCacheSnapshot(&buf))
	var debug dagql.CacheDebugSnapshot
	require.NoError(t, json.Unmarshal(buf.Bytes(), &debug))
	var owned []uint64
	for _, s := range debug.SessionResults {
		if s.SessionID == session {
			owned = s.SharedResultIDs
		}
	}
	n := 0
	for _, row := range debug.Results {
		if row.ResultCall != nil && row.ResultCall.SyntheticOp == "checkpointState" && (row.TypeName == "Directory" || row.TypeName == "File") && slices.Contains(owned, row.SharedResultID) {
			n++
		}
	}
	return n
}

type checkpointExportTestServer struct{ *cacheVolumeTestQueryServer }

func (*checkpointExportTestServer) Platform() Platform {
	return Platform{OS: "linux", Architecture: "amd64"}
}

func TestCheckpointGitExportLifetime(t *testing.T) {
	source := testutil.NewStore(t)
	ctx, cache, srv := transferCache(t, source, "", "save")
	var sha string
	base, _ := source.BuildWith(t, nil, func(root string) {
		require.NoError(t, os.Mkdir(filepath.Join(root, "selected"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "selected", "file"), []byte("one"), 0644))
		gitBundleTestRun(t, root, "init", "--quiet", "--template=")
		gitBundleTestRun(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-m", "initial")
		sha = gitBundleTestRun(t, root, "rev-parse", "HEAD")
	})
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*GitRepository]{}))
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*GitRef]{}))
	dir, err := checkpointAttach(ctx, srv, partTestDirectory(base, "/"))
	require.NoError(t, err)
	backend := &LocalGitRepository{Directory: dir}
	pinned := &gitutil.Ref{SHA: sha}
	repo, err := checkpointAttach(ctx, srv, &GitRepository{Backend: backend, Remote: &gitutil.Remote{Head: pinned}})
	require.NoError(t, err)
	obj, err := checkpointAttach(ctx, srv, &GitRef{Repo: repo, Ref: pinned, Backend: &LocalGitRef{Ref: pinned, repo: backend}})
	require.NoError(t, err)
	q, err := CurrentQuery(ctx)
	require.NoError(t, err)
	tracker := &checkpointExportRefTracker{SnapshotManager: source.Manager}
	q.Server = &checkpointExportTestServer{&cacheVolumeTestQueryServer{mockServer: &mockServer{}, cacheManager: tracker}}
	graph, err := dagql.NewCache(ctx, "", nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, graph.Close(context.Background())) })
	frozenSrv, err := frozenSchema(dagql.ContextWithCache(ctx, graph), q)
	require.NoError(t, err)
	checkpointDir := filepath.Join(t.TempDir(), "checkpoints")
	store, err := agentcheckpoint.Open(checkpointDir)
	require.NoError(t, err)
	w := &CheckpointSnapshotWriter{srv: srv, frozen: frozenSrv, graphCache: graph, store: store, required: map[digest.Digest]bool{}, next: checkpointProjections{}}
	borrowed, err := source.Manager.GetBySnapshotID(ctx, base.SnapshotID())
	require.NoError(t, err)
	selected := attachTransferObject(t, ctx, cache, srv, "save", "selected", partTestDirectory(borrowed, "/selected"))
	transferLeases := func() []string {
		all, err := source.Leases.List(ctx)
		require.NoError(t, err)
		var ids []string
		for _, l := range all {
			if l.Labels["dagger.io/snapshot-transfer"] == "true" {
				ids = append(ids, l.ID)
			}
		}
		return ids
	}
	beforeLeases := transferLeases()
	// One positive control: the source directory is still session-owned.
	before := checkpointExportSessionRows(t, cache, "save")
	require.Equal(t, 1, before)
	for _, fail := range []bool{false, true} {
		tracker.committed = nil
		if fail {
			// Fail the CAS put after the temporary snapshot and its export chain exist.
			require.NoError(t, os.RemoveAll(filepath.Join(checkpointDir, "blobs")))
		}
		// In the engine the save's operation lease remains valid until the
		// call ends. Leaf handles and transfer leases must close earlier.
		opCtx, endSave, err := bkcache.WithLazyLease(ctx, source.Leases)
		require.NoError(t, err)
		_, gitErr := w.gitRef(opCtx, obj)
		_, dirErr := w.filesystem(opCtx, selected)
		if fail {
			require.ErrorIs(t, gitErr, os.ErrNotExist)
			require.ErrorIs(t, dirErr, os.ErrNotExist)
		} else {
			require.NoError(t, gitErr)
			require.NoError(t, dirErr)
		}
		require.ElementsMatch(t, beforeLeases, transferLeases())
		require.Len(t, tracker.committed, 2, "pack and selected directory")
		for _, ref := range tracker.committed {
			_, err := ref.Mount(ctx, true)
			require.ErrorContains(t, err, "invalid immutable ref")
		}
		require.NoError(t, endSave(ctx))
		source.GC(t)
		for _, ref := range tracker.committed {
			_, err := source.Snapshots.Stat(ctx, ref.SnapshotID())
			require.ErrorIs(t, err, errdefs.ErrNotFound)
		}
		require.Equal(t, before, checkpointExportSessionRows(t, cache, "save"))
		if !fail {
			// The producer snapshot and lease have been collected. The
			// exact live input still projects without creating another pack.
			key := projectionKey(obj, "git-pack")
			p := w.next[key]
			require.NotEmpty(t, p.bundle)
			require.NotEmpty(t, p.layer)
			parts := []digest.Digest{p.bundle, p.layer}
			rev, err := store.Commit(ctx, "pack", "", nil, parts)
			require.NoError(t, err)
			ars := NewAgentRuntimes()
			ars.rememberProjections("pack", rev, w)
			rev, _, err = store.Load(ctx, "pack")
			require.NoError(t, err)
			reuse := &CheckpointSnapshotWriter{frozen: frozenSrv, graphCache: graph, store: store, previous: ars.previousProjections("pack", rev), next: checkpointProjections{}, required: map[digest.Digest]bool{}}
			tracker.committed = nil
			got, err := reuse.gitRef(ctx, obj)
			require.NoError(t, err)
			warmGit, ok := dagql.UnwrapAs[*frozen[*checkpointGitRef]](got)
			require.True(t, ok)
			warmFile, ok := dagql.UnwrapAs[*frozen[*checkpointFilesystem]](warmGit.State.Pack.value)
			require.True(t, ok)
			require.Equal(t, &checkpointFilesystem{Kind: "File", Name: "history.pack", Bundle: p.bundle}, warmFile.State)
			require.Empty(t, tracker.committed)
			require.Equal(t, p, reuse.next[key])
			require.Equal(t, map[digest.Digest]bool{p.bundle: true, p.layer: true}, reuse.required)
			// Bytes removed after the previous load cannot pass publication.
			require.NoError(t, os.Remove(filepath.Join(checkpointDir, "blobs", p.layer.Encoded())))
			_, err = store.Commit(ctx, "pack", rev, nil, parts)
			require.ErrorIs(t, err, agentcheckpoint.ErrCorrupt)
		}
	}
}

func TestCheckpointFilesystemRejectsWhiteout(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, ".wh.user-data"), []byte("preserve me"), 0o644))
	require.ErrorContains(t, checkCheckpointTree(root), "reserved whiteout name")
}

// A screenshot is a completed filesystem output, not a request to retake it.
// The receiving session has no service at all, let alone the original one.
func TestCheckpointCompletedServiceOutput(t *testing.T) {
	source, dst := testutil.NewStore(t), testutil.NewStore(t)
	ctx, cache, srv := transferCache(t, source, "", "source")
	dctx, _, dsrv := transferCache(t, dst, "", "destination")
	srv.InstallObject(dagql.NewClass(srv, dagql.ClassOpts[*Service]{}))
	svc := attachTransferObject(t, ctx, cache, srv, "source", "browser", &Service{CustomHostname: "browser"})
	bindings := ServiceBindings{{Service: svc, Hostname: "browser"}}
	store, err := agentcheckpoint.Open(filepath.Join(t.TempDir(), "checkpoints"))
	require.NoError(t, err)
	q, err := CurrentQuery(ctx)
	require.NoError(t, err)
	frozenSrv, err := frozenSchema(ctx, q)
	require.NoError(t, err)
	w := CheckpointSnapshotWriter{opening: new(checkpointOpeningCheckout), srv: srv, frozen: frozenSrv, store: store, required: map[digest.Digest]bool{}, seen: map[uint64]snapshotEdge{}, visiting: map[uint64]bool{}}
	r := CheckpointSnapshotReader{srv: dsrv, store: store, seen: map[uint64]dagql.AnyObjectResult{}}
	for _, kind := range []string{"File", "Directory", "storedFile", "storedDirectory"} {
		t.Run(kind, func(t *testing.T) {
			const pixels = "\x89PNG\r\n\x1a\n\x00fixture"
			snap, _ := source.Build(t, nil, "artifacts/shot.png", pixels)
			var obj dagql.AnyObjectResult
			if kind == "File" || kind == "storedFile" {
				f := &File{File: new(LazyAccessor[string, *File]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *File]), Platform: Platform{OS: "linux", Architecture: "amd64"}, Services: bindings}
				f.SetPath("/artifacts/shot.png")
				if kind == "storedFile" {
					f.stored = &storedSnapshot{SnapshotID: snap.SnapshotID()}
					f.Lazy = &FileRestoreLazy{LazyState: NewLazyState()}
				} else {
					f.SetSnapshot(snap)
				}
				obj = attachTransferObject(t, ctx, cache, srv, "source", kind, f)
			} else {
				d := partTestDirectory(snap, "/artifacts")
				d.Services = bindings
				if kind == "storedDirectory" {
					d.Snapshot = new(LazyAccessor[bkcache.ImmutableRef, *Directory])
					d.stored = &storedSnapshot{SnapshotID: snap.SnapshotID()}
					d.Lazy = &DirectoryRestoreLazy{LazyState: NewLazyState()}
				}
				obj = attachTransferObject(t, ctx, cache, srv, "source", kind, d)
			}
			edge, err := w.edge(ctx, obj)
			require.NoError(t, err)
			out, err := r.valueOfType(dctx, edge, obj.Type().Name())
			require.NoError(t, err)
			switch v := out.(type) {
			case dagql.ObjectResult[*File]:
				require.Empty(t, v.Self().Services)
				data, err := v.Self().Contents(dctx, v, nil, nil)
				require.NoError(t, err)
				require.Equal(t, pixels, string(data))
			case dagql.ObjectResult[*Directory]:
				require.Empty(t, v.Self().Services)
				require.NoError(t, v.Self().Mount(dctx, v, func(p string) error {
					data, err := os.ReadFile(filepath.Join(p, "shot.png"))
					require.NoError(t, err)
					require.Equal(t, pixels, string(data))
					return nil
				}))
			default:
				t.Fatalf("unexpected restored value %T", out)
			}
		})
	}
}

func TestCheckpointStandaloneDirectory(t *testing.T) {
	source, dst := testutil.NewStore(t), testutil.NewStore(t)
	actx, a, as := transferCache(t, source, filepath.Join(t.TempDir(), "a.db"), "a")
	bctx, _, bs := transferCache(t, dst, filepath.Join(t.TempDir(), "b.db"), "b")
	base, _ := source.Build(t, nil, "private-sibling", "not selected")
	snap, _ := source.Build(t, base, "selected/file", "durable")
	v := partTestDirectory(snap, "/selected")
	obj := attachTransferObject(t, actx, a, as, "a", "original", v)
	s, err := agentcheckpoint.Open(filepath.Join(t.TempDir(), "checkpoints"))
	require.NoError(t, err)
	q, err := CurrentQuery(actx)
	require.NoError(t, err)
	frozenSrv, err := frozenSchema(actx, q)
	require.NoError(t, err)
	w := CheckpointSnapshotWriter{srv: as, frozen: frozenSrv, store: s, required: map[digest.Digest]bool{}}
	// A present nullable result (for example Check.report) can resolve by
	// handle to an ObjectResult whose inner value is itself a Directory
	// result. Capture its typed Self, not the first wrapper's Unwrap.
	nullable := dagql.NonNull(obj)
	call := &dagql.ResultCall{Kind: dagql.ResultCallKindField, Field: "report", Type: dagql.NewResultCallType(nullable.Type())}
	wrapped, err := a.GetOrInitCall(actx, "a", as, &dagql.CallRequest{ResultCall: call}, func(context.Context) (dagql.AnyResult, error) {
		return dagql.NewResultForCall(nullable, call)
	})
	require.NoError(t, err)
	id, err := wrapped.ID()
	require.NoError(t, err)
	loaded, err := as.Load(actx, id)
	require.NoError(t, err)
	raw, err := w.filesystem(actx, loaded)
	require.NoError(t, err)
	r := CheckpointSnapshotReader{srv: bs, store: s}
	encoded, ok := dagql.UnwrapAs[*frozen[*checkpointFilesystem]](raw)
	require.True(t, ok)
	out, err := r.filesystem(bctx, encoded.State)
	require.NoError(t, err)
	dir := out.(dagql.ObjectResult[*Directory])
	logicalPath, ok := dir.Self().Dir.Peek()
	require.True(t, ok)
	require.Equal(t, "selected", filepath.Base(logicalPath))
	err = dir.Self().Mount(bctx, dir, func(p string) error {
		data, err := os.ReadFile(filepath.Join(p, "file"))
		require.NoError(t, err)
		require.Equal(t, "durable", string(data))
		return nil
	})
	require.NoError(t, err)
}
