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
	"strings"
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
		return t, errors.New("battery: missing, pending or service-bound workspace image directory")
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
		return t, errors.New("battery: workspace image directory not materialized")
	}
	return workspaceImageTree{snap, selected, d.Platform}, nil
}

func (t workspaceImageTree) withRoot(ctx context.Context, fn func(string) error) error {
	return MountRef(ctx, t.snap, func(root string, _ *mount.Mount) error {
		p, err := batterySelectedPath(root, t.path)
		if err != nil {
			return err
		}
		// A nil snapshot's temporary mount isn't its root metadata.
		if t.snap != nil {
			if err := portableBatteryRoot(p); err != nil {
				return err
			}
		}
		if err := checkBatteryWorkspaceTree(p); err != nil {
			return err
		}
		if err := checkBatteryTree(p); err != nil {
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
					return fmt.Errorf("battery: workspace image base does not match pinned Git tree at %q", p)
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
		return errors.New("battery: invalid workspace image view name")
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

func (w *BatteryWriter) gitWorkspaceImage(ctx context.Context, pinned, before dagql.ObjectResult[*Directory], overlay *WorkspaceSourceOverlay, views *[]workspaceImageView) (desc oci.Descriptor, err error) {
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
			return desc, errors.New("battery: session-bound workspace image operand")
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
			return errors.New("battery: differing workspace image platforms")
		}
		return top.withRoot(ctx, func(upper string) error {
			v, err := top.view(upper)
			if err != nil {
				return err
			}
			*views = append(*views, v)
			d, err := w.workspaceImageLayer(ctx, root, upper)
			if err == nil {
				layers = append(layers, d)
			}
			return err
		})
	})
	if err != nil {
		return desc, err
	}
	return w.writeFilesystemImage(ctx, layers, base.platform)
}

// Write the delta *against its lower*, not a diff applied onto scratch:
// the latter loses tombstones. The native walker compares content when stat
// alone is ambiguous; containerd encodes ordinary OCI tar/whiteout entries.
func (w *BatteryWriter) workspaceImageLayer(ctx context.Context, lower, upper string) (oci.Descriptor, error) {
	r, pipe := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tar := archive.NewChangeWriter(pipe, upper)
		err := fsdiff.WalkChanges(ctx, lower, upper, fsdiff.CompareArchive, tar.HandleChange)
		_ = pipe.CloseWithError(errors.Join(err, tar.Close()))
	}()
	count := &countingReader{r: r}
	d, err := w.store.PutBlob(ctx, count)
	_ = r.CloseWithError(err)
	<-done // keep both mounts alive until no writer can use them
	if err != nil {
		return oci.Descriptor{}, err
	}
	w.required[d] = true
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

func (r *BatteryReader) restoreGitWorkspaceImage(ctx context.Context, ws *Workspace, p *batteryWorkspace) error {
	load := func(prefix int) (out dagql.ObjectResult[*Directory], err error) {
		snap, platform, err := r.readFilesystemImage(ctx, *p.Image, prefix)
		if err != nil {
			return out, err
		}
		d := &Directory{Platform: platform, Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
		d.SetPath("/")
		d.SetSnapshot(snap)
		tree := workspaceImageTree{snap, "/", platform}
		if err := tree.withRoot(ctx, func(string) error { return nil }); err != nil {
			return out, errors.Join(err, d.OnRelease(context.WithoutCancel(ctx)))
		}
		if len(p.Views) > 0 {
			i := 0
			if prefix == -1 {
				i = len(p.Views) - 1
			}
			view, selected, err := p.Views[i].apply(ctx, snap)
			if err != nil {
				return out, errors.Join(err, d.OnRelease(context.WithoutCancel(ctx)))
			}
			if err := snap.Release(context.WithoutCancel(ctx)); err != nil {
				return out, errors.Join(err, view.Release(context.WithoutCancel(ctx)))
			}
			d.SetPath(selected)
			d.SetSnapshot(view)
		}
		out, err = batteryAttach(ctx, r.srv, d)
		if err != nil {
			return out, errors.Join(err, d.OnRelease(context.WithoutCancel(ctx)))
		}
		return out, nil
	}
	before, err := load(1)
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
		after, err := load(-1)
		if err != nil {
			return err
		}
		ch, err := NewChangeset(ctx, before, after)
		if err != nil {
			return err
		}
		res, err := batteryAttach(ctx, r.srv, ch)
		if err != nil {
			return fmt.Errorf("restore workspace overlay: %w", err)
		}
		ws.source = NewWorkspaceSourceOverlay(ws.source, nil, nil, res)
	}
	return nil
}
