package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/mount"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/config"
	"github.com/dagger/dagger/internal/buildkit/util/compression"
	fscopy "github.com/dagger/dagger/internal/fsutil/copy"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// Export only the selected files as a parentless layer. Exporting the source
// chain directly would also archive previous versions and sibling paths.
type batteryFilesystem struct {
	Name     string                `json:"name"`
	Platform Platform              `json:"platform"`
	Layers   []bkcache.ExportLayer `json:"layers"`
}

func (w *BatteryWriter) filesystem(ctx context.Context, src dagql.AnyObjectResult) (json.RawMessage, error) {
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, err
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	var ref bkcache.ImmutableRef
	var selected string
	var spec batteryFilesystem
	switch d := src.(type) {
	case dagql.ObjectResult[*Directory]:
		v := d.Self()
		if len(v.Services) > 0 {
			return nil, fmt.Errorf("battery: service-bound Directory")
		}
		if v.HasPendingLazyComputation() {
			return nil, fmt.Errorf("battery: Directory not materialized (%T); sync before save", v.Lazy)
		}
		if v.Snapshot == nil || v.Dir == nil {
			return nil, fmt.Errorf("battery: incomplete directory")
		}
		var ok bool
		ref, ok = v.Snapshot.Peek()
		if !ok {
			return nil, fmt.Errorf("battery: missing directory snapshot")
		}
		selected, ok = v.Dir.Peek()
		if !ok {
			return nil, fmt.Errorf("battery: missing directory path")
		}
		if ref != nil {
			if err := v.Mount(ctx, d, func(root string) error {
				return filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if e.Type()&os.ModeSymlink != 0 {
						target, err := os.Readlink(p)
						if err != nil {
							return err
						}
						rel, err := filepath.Rel(root, filepath.Clean(filepath.Join(filepath.Dir(p), target)))
						if err != nil || filepath.IsAbs(target) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
							return fmt.Errorf("battery: nonportable symlink in directory")
						}
					} else if !e.IsDir() && !e.Type().IsRegular() {
						return fmt.Errorf("battery: unsupported special file in directory")
					}
					return nil
				})
			}); err != nil {
				return nil, err
			}
		}
		spec.Platform = v.Platform
		spec.Name = path.Base(selected)
		if spec.Name == ".." {
			return nil, fmt.Errorf("battery: invalid directory basename")
		}
	case dagql.ObjectResult[*File]:
		v := d.Self()
		if len(v.Services) > 0 {
			return nil, fmt.Errorf("battery: service-bound File")
		}
		if v.HasPendingLazyComputation() {
			return nil, fmt.Errorf("battery: File not materialized (%T); sync before save", v.Lazy)
		}
		if v.Snapshot == nil || v.File == nil {
			return nil, fmt.Errorf("battery: incomplete file")
		}
		var ok bool
		ref, ok = v.Snapshot.Peek()
		if !ok || ref == nil {
			return nil, fmt.Errorf("battery: missing file snapshot")
		}
		selected, ok = v.File.Peek()
		if !ok {
			return nil, fmt.Errorf("battery: missing file path")
		}
		spec.Platform = v.Platform
		spec.Name = path.Base(selected)
		if spec.Name == "/" || spec.Name == "." || spec.Name == ".." {
			return nil, fmt.Errorf("battery: invalid filename")
		}
	default:
		return nil, fmt.Errorf("battery: expected filesystem value")
	}
	// The new root has no parents, and its only child is the selected entry.
	tmp, err := q.SnapshotManager().New(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tmp.Release(context.WithoutCancel(ctx))
	err = MountRef(ctx, tmp, func(dst string, _ *mount.Mount) error {
		if ref == nil {
			if spec.Name == "/" || spec.Name == "." {
				return nil
			}
			return os.Mkdir(path.Join(dst, spec.Name), 0755)
		}
		return MountRef(ctx, ref, func(root string, _ *mount.Mount) error {
			return fscopy.Copy(ctx, root, selected, dst, "/"+spec.Name, fscopy.WithCopyInfo(fscopy.CopyInfo{FollowLinks: true, CopyDirContents: spec.Name == "/" || spec.Name == "."}))
		}, mountRefAsReadOnly)
	})
	if err != nil {
		return nil, err
	}
	snap, err := tmp.Commit(ctx)
	if err != nil {
		return nil, err
	}
	d := &Directory{Platform: spec.Platform, Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	d.SetPath("/")
	d.SetSnapshot(snap)
	root, err := batteryAttach(ctx, w.srv, d)
	if err != nil {
		return nil, err
	}
	// The selected part of the ValueBundle carries the layer metadata; the
	// native cache record and its sender number do not enter the manifest.
	err = cache.WithExportedValues(ctx, dagql.ValueSelection{EveryRoot: true, Roots: []dagql.AnyResult{root}, Outputs: []dagql.SelectedValueOutput{{Result: root, Address: dagql.PersistedPartAddress{Part: "snapshot"}}}}, config.RefConfig{Compression: compression.New(compression.Uncompressed)}, func(ctx context.Context, ex *dagql.ExportedValues) error {
		if ex.Chains == nil || len(ex.Chains.Entries) != 1 {
			return fmt.Errorf("battery: incomplete filesystem output")
		}
		ch := ex.Chains.Entries[0]
		if len(ch.Layers) > 1 || (len(ch.Layers) == 0 && (spec.Name != "/" && spec.Name != ".")) {
			return fmt.Errorf("battery: expected one parentless snapshot layer, got %d", len(ch.Layers))
		}
		for _, layer := range ch.Layers {
			ra, err := ch.Provider.ReaderAt(ctx, layer.Descriptor)
			if err != nil {
				return err
			}
			got, err := w.store.PutBlob(ctx, io.NewSectionReader(ra, 0, ra.Size()))
			err = errors.Join(err, ra.Close())
			if err != nil {
				return err
			}
			if got != layer.Descriptor.Digest {
				return fmt.Errorf("battery: selected part digest mismatch")
			}
			w.required[got] = true
			layer.Description = ""
			layer.Descriptor.URLs = nil
			layer.Descriptor.Data = nil
			spec.Layers = append(spec.Layers, layer)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(spec)
}

// Adapt the checkpoint store's verified reader to the ImportChain interface.
// In particular there is no fallback to a URL, image pull or producer recipe.
type batteryProvider struct {
	store *agentcheckpoint.Store
	sizes map[digest.Digest]int64
}

func (p batteryProvider) Info(ctx context.Context, d digest.Digest) (content.Info, error) {
	n, ok := p.sizes[d]
	if !ok {
		return content.Info{}, fmt.Errorf("unknown battery layer")
	}
	return content.Info{Digest: d, Size: n}, nil
}

type batteryReadAt struct {
	io.ReaderAt
	io.Closer
	size int64
}

func (r *batteryReadAt) Size() int64 { return r.size }
func (p batteryProvider) ReaderAt(ctx context.Context, d oci.Descriptor) (content.ReaderAt, error) {
	n, ok := p.sizes[d.Digest]
	if !ok || n != d.Size {
		return nil, fmt.Errorf("unknown battery layer")
	}
	f, err := p.store.OpenBlob(ctx, d.Digest)
	if err != nil {
		return nil, err
	}
	a, ok := f.(io.ReaderAt)
	if !ok {
		f.Close()
		return nil, fmt.Errorf("battery store reader is not seekable")
	}
	return &batteryReadAt{a, f, n}, nil
}

func (r *BatteryReader) filesystem(ctx context.Context, kind string, raw json.RawMessage) (dagql.AnyObjectResult, error) {
	var f batteryFilesystem
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	isRoot := kind == "Directory" && (f.Name == "/" || f.Name == ".")
	if (!isRoot && (f.Name == "" || f.Name == "." || f.Name == ".." || strings.Contains(f.Name, "/"))) || len(f.Layers) > 1 || (kind == "File" && len(f.Layers) == 0) {
		return nil, fmt.Errorf("battery: invalid filesystem entry")
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	p := batteryProvider{r.store, map[digest.Digest]int64{}}
	for _, l := range f.Layers {
		d := l.Descriptor
		if d.Digest.Validate() != nil || d.Size < 0 || len(d.URLs) > 0 || len(d.Data) > 0 {
			return nil, fmt.Errorf("battery: invalid layer descriptor")
		}
		p.sizes[d.Digest] = d.Size
	}
	ref, err := q.SnapshotManager().ImportChain(ctx, &bkcache.ExportChain{Layers: f.Layers, Provider: p})
	if err != nil {
		return nil, err
	}
	if kind == "File" {
		v := &File{Platform: f.Platform, File: new(LazyAccessor[string, *File]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *File])}
		v.SetPath("/" + f.Name)
		v.SetSnapshot(ref)
		return batteryAttach(ctx, r.srv, v)
	}
	v := &Directory{Platform: f.Platform, Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	if isRoot {
		v.SetPath(f.Name)
	} else {
		v.SetPath("/" + f.Name)
	}
	v.SetSnapshot(ref)
	return batteryAttach(ctx, r.srv, v)
}
