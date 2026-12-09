package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"

	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/containerd/v2/pkg/archive"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/contenthash"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/fsdiff"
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

func workspaceImageSelection(dir dagql.ObjectResult[*Directory]) (t workspaceImageTree, err error) {
	d := dir.Self()
	if d == nil || d.Dir == nil || d.Snapshot == nil || len(d.Services) != 0 || d.HasPendingLazyComputation() {
		return t, errors.New("battery: missing, pending or service-bound workspace image directory")
	}
	snap, ok := d.Snapshot.Peek()
	selected, pathOK := d.Dir.Peek()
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

// Matching content, not a reconstructed call ID: a previously restored
// workspace carries an imported base. The checksum includes path names,
// contents, links, owners and modes, not checkout-time timestamps.
func (t workspaceImageTree) checkGitBase(ctx context.Context, git workspaceImageTree) error {
	if t.snap != nil && git.snap != nil && t.snap.SnapshotID() == git.snap.SnapshotID() && t.path == git.path {
		return nil
	}
	a, err := contenthash.Checksum(ctx, t.snap, t.path, contenthash.ChecksumOpts{})
	if err != nil {
		return err
	}
	b, err := contenthash.Checksum(ctx, git.snap, git.path, contenthash.ChecksumOpts{})
	if err != nil {
		return err
	}
	if a != b {
		return errors.New("battery: workspace image base does not match pinned Git tree")
	}
	return nil
}

func (w *BatteryWriter) gitWorkspaceImage(ctx context.Context, pinned, before dagql.ObjectResult[*Directory], overlay *WorkspaceSourceOverlay) (desc oci.Descriptor, err error) {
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
	git, err := workspaceImageSelection(pinned)
	if err != nil {
		return desc, err
	}
	base, err := workspaceImageSelection(before)
	if err != nil {
		return desc, err
	}
	var layers []oci.Descriptor
	err = base.withRoot(ctx, func(root string) error {
		if err := base.checkGitBase(ctx, git); err != nil {
			return err
		}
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
		top, err := workspaceImageSelection(after)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(base.platform, top.platform) {
			return errors.New("battery: differing workspace image platforms")
		}
		return top.withRoot(ctx, func(upper string) error {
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
		err := fsdiff.WalkChanges(ctx, lower, upper, fsdiff.CompareContentOnMetadataMatch, tar.HandleChange)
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
	git, err := workspaceImageSelection(ws.rootfs)
	if err != nil {
		return err
	}
	base, err := workspaceImageSelection(before)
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
