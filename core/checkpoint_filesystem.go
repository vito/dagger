package core

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/mount"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	fscopy "github.com/dagger/dagger/internal/fsutil/copy"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// Export only the selected files as a parentless layer. Exporting the source
// chain directly would also archive previous versions and sibling paths.
type checkpointFilesystem struct {
	Kind   string        `json:"kind"`
	Name   string        `json:"name"`
	Bundle digest.Digest `json:"bundle"`
}

func (*checkpointFilesystem) snapshotName() string { return "FrozenFilesystem" }

func (w *CheckpointSnapshotWriter) filesystem(ctx context.Context, src dagql.AnyObjectResult, accepted ...dagql.SessionResourceHandle) (_ dagql.AnyObjectResult, rerr error) {
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	var ref bkcache.ImmutableRef
	var selected, storedID string
	spec := checkpointFilesystem{Kind: src.Type().Name()}
	var platform Platform
	var bound bool
	var revision dagql.OutputRevision
	var revisionOf func() (dagql.OutputRevision, error)
	// A completed output (e.g. a browser screenshot) needs no running
	// producer. Automatic cuts already checked the row's session resources
	// in edge; copy the selected immutable bytes, never start its services.
	// Leave the recording-only codec's admission policy unchanged.
	err = func() error {
		switch d := src.(type) {
		case dagql.ObjectResult[*Directory]:
			v := d.Self()
			unlock, err := v.lockForPersistence()
			if err != nil {
				return err
			}
			defer unlock()
			bound, revision = len(v.Services) > 0, v.OutputRev
			revisionOf = v.PersistedOutputRevision
			if bound && w.opening == nil {
				return fmt.Errorf("checkpoint: service-bound Directory")
			}
			if v.stored == nil && v.Lazy != nil && !v.Lazy.IsEvaluated() {
				return fmt.Errorf("checkpoint: Directory not materialized (%T); sync before save", v.Lazy)
			}
			if v.Snapshot == nil || v.Dir == nil {
				return fmt.Errorf("checkpoint: incomplete directory")
			}
			var ok bool
			ref, ok = v.Snapshot.Peek()
			if !ok && w.opening != nil && v.stored != nil {
				storedID = v.stored.SnapshotID
			}
			if !ok && storedID == "" {
				return fmt.Errorf("checkpoint: missing directory snapshot")
			}
			selected, ok = v.Dir.Peek()
			if !ok {
				return fmt.Errorf("checkpoint: missing directory path")
			}
			platform = v.Platform
			spec.Name = path.Base(selected)
			if spec.Name == ".." {
				return fmt.Errorf("checkpoint: invalid directory basename")
			}
		case dagql.ObjectResult[*File]:
			v := d.Self()
			unlock, err := v.lockForPersistence()
			if err != nil {
				return err
			}
			defer unlock()
			bound, revision = len(v.Services) > 0, v.OutputRev
			revisionOf = v.PersistedOutputRevision
			if bound && w.opening == nil {
				return fmt.Errorf("checkpoint: service-bound File")
			}
			if v.stored == nil && v.Lazy != nil && !v.Lazy.IsEvaluated() {
				return fmt.Errorf("checkpoint: File not materialized (%T); sync before save", v.Lazy)
			}
			if v.Snapshot == nil || v.File == nil {
				return fmt.Errorf("checkpoint: incomplete file")
			}
			var ok bool
			ref, ok = v.Snapshot.Peek()
			if !ok && w.opening != nil && v.stored != nil {
				storedID = v.stored.SnapshotID
			}
			if ref == nil && storedID == "" {
				return fmt.Errorf("checkpoint: missing file snapshot")
			}
			selected, ok = v.File.Peek()
			if !ok {
				return fmt.Errorf("checkpoint: missing file path")
			}
			platform = v.Platform
			spec.Name = path.Base(selected)
			if spec.Name == "/" || spec.Name == "." || spec.Name == ".." {
				return fmt.Errorf("checkpoint: invalid filename")
			}
		default:
			return fmt.Errorf("checkpoint: expected filesystem value")
		}
		return nil
	}()
	if err != nil {
		return nil, err
	}
	// The producer may have published a service dependency after edge's
	// initial admission check. Check the completed output's closure, then
	// use the body latch/revision to reject overlapping publication before
	// exporting any bytes. No cache lock is held across filesystem I/O.
	if bound {
		cache, err := dagql.EngineCache(ctx)
		if err != nil {
			return nil, err
		}
		reqs, err := cache.RequiredSessionResources(ctx, src)
		if err != nil {
			return nil, err
		}
		slices.Sort(reqs)
		slices.Sort(accepted)
		if !slices.Equal(reqs, accepted) {
			return nil, errors.New("checkpoint: service output requirements changed during capture")
		}
	}
	finalRevision, err := revisionOf()
	if err != nil {
		return nil, err
	}
	if revision != finalRevision {
		return nil, errors.New("checkpoint: filesystem output changed during capture")
	}
	if strings.HasPrefix(spec.Name, ".wh.") {
		return nil, errors.New("checkpoint: reserved whiteout name")
	}
	// A completed persisted output may not have been opened this session.
	// Borrow its exact local ref, never force or replay a producer.
	if storedID != "" {
		ref, err = q.SnapshotManager().GetBySnapshotID(ctx, storedID, bkcache.NoUpdateLastUsed)
		if err != nil {
			return nil, err
		}
		defer func() { rerr = errors.Join(rerr, ref.Release(context.WithoutCancel(ctx))) }()
	}
	// The new root has no parents, and its only child is the selected entry.
	tmp, err := q.SnapshotManager().New(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { rerr = errors.Join(rerr, tmp.Release(context.WithoutCancel(ctx))) }()
	err = MountRef(ctx, tmp, func(dst string, _ *mount.Mount) error {
		if ref == nil {
			if spec.isRoot() {
				return portableCheckpointRoot(dst)
			}
			return os.Mkdir(path.Join(dst, spec.Name), 0755)
		}
		return MountRef(ctx, ref, func(root string, _ *mount.Mount) error {
			// Refuse indirection in the selection itself: following a File
			// or Directory link could copy an unselected sibling subtree.
			p, err := checkpointSelectedPath(root, selected)
			if err != nil {
				return err
			}
			info, err := os.Lstat(p)
			if err != nil {
				return err
			}
			if (spec.Kind == "File" && !info.Mode().IsRegular()) || (spec.Kind == "Directory" && !info.IsDir()) {
				return errors.New("checkpoint: selected path is not the declared kind")
			}
			// CopyDirContents doesn't encode metadata for the mount root.
			if spec.isRoot() {
				if err := portableCheckpointRoot(p); err != nil {
					return err
				}
				if err := portableCheckpointRoot(dst); err != nil {
					return err
				}
			}
			if err := checkCheckpointTree(p); err != nil {
				return err
			}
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
	defer func() { rerr = errors.Join(rerr, snap.Release(context.WithoutCancel(ctx))) }()
	return w.freezeSnapshot(ctx, snap, platform, spec)
}

// snap is a private parentless snapshot whose whole contents have already
// been checked against spec. Borrow it for export, never publish a live row.
func (w *CheckpointSnapshotWriter) freezeSnapshot(ctx context.Context, snap bkcache.ImmutableRef, platform Platform, spec checkpointFilesystem) (dagql.AnyObjectResult, error) {
	return w.freezeSnapshotProjection(ctx, snap, platform, spec, checkpointProjectionKey{})
}

func (w *CheckpointSnapshotWriter) freezeSnapshotProjection(ctx context.Context, snap bkcache.ImmutableRef, platform Platform, spec checkpointFilesystem, key checkpointProjectionKey) (dagql.AnyObjectResult, error) {
	d := &Directory{Platform: platform, Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	d.SetPath("/")
	d.SetSnapshot(snap)
	bundle, err := dagql.ExportDetachedSnapshotValue(ctx, d, snap, func(ctx context.Context, desc oci.Descriptor, r io.Reader) error {
		got, err := w.store.PutBlob(ctx, r)
		if err != nil {
			return err
		}
		if got != desc.Digest {
			return fmt.Errorf("checkpoint: selected part digest mismatch")
		}
		w.required[got] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := spec.checkBundle(bundle); err != nil {
		return nil, err
	}
	if v := bundle.Outputs[0].Value; v.Platform == nil || !reflect.DeepEqual(platform.Spec(), *v.Platform) {
		return nil, errors.New("checkpoint: platform not representable in snapshot bundle")
	}
	wire, err := json.Marshal(bundle)
	if err != nil {
		return nil, err
	}
	if len(wire) > maxCheckpointGraphBytes {
		return nil, fmt.Errorf("checkpoint: oversized filesystem bundle")
	}
	spec.Bundle, err = w.store.PutBlob(ctx, bytes.NewReader(wire))
	if err != nil {
		return nil, err
	}
	w.required[spec.Bundle] = true
	if layers := bundle.Outputs[0].Chain.Layers; len(layers) == 1 {
		w.next.record(key, checkpointProjection{bundle: spec.Bundle, layer: layers[0].Descriptor.Digest})
	}
	return freezePayload(ctx, w, &spec)
}

// The selector addresses a snapshot, not the host or a sibling reached
// through a link. Never resolve it with a symlink-following join.
func checkpointSelectedPath(root, selected string) (string, error) {
	p := root
	for _, component := range strings.Split(selected, "/") {
		if component == "" || component == "." {
			continue
		}
		if component == ".." {
			return "", errors.New("checkpoint: nonportable selected path")
		}
		p = filepath.Join(p, component)
		info, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("checkpoint: symlink in selected path")
		}
	}
	return p, nil
}

// Root metadata is not in the diff tar. Require the same canonical root at
// each end, not merely agreement with the writer's snapshotter defaults.
func portableCheckpointRoot(root string) error {
	meta, err := readSnapshotRootInfo(root)
	if err != nil {
		return err
	}
	if meta.mode != os.ModeDir|0755 || meta.uid != 0 || meta.gid != 0 || len(meta.xattrs) != 0 {
		return errors.New("checkpoint: nonportable snapshot root metadata")
	}
	return nil
}

// Walk the selected entry only after its ancestors have been checked. OCI
// layers reserve whiteout names: a file with one cannot round-trip as data.
func checkCheckpointTree(root string) error {
	return filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		attrs, err := listXattrs(p)
		if err != nil {
			return err
		}
		if len(attrs) != 0 {
			return errors.New("checkpoint: nonportable snapshot xattrs")
		}
		if strings.HasPrefix(e.Name(), ".wh.") {
			return errors.New("checkpoint: reserved whiteout name")
		}
		if e.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, filepath.Clean(filepath.Join(filepath.Dir(p), target)))
			if err != nil || filepath.IsAbs(target) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return errors.New("checkpoint: nonportable symlink in directory")
			}
		} else if !e.IsDir() && !e.Type().IsRegular() {
			return errors.New("checkpoint: unsupported special file in directory")
		}
		return nil
	})
}

// Adapt the checkpoint store's verified reader to the ImportChain interface.
// In particular there is no fallback to a URL, image pull or producer recipe.
type checkpointProvider struct {
	store agentcheckpoint.BlobReader
	sizes map[digest.Digest]int64
}

func (p checkpointProvider) Info(ctx context.Context, d digest.Digest) (content.Info, error) {
	n, ok := p.sizes[d]
	if !ok {
		return content.Info{}, fmt.Errorf("unknown checkpoint layer")
	}
	return content.Info{Digest: d, Size: n}, nil
}

type checkpointReadAt struct {
	io.ReaderAt
	io.Closer
	size int64
}

func (r *checkpointReadAt) Size() int64 { return r.size }
func (p checkpointProvider) ReaderAt(ctx context.Context, d oci.Descriptor) (content.ReaderAt, error) {
	n, ok := p.sizes[d.Digest]
	if !ok || n != d.Size {
		return nil, fmt.Errorf("unknown checkpoint layer")
	}
	f, err := p.store.OpenBlob(ctx, d.Digest)
	if err != nil {
		return nil, err
	}
	a, ok := f.(io.ReaderAt)
	if !ok {
		f.Close()
		return nil, fmt.Errorf("checkpoint store reader is not seekable")
	}
	return &checkpointReadAt{a, f, n}, nil
}

func (f *checkpointFilesystem) isRoot() bool {
	return f.Kind == "Directory" && (f.Name == "/" || f.Name == ".")
}

func (f *checkpointFilesystem) checkEntry() error {
	if f.Kind != "Directory" && f.Kind != "File" || !f.isRoot() && (f.Name == "" || f.Name == "." || f.Name == ".." || strings.Contains(f.Name, "/")) {
		return fmt.Errorf("checkpoint: invalid filesystem entry")
	}
	return nil
}

func (f *checkpointFilesystem) checkBundle(b dagql.ValueBundle) error {
	if err := f.checkEntry(); err != nil {
		return err
	}
	if len(b.Outputs) != 1 || b.Outputs[0].Chain == nil {
		return fmt.Errorf("checkpoint: missing filesystem chain")
	}
	return f.checkLayerCount(len(b.Outputs[0].Chain.Layers))
}

func (f *checkpointFilesystem) checkLayerCount(count int) error {
	if count > 1 || count == 0 && !f.isRoot() {
		return fmt.Errorf("checkpoint: expected one parentless snapshot")
	}
	return nil
}

func (r *CheckpointSnapshotReader) filesystem(ctx context.Context, f *checkpointFilesystem) (dagql.AnyObjectResult, error) {
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	wire, err := readCheckpointBlob(ctx, r.store, f.Bundle)
	if err != nil {
		return nil, err
	}
	var b dagql.ValueBundle
	if err := json.Unmarshal(wire, &b); err != nil {
		return nil, err
	}
	if err := f.checkBundle(b); err != nil {
		return nil, err
	}
	p := checkpointProvider{r.store, map[digest.Digest]int64{}}
	for _, layer := range b.Outputs[0].Chain.Layers {
		p.sizes[layer.Descriptor.Digest] = layer.Descriptor.Size
	}
	value, ref, err := dagql.ImportSnapshotValue(ctx, wire, f.Bundle, p, q.SnapshotManager())
	if err != nil {
		return nil, err
	}
	if value.Platform == nil {
		return nil, errors.Join(errors.New("checkpoint: missing filesystem platform"), ref.Release(context.WithoutCancel(ctx)))
	}
	{
		err := MountRef(ctx, ref, func(root string, _ *mount.Mount) error {
			if f.isRoot() {
				return portableCheckpointRoot(root)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				return err
			}
			if len(entries) != 1 || entries[0].Name() != f.Name || (f.Kind == "File" && !entries[0].Type().IsRegular()) || (f.Kind == "Directory" && !entries[0].IsDir()) {
				return errors.New("checkpoint: filesystem entry does not match snapshot")
			}
			return nil
		}, mountRefAsReadOnly)
		if err != nil {
			return nil, errors.Join(err, ref.Release(context.WithoutCancel(ctx)))
		}
	}
	platform := Platform(*value.Platform)
	if f.Kind == "File" {
		v := &File{Platform: platform, File: new(LazyAccessor[string, *File]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *File])}
		v.SetPath("/" + f.Name)
		v.SetSnapshot(ref)
		return checkpointAttach(ctx, r.srv, v)
	}
	v := &Directory{Platform: platform, Dir: new(LazyAccessor[string, *Directory]), Snapshot: new(LazyAccessor[bkcache.ImmutableRef, *Directory])}
	if f.isRoot() {
		v.SetPath(f.Name)
	} else {
		v.SetPath("/" + f.Name)
	}
	v.SetSnapshot(ref)
	return checkpointAttach(ctx, r.srv, v)
}
