package core

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"

	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/containerd/v2/pkg/archive"
	continuityfs "github.com/containerd/continuity/fs"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/fsdiff"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// One cumulative diff, never a snapshot chain. Opening supplies the lower
// tree and all Git and module configuration; only this layer is in the CAS.
type openingCheckoutDelta struct {
	Layer  oci.Descriptor `json:"layer"`
	Mtime  time.Time      `json:"mtime"`
	Result string         `json:"result"`
}

// discardGitDir checkouts can retain submodule .git pointer files. Those
// belong to the independently matched lower tree, never to a delta. Seal
// the entire submodule (including deletion/replacement of an ancestor).
type checkoutSubmodules map[string]bool

func checkoutMarkers(root string) (checkoutSubmodules, error) {
	paths := checkoutSubmodules{}
	err := checkWorkspaceGitMetadata(root, func(marker string) bool {
		p, err := filepath.Rel(root, filepath.Dir(marker))
		if err != nil || p == "." {
			return false
		}
		paths[p] = true
		return true
	})
	return paths, err
}

func (mods checkoutSubmodules) check(p string, dir bool) error {
	for m := range mods {
		if p == m || strings.HasPrefix(p, m+"/") || !dir && strings.HasPrefix(m, p+"/") {
			return fmt.Errorf("checkpoint does not support edits to submodule %q (path %q)", m, p)
		}
	}
	return nil
}

// A delta may introduce directories, but must never resolve a member
// through a symlink in the base. Enforce the same restriction when saving
// and opening so an unsupported edit cannot yield an unusable receipt.
func (mods checkoutSubmodules) destination(root string) func(string, bool) error {
	return func(p string, dir bool) error {
		if err := mods.check(p, dir); err != nil {
			return err
		}
		_, err := checkpointSelectedPath(root, p)
		// Every parent already had an explicit directory header; ENOTDIR
		// means an earlier header replaces a lower regular file.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return err
	}
}

// Compare aliases within each selection, not the snapshotter's global
// st_nlink. A single path can be linked to a backing inode outside the
// checkout. Only a second name inside the checkout forms a project alias.
func checkoutAliases(root string) (map[string]string, error) {
	first := map[[2]uint64]string{}
	aliases := map[string]string{}
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(e.Name(), ".wh.") {
			return errors.New("reserved whiteout name in opening checkout")
		}
		x, err := listXattrs(p)
		if err != nil {
			return err
		}
		if len(x) != 0 {
			return errors.New("unsupported xattrs in opening checkout")
		}
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !e.Type().IsRegular() {
			return errors.New("unsupported special file in opening checkout")
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		s := info.Sys().(*syscall.Stat_t)
		if s.Nlink > 1 {
			name, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			key := [2]uint64{uint64(s.Dev), s.Ino}
			if prev, ok := first[key]; ok {
				aliases[name] = prev
			} else {
				first[key] = name
			}
		}
		return nil
	})
	return aliases, err
}

func openingTree(ctx context.Context, dir dagql.ObjectResult[*Directory]) (workspaceImageTree, error) {
	t, err := workspaceImageSelection(ctx, dir)
	if err == nil && (t.snap == nil || t.path != "/" && t.path != ".") {
		err = errors.New("opening checkout edits require materialized root views")
	}
	return t, err
}

func (w *CheckpointSnapshotWriter) openingDelta(ctx context.Context, changes dagql.ObjectResult[*Changeset]) (*openingCheckoutDelta, error) {
	ch := changes.Self()
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, err
	}
	for _, operand := range []dagql.AnyResult{changes, ch.Before, ch.After} {
		reqs, err := cache.RequiredSessionResources(ctx, operand)
		if err != nil {
			return nil, err
		}
		if len(reqs) != 0 {
			return nil, errors.New("session-bound opening checkout edit")
		}
	}
	base, err := openingTree(ctx, ch.Before)
	if err != nil {
		return nil, err
	}
	top, err := openingTree(ctx, ch.After)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(base.platform, top.platform) || base.path != top.path {
		return nil, errors.New("opening checkout edit changes directory view")
	}
	delta := new(openingCheckoutDelta)
	err = MountRef(ctx, base.snap, func(lower string, _ *mount.Mount) error {
		mods, err := checkoutMarkers(lower)
		if err != nil {
			return err
		}
		return MountRef(ctx, top.snap, func(upper string, _ *mount.Mount) error {
			topMods, err := checkoutMarkers(upper)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(topMods, mods) {
				return errors.New("checkpoint does not support adding or removing submodule markers")
			}
			lowerLinks, err := checkoutAliases(lower)
			if err != nil {
				return err
			}
			upperLinks, err := checkoutAliases(upper)
			if err != nil {
				return err
			}
			if !maps.Equal(lowerLinks, upperLinks) {
				return errors.New("opening checkout edit changes project hardlinks")
			}
			if err := portableCheckpointRoot(lower); err != nil {
				return err
			}
			if err := portableCheckpointRoot(upper); err != nil {
				return err
			}
			st, err := os.Stat(upper)
			if err != nil {
				return err
			}
			delta.Mtime = st.ModTime().UTC()
			delta.Layer, err = w.putWorkspaceImageLayer(ctx, upper, func(emit continuityfs.ChangeFunc) error {
				return fsdiff.WalkChanges(ctx, lower, upper, fsdiff.CompareCheckoutContent, func(k continuityfs.ChangeKind, p string, info os.FileInfo, err error) error {
					if err != nil {
						return err
					}
					if k == continuityfs.ChangeKindUnmodified {
						return nil // shared backing inodes aren't changed project files
					}
					if err := mods.check(strings.TrimPrefix(p, "/"), info != nil && info.IsDir() && k != continuityfs.ChangeKindDelete); err != nil {
						return err
					}
					return emit(k, p, info, nil)
				})
			})
			if err != nil {
				return err
			}
			return delta.verify(ctx, w.store, mods.destination(lower))
		}, mountRefAsReadOnly)
	}, mountRefAsReadOnly)
	if err != nil {
		return nil, err
	}
	delta.Result, err = ch.After.Self().Digest(ctx, ch.After)
	if err != nil {
		return nil, err
	}
	w.required[delta.Layer.Digest] = true
	return delta, nil
}

// Parents must have real directory headers, in order. No link, device or
// opaque whiteout can redirect a member into checkout metadata. On restore,
// also check each destination against the independently validated lower.
func (d *openingCheckoutDelta) verify(ctx context.Context, blobs agentcheckpoint.BlobReader, check func(string, bool) error) error {
	var profile workspaceAppendProfile
	var invalid error
	err := walkFilesystemTar(ctx, blobs, d.Layer, func(h *tar.Header) {
		if invalid != nil {
			return
		}
		dir := h.Typeflag == tar.TypeDir
		if !dir && h.Typeflag != tar.TypeReg || h.Mode & ^int64(0777) != 0 || !profile.add(1, h) {
			invalid = fmt.Errorf("unsupported opening checkout delta member %q", h.Name)
			return
		}
		p := strings.TrimSuffix(h.Name, "/")
		if target, ok := strings.CutPrefix(path.Base(p), ".wh."); ok {
			p = path.Join(path.Dir(p), target)
		}
		if workspaceTarGitPath(p) {
			invalid = errors.New("raw Git metadata in opening checkout delta")
			return
		}
		if check != nil {
			invalid = check(p, dir)
		}
	})
	return errors.Join(err, invalid)
}

func (r *CheckpointSnapshotReader) restoreOpeningDelta(ctx context.Context, ws *Workspace, d *openingCheckoutDelta) (rerr error) {
	before := ws.rootfs
	t, err := openingTree(ctx, before)
	if err != nil {
		return err
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return err
	}
	mut, err := q.SnapshotManager().New(ctx, t.snap)
	if err != nil {
		return err
	}
	defer func() {
		if mut != nil {
			rerr = errors.Join(rerr, mut.Release(context.WithoutCancel(ctx)))
		}
	}()
	err = MountRef(ctx, mut, func(root string, _ *mount.Mount) error {
		mods, err := checkoutMarkers(root)
		if err != nil {
			return err
		}
		if err := d.verify(ctx, r.store, mods.destination(root)); err != nil {
			return err
		}
		f, err := r.store.OpenBlob(ctx, d.Layer.Digest)
		if err != nil {
			return err
		}
		_, err = archive.Apply(ctx, root, f)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
		if _, err := checkoutMarkers(root); err != nil {
			return err
		}
		return os.Chtimes(root, d.Mtime, d.Mtime)
	})
	if err != nil {
		return err
	}
	snap, err := mut.Commit(ctx)
	if err != nil {
		return err
	}
	mut = nil
	dir := &Directory{Platform: t.platform, Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	dir.SetPath(t.path)
	dir.SetSnapshot(snap)
	after, err := checkpointAttach(ctx, r.srv, dir)
	if err != nil {
		return errors.Join(err, dir.OnRelease(context.WithoutCancel(ctx)))
	}
	got, err := dir.Digest(ctx, after)
	if err != nil {
		return err
	}
	if got != d.Result {
		return errors.New("restored opening checkout delta content mismatch")
	}
	ch, err := NewChangeset(ctx, before, after)
	if err != nil {
		return err
	}
	res, err := checkpointAttach(ctx, r.srv, ch)
	if err != nil {
		return err
	}
	ws.source = NewWorkspaceSourceOverlay(ws.source, nil, nil, res)
	return nil
}
