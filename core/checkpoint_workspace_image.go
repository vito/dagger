package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/containerd/v2/pkg/archive"
	continuityfs "github.com/containerd/continuity/fs"
	"github.com/dagger/dagger/dagql"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/fsdiff"
	fscopy "github.com/dagger/dagger/internal/fsutil/copy"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

func pinnedWorkspaceTree(ctx context.Context, srv *dagql.Server, ref dagql.ObjectResult[*GitRef]) (dir dagql.ObjectResult[*Directory], err error) {
	err = srv.Select(ctx, ref, &dir, dagql.Selector{Field: "tree", Args: []dagql.NamedInput{{Name: "discardGitDir", Value: dagql.Boolean(true)}}})
	return dir, err
}

// A snapshot ID alone would authorize its whole root (and potentially old
// versions in its parent chain). Only mount immutable, materialized values,
// then walk the selected directory, without following links to siblings.
type workspaceImageTree struct {
	snap     bkcache.ImmutableRef
	path     string
	platform Platform
}

func workspaceImageSelection(ctx context.Context, dir dagql.ObjectResult[*Directory]) (t workspaceImageTree, err error) {
	d := dir.Self()
	if d == nil || d.Dir == nil || d.Snapshot == nil || len(d.Services) != 0 || d.HasPendingLazyComputation() {
		return t, errors.New("checkpoint: missing, pending or service-bound workspace image directory")
	}
	snap, ok := d.Snapshot.Peek()
	selected, pathOK := d.Dir.Peek()
	if !ok && pathOK && selected != "" {
		// Only this exact lazy operation reopens a local snapshot ID. Never
		// evaluate a producer (including when its output is missing).
		d.outputMu.RLock()
		restore, _ := d.Lazy.(*DirectoryRestoreLazy)
		stored := d.stored != nil && d.stored.SnapshotID != ""
		d.outputMu.RUnlock()
		if restore != nil && stored {
			if err := restore.Evaluate(ctx, d); err != nil {
				return t, err
			}
			snap, ok = d.Snapshot.Peek()
		}
	}
	if !ok || !pathOK || selected == "" {
		return t, errors.New("checkpoint: workspace image directory not materialized")
	}
	return workspaceImageTree{snap, selected, d.Platform}, nil
}

func (t workspaceImageTree) withRoot(ctx context.Context, fn func(string) error) error {
	return MountRef(ctx, t.snap, func(root string, _ *mount.Mount) error {
		p, err := checkpointSelectedPath(root, t.path)
		if err != nil {
			return err
		}
		// A nil snapshot's temporary mount isn't its root metadata.
		if t.snap != nil {
			if err := portableCheckpointRoot(p); err != nil {
				return err
			}
		}
		if err := checkCheckpointWorkspaceTree(p); err != nil {
			return err
		}
		if err := checkCheckpointTree(p); err != nil {
			return err
		}
		return fn(p)
	}, mountRefAsReadOnly)
}

// A reopened Git pack has a local checkout, even if the saved tree was
// remote. Compare the two selected trees without following links; allow only
// the known 0022/0000 checkout umask difference, never replace image modes.
func (t workspaceImageTree) checkGitBase(ctx context.Context, git workspaceImageTree) error {
	if t.snap != nil && git.snap != nil && t.snap.SnapshotID() == git.snap.SnapshotID() && t.path == git.path {
		return nil
	}
	return t.withRoot(ctx, func(root string) error {
		return git.withRoot(ctx, func(pinned string) error {
			return fsdiff.WalkChanges(ctx, pinned, root, fsdiff.CompareGitTree, func(k continuityfs.ChangeKind, p string, _ os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				if k != continuityfs.ChangeKindUnmodified {
					return fmt.Errorf("checkpoint: workspace image base does not match pinned Git tree at %q", p)
				}
				return nil
			})
		})
	})
}

// The selected directory's name and mtime belong to the live Directory view.
// OCI appliers ignore headers for their own mount root.
type workspaceImageView struct {
	Name  string    `json:"name"`
	Mtime time.Time `json:"mtime"`
}

func (v workspaceImageView) validate() error {
	if v.Name == "/" || v.Name == "." {
		return nil
	}
	if !fs.ValidPath(v.Name) || strings.ContainsAny(v.Name, "/\\\x00") || strings.HasPrefix(v.Name, ".wh.") || strings.EqualFold(v.Name, ".git") {
		return errors.New("checkpoint: invalid workspace image view name")
	}
	return nil
}

func (t workspaceImageTree) view(root string) (workspaceImageView, error) {
	v := workspaceImageView{Name: path.Base(t.path), Mtime: time.Unix(0, 0).UTC()}
	if err := v.validate(); err != nil {
		return v, err
	}
	if t.snap != nil {
		st, err := os.Stat(root)
		if err != nil {
			return v, err
		}
		v.Mtime = st.ModTime().UTC()
	}
	return v, nil
}

func (w *CheckpointSnapshotWriter) gitWorkspaceImage(ctx context.Context, pinned, before dagql.ObjectResult[*Directory], overlay *WorkspaceSourceOverlay, views *[]workspaceImageView) (desc oci.Descriptor, err error) {
	var after dagql.ObjectResult[*Directory]
	if overlay != nil {
		before, after = overlay.Changes.Self().Before, overlay.Changes.Self().After
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return desc, err
	}
	operands := []dagql.AnyResult{before}
	if overlay != nil {
		operands = append(operands, overlay.Changes, after)
	}
	for _, operand := range operands {
		// These rows used to go through w.edge. An image cannot reconstruct
		// their session-bound resources, not even an approved peer handle.
		reqs, err := cache.RequiredSessionResources(ctx, operand)
		if err != nil {
			return desc, err
		}
		if len(reqs) != 0 {
			return desc, errors.New("checkpoint: session-bound workspace image operand")
		}
	}
	// The only recipe we may force is the checkout of the GitRef already
	// authorized and packed by w.edge. Never execute a pending overlay.
	if err := cache.Evaluate(ctx, pinned); err != nil {
		return desc, err
	}
	git, err := workspaceImageSelection(ctx, pinned)
	if err != nil {
		return desc, err
	}
	base, err := workspaceImageSelection(ctx, before)
	if err != nil {
		return desc, err
	}
	var layers []oci.Descriptor
	err = base.withRoot(ctx, func(root string) error {
		if err := base.checkGitBase(ctx, git); err != nil {
			return err
		}
		v, err := base.view(root)
		if err != nil {
			return err
		}
		*views = []workspaceImageView{v}
		b, hit := w.cachedWorkspaceBase(before)
		if !hit {
			b, err = w.workspaceImageLayer(ctx, "", root)
			if err != nil {
				return err
			}
			w.rememberWorkspaceBase(before, b)
		}
		w.required[b.Digest] = true
		layers = append(layers, b)
		if overlay == nil {
			return nil
		}
		top, err := workspaceImageSelection(ctx, after)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(base.platform, top.platform) {
			return errors.New("checkpoint: differing workspace image platforms")
		}
		return top.withRoot(ctx, func(upper string) error {
			v, err := top.view(upper)
			if err != nil {
				return err
			}
			*views = append(*views, v)
			key := projectionKey(before, "workspace-image:"+w.agentHandle)
			key.variant = projectionKey(after, "").result
			pinnedID := projectionKey(pinned, "").result
			memoize := w.agentHandle != "" && key.result != 0 && key.variant != 0 && pinnedID != 0 && top.snap != nil
			if memoize {
				candidates := w.previous.workspaceCandidates(key, pinnedID, top.path, b)
				inherited, err := w.extendWorkspaceImage(ctx, candidates, top, root, upper)
				if err != nil {
					return err
				}
				if inherited != nil {
					layers = inherited
				}
			}
			if len(layers) == 1 { // no proven reusable dirty image
				d, err := w.workspaceImageLayer(ctx, root, upper)
				if err != nil {
					return err
				}
				layers = append(layers, d)
			}
			if memoize {
				w.next.record(key, checkpointProjection{workspace: &workspaceImageProjection{
					pinned: pinnedID, snapshot: top.snap.SnapshotID(), selected: top.path, layers: layers,
				}})
			}
			return nil
		})
	})
	if err != nil {
		return desc, err
	}
	return w.writeFilesystemImage(ctx, layers, base.platform)
}

// Only mount the previous selection if the current immutable snapshot proves
// it owns that ancestor. Do not use producer recipes or walk snapshot diffs:
// their roots can contain unrelated siblings and hidden file versions.
func (w *CheckpointSnapshotWriter) extendWorkspaceImage(ctx context.Context, candidates map[string]*workspaceImageProjection, top workspaceImageTree, base, upper string) (layers []oci.Descriptor, rerr error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	id := top.snap.SnapshotID()
	if prev := candidates[id]; prev != nil {
		return prev.layers, nil // includes no-op saves at the depth limit
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	manager := q.SnapshotManager()
	for range 64 { // a long or unknown lineage is simply a cache miss
		id, err = manager.SnapshotParent(ctx, id)
		if err != nil || id == "" {
			return nil, ctx.Err()
		}
		if candidates[id] != nil {
			break
		}
	}
	prev := candidates[id]
	if prev == nil {
		return nil, nil
	}
	ancestor, err := manager.GetBySnapshotID(ctx, id)
	if err != nil {
		return nil, ctx.Err()
	}
	defer func() { rerr = errors.Join(rerr, ancestor.Release(context.WithoutCancel(ctx))) }()
	previous := workspaceImageTree{ancestor, prev.selected, top.platform}
	var writing bool
	err = previous.withRoot(ctx, func(lower string) error {
		changes, safe := independentWorkspaceEdit(ctx, base, lower, upper, len(prev.layers) < maxWorkspaceImageLayers)
		if !safe {
			return ctx.Err()
		}
		layers = prev.layers
		if len(changes) > 0 {
			writing = true
			d, err := w.putWorkspaceImageLayer(ctx, upper, func(emit continuityfs.ChangeFunc) error {
				for _, c := range changes {
					if err := emit(c.kind, c.path, c.info, nil); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			layers = append(slices.Clip(layers), d)
			// Validate the actual tar names, including the cumulative first
			// delta's tombstones. A legal edit can still require compaction.
			var profile workspaceAppendProfile
			for i, layer := range layers[1:] {
				err := profile.checkLayer(ctx, w.store, layer, i+1)
				if err == errWorkspaceAppendProfile {
					layers = nil
					return ctx.Err()
				}
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil && !writing {
		return nil, ctx.Err() // weak candidate unavailable; mandatory current roots checked separately
	}
	return layers, err
}

type workspaceEditEntry struct {
	kind continuityfs.ChangeKind
	path string
	info os.FileInfo
}

// An OCI whiteout (or replacement) hides bytes at mount time but keeps them
// in the receipt. Only append changes that never hide previously uncommitted
// data: additions and same-type edits to entries still identical to HEAD.
// In particular, no removes or type flips, even of a directory whose children
// the diff walker would suppress. CompareArchive treats hardlinks as edits.
// Bound the temporary overlap check; oversized edits use the cumulative diff.
func independentWorkspaceEdit(ctx context.Context, base, lower, upper string, canAppend bool) (changes []workspaceEditEntry, safe bool) {
	// CompareArchive visits every path linked in either tree. A bijection of
	// the visited inode groups proves exactly the same aliases within the
	// selection; no need to inspect where else a file might be linked.
	type inode struct{ dev, ino uint64 }
	forward, reverse := map[inode]inode{}, map[inode]inode{}
	compact := errors.New("use cumulative workspace delta")
	err := fsdiff.WalkChanges(ctx, lower, upper, fsdiff.CompareArchive, func(k continuityfs.ChangeKind, p string, f os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if k != continuityfs.ChangeKindAdd && k != continuityfs.ChangeKindModify {
			return compact
		}
		st, ok := f.Sys().(*syscall.Stat_t)
		if !ok {
			return compact
		}
		linked := !f.IsDir() && st.Nlink > 1
		if k == continuityfs.ChangeKindAdd {
			if linked { // possibly a new alias of an old group
				return compact
			}
		} else {
			prior := filepath.Join(lower, p)
			old, err := os.Lstat(prior)
			if err != nil || old.Mode().Type() != f.Mode().Type() {
				return compact
			}
			oldStat, ok := old.Sys().(*syscall.Stat_t)
			if !ok {
				return compact
			}
			if linked || (!old.IsDir() && oldStat.Nlink > 1) {
				a, b := inode{uint64(oldStat.Dev), oldStat.Ino}, inode{uint64(st.Dev), st.Ino}
				if dest, ok := forward[a]; ok {
					if dest != b {
						return compact // split
					}
					return nil // both inodes' contents already compared through another alias
				}
				if src, ok := reverse[b]; ok && src != a {
					return compact // join
				}
				if len(forward) >= 256 {
					return compact
				}
				forward[a], reverse[b] = b, a
				same, err := fsdiff.SameArchiveEntry(old, f, prior, filepath.Join(upper, p))
				if err != nil || !same {
					return compact
				}
				return nil // archive rewrite is unnecessary for this unchanged group
			}
			// Check only this replaced entry against HEAD. Its ancestors in
			// the *base* may differ; never follow a symlink to a sibling.
			parent, err := checkpointSelectedPath(base, filepath.Dir(p))
			if err != nil {
				return compact
			}
			original := filepath.Join(parent, filepath.Base(p))
			orig, err := os.Lstat(original)
			if err != nil || orig.Mode().Type() != old.Mode().Type() {
				return compact
			}
			same, err := fsdiff.SameArchiveEntry(orig, old, original, prior)
			if err != nil || !same {
				return compact
			}
		}
		if !canAppend || len(changes) >= 256 {
			return compact
		}
		changes = append(changes, workspaceEditEntry{k, p, f})
		return nil
	})
	return changes, err == nil
}

// Write the delta *against its lower*, not a diff applied onto scratch:
// the latter loses tombstones. The native walker compares content when stat
// alone is ambiguous; containerd encodes ordinary OCI tar/whiteout entries.
func (w *CheckpointSnapshotWriter) workspaceImageLayer(ctx context.Context, lower, upper string) (oci.Descriptor, error) {
	return w.putWorkspaceImageLayer(ctx, upper, func(emit continuityfs.ChangeFunc) error {
		return fsdiff.WalkChanges(ctx, lower, upper, fsdiff.CompareArchive, emit)
	})
}

func (w *CheckpointSnapshotWriter) putWorkspaceImageLayer(ctx context.Context, upper string, walk func(continuityfs.ChangeFunc) error) (oci.Descriptor, error) {
	r, pipe := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tar := archive.NewChangeWriter(pipe, upper)
		err := walk(tar.HandleChange)
		_ = pipe.CloseWithError(errors.Join(err, tar.Close()))
	}()
	count := &countingReader{r: r}
	d, err := w.store.PutBlob(ctx, count)
	_ = r.CloseWithError(err)
	<-done // keep both mounts alive until no writer can use them
	if err != nil {
		return oci.Descriptor{}, err
	}
	// Only writeFilesystemImage pins the chosen chain; this candidate may
	// still be discarded in favor of a cumulative delta.
	return oci.Descriptor{MediaType: oci.MediaTypeImageLayer, Digest: d, Size: count.n}, nil
}

// Restore a Directory view without exposing anything beside its selection.
// Root views only need a metadata-only copy-on-write child. A named selection
// needs its basename back; copy its authorized bytes into an otherwise empty
// snapshot, not into a directory beside its own contents.
func (v workspaceImageView) apply(ctx context.Context, snap bkcache.ImmutableRef) (_ bkcache.ImmutableRef, selected string, rerr error) {
	if err := v.validate(); err != nil {
		return nil, "", err
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, "", err
	}
	rootView := v.Name == "." || v.Name == "/"
	parent := snap
	if !rootView {
		parent = nil
	}
	mut, err := q.SnapshotManager().New(ctx, parent)
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if mut != nil {
			rerr = errors.Join(rerr, mut.Release(context.WithoutCancel(ctx)))
		}
	}()
	err = MountRef(ctx, mut, func(dst string, _ *mount.Mount) error {
		p := dst
		if !rootView {
			p = filepath.Join(dst, v.Name)
			if err := os.Mkdir(p, 0755); err != nil {
				return err
			}
			if err := MountRef(ctx, snap, func(src string, _ *mount.Mount) error {
				return fscopy.Copy(ctx, src, "/", dst, "/"+v.Name, fscopy.WithCopyInfo(fscopy.CopyInfo{CopyDirContents: true}))
			}, mountRefAsReadOnly); err != nil {
				return err
			}
		}
		return os.Chtimes(p, v.Mtime, v.Mtime)
	})
	if err != nil {
		return nil, "", err
	}
	out, err := mut.Commit(ctx)
	if err != nil {
		return nil, "", err
	}
	mut = nil
	if rootView {
		return out, v.Name, nil
	}
	return out, "/" + v.Name, nil
}

func (r *CheckpointSnapshotReader) loadWorkspaceImageTree(ctx context.Context, img *checkedFilesystemImage, views []workspaceImageView, full bool) (out dagql.ObjectResult[*Directory], err error) {
	snap, err := img.importRoot(ctx, full)
	if err != nil {
		return out, err
	}
	d := &Directory{Platform: img.platform, Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	d.SetPath("/")
	d.SetSnapshot(snap)
	tree := workspaceImageTree{snap, "/", img.platform}
	if err := tree.withRoot(ctx, func(string) error { return nil }); err != nil {
		return out, errors.Join(err, d.OnRelease(context.WithoutCancel(ctx)))
	}
	if len(views) > 0 {
		i := 0
		if full {
			i = len(views) - 1
		}
		view, selected, err := views[i].apply(ctx, snap)
		if err != nil {
			return out, errors.Join(err, d.OnRelease(context.WithoutCancel(ctx)))
		}
		if err := snap.Release(context.WithoutCancel(ctx)); err != nil {
			return out, errors.Join(err, view.Release(context.WithoutCancel(ctx)))
		}
		d.SetPath(selected)
		d.SetSnapshot(view)
	}
	out, err = checkpointAttach(ctx, r.srv, d)
	if err != nil {
		return out, errors.Join(err, d.OnRelease(context.WithoutCancel(ctx)))
	}
	return out, nil
}

func (r *CheckpointSnapshotReader) restoreGitWorkspaceImage(ctx context.Context, ws *Workspace, p *checkpointWorkspace) error {
	img, err := r.readFilesystemImage(ctx, *p.Image, p.Overlay)
	if err != nil {
		return err
	}
	before, err := r.loadWorkspaceImageTree(ctx, img, p.Views, false)
	if err != nil {
		return err
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return err
	}
	if err := cache.Evaluate(ctx, ws.rootfs); err != nil {
		return err
	}
	git, err := workspaceImageSelection(ctx, ws.rootfs)
	if err != nil {
		return err
	}
	base, err := workspaceImageSelection(ctx, before)
	if err != nil {
		return err
	}
	if err := base.checkGitBase(ctx, git); err != nil {
		return err
	}
	ws.rootfs = before
	if p.Overlay {
		after, err := r.loadWorkspaceImageTree(ctx, img, p.Views, true)
		if err != nil {
			return err
		}
		ch, err := NewChangeset(ctx, before, after)
		if err != nil {
			return err
		}
		res, err := checkpointAttach(ctx, r.srv, ch)
		if err != nil {
			return fmt.Errorf("restore workspace overlay: %w", err)
		}
		ws.source = NewWorkspaceSourceOverlay(ws.source, nil, nil, res)
	}
	return nil
}
