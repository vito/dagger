package core

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"reflect"
	"strings"

	"github.com/containerd/containerd/v2/pkg/labels"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	bkcache "github.com/dagger/dagger/engine/snapshots"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// Count the selected base as a layer. Bound the cost of reopening one
// workspace independently of the size of its checkpoint history.
const maxWorkspaceImageLayers = 8

// The workspace projector writes the selected parentless base and its
// authorized changes in order. Never infer these inputs by exporting a
// workspace producer's history. The store verifies every operand at Commit.
func (w *CheckpointSnapshotWriter) writeFilesystemImage(ctx context.Context, layers []oci.Descriptor, platform Platform) (oci.Descriptor, error) {
	var zero oci.Descriptor
	if len(layers) < 1 || len(layers) > maxWorkspaceImageLayers || platform.OS == "" || platform.Architecture == "" {
		return zero, errors.New("checkpoint: invalid filesystem image layers or platform")
	}
	// OCI omitempty would collapse a present empty list to nil, changing
	// the engine's platform identity after a round trip.
	if platform.OSFeatures != nil && len(platform.OSFeatures) == 0 {
		return zero, errors.New("checkpoint: platform not representable in filesystem image")
	}
	m := oci.Manifest{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: oci.MediaTypeImageManifest, Layers: layers}
	cfg := oci.Image{Platform: platform.Spec(), RootFS: oci.RootFS{Type: "layers"}}
	for _, d := range layers {
		if err := checkFilesystemDescriptor(d, oci.MediaTypeImageLayer); err != nil {
			return zero, err
		}
		w.required[d.Digest] = true
		cfg.RootFS.DiffIDs = append(cfg.RootFS.DiffIDs, d.Digest)
	}
	var err error
	m.Config, err = w.putFilesystemMetadata(ctx, oci.MediaTypeImageConfig, cfg)
	if err != nil {
		return zero, err
	}
	return w.putFilesystemMetadata(ctx, oci.MediaTypeImageManifest, m)
}

func (w *CheckpointSnapshotWriter) putFilesystemMetadata(ctx context.Context, mediaType string, value any) (oci.Descriptor, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return oci.Descriptor{}, err
	}
	if len(b) > maxCheckpointGraphBytes {
		return oci.Descriptor{}, errors.New("checkpoint: oversized filesystem image metadata")
	}
	d, err := w.store.PutBlob(ctx, bytes.NewReader(b))
	if err != nil {
		return oci.Descriptor{}, err
	}
	w.required[d] = true
	return oci.Descriptor{MediaType: mediaType, Size: int64(len(b)), Digest: d}, nil
}

func checkFilesystemDescriptor(d oci.Descriptor, mediaType string) error {
	plain := oci.Descriptor{MediaType: mediaType, Size: d.Size, Digest: d.Digest}
	if !reflect.DeepEqual(d, plain) || d.Size <= 0 || d.Digest.Validate() != nil || d.Digest.Algorithm() != digest.SHA256 {
		return fmt.Errorf("checkpoint: invalid descriptor for %s", mediaType)
	}
	return nil
}

// This is a closed profile for internally authored OCI images, not a general
// image pull. Require our own canonical JSON so no unmodeled or duplicate
// key can carry alternative operands or executable configuration.
func readFilesystemMetadata(ctx context.Context, blobs agentcheckpoint.BlobReader, d oci.Descriptor, mediaType string, out any) error {
	if err := checkFilesystemDescriptor(d, mediaType); err != nil {
		return err
	}
	if d.Size > maxCheckpointGraphBytes {
		return errors.New("checkpoint: oversized filesystem image metadata")
	}
	b, err := readCheckpointBlob(ctx, blobs, d.Digest)
	if err != nil {
		return err
	}
	if int64(len(b)) != d.Size {
		return errors.New("checkpoint: filesystem image metadata size mismatch")
	}
	if err := decodeSnapshotJSON(b, out); err != nil {
		return err
	}
	canonical, err := json.Marshal(out)
	if err != nil || !bytes.Equal(canonical, b) {
		return errors.New("checkpoint: noncanonical filesystem image metadata")
	}
	return nil
}

type checkedFilesystemImage struct {
	platform Platform
	chain    bkcache.ExportChain
}

// Shared only within a single revision preflight. Many workspaces can
// legitimately share a large base tar while disagreeing on the delta.
// A hit never exempts the descriptor or diffID in this manifest from checks.
type filesystemTarSizes map[digest.Digest]int64

func verifyFilesystemImage(ctx context.Context, blobs agentcheckpoint.BlobReader, desc oci.Descriptor) (*checkedFilesystemImage, error) {
	return (filesystemTarSizes{}).verifyFilesystemImage(ctx, blobs, desc)
}

func (verified filesystemTarSizes) verifyFilesystemImage(ctx context.Context, blobs agentcheckpoint.BlobReader, desc oci.Descriptor) (*checkedFilesystemImage, error) {
	var m oci.Manifest
	if err := readFilesystemMetadata(ctx, blobs, desc, oci.MediaTypeImageManifest, &m); err != nil {
		return nil, err
	}
	if m.SchemaVersion != 2 || m.MediaType != oci.MediaTypeImageManifest || m.Subject != nil || m.ArtifactType != "" || m.Annotations != nil || len(m.Layers) < 1 || len(m.Layers) > maxWorkspaceImageLayers {
		return nil, errors.New("checkpoint: invalid filesystem image manifest")
	}
	var cfg oci.Image
	if err := readFilesystemMetadata(ctx, blobs, m.Config, oci.MediaTypeImageConfig, &cfg); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(cfg, oci.Image{Platform: cfg.Platform, RootFS: cfg.RootFS}) || cfg.OS == "" || cfg.Architecture == "" || cfg.RootFS.Type != "layers" || len(cfg.RootFS.DiffIDs) != len(m.Layers) {
		return nil, errors.New("checkpoint: invalid filesystem image configuration")
	}
	provider := checkpointProvider{blobs, map[digest.Digest]int64{}}
	img := &checkedFilesystemImage{platform: Platform(cfg.Platform), chain: bkcache.ExportChain{Provider: provider}}
	var profile workspaceAppendProfile
	for i, d := range m.Layers {
		if err := checkFilesystemDescriptor(d, oci.MediaTypeImageLayer); err != nil {
			return nil, err
		}
		// For a raw OCI tar there is no second blob hash to trust: the
		// digest verified by OpenBlob is also the uncompressed diffID.
		if d.Digest != cfg.RootFS.DiffIDs[i] {
			return nil, errors.New("checkpoint: filesystem layer diffID mismatch")
		}
		n, known := verified[d.Digest]
		if known && d.Size != n {
			return nil, errors.New("checkpoint: reused filesystem layer size mismatch")
		}
		// A tar validation hit does not establish independence in this chain.
		if len(m.Layers) > 2 && i > 0 {
			if err := profile.checkLayer(ctx, blobs, d, i); err != nil {
				return nil, err
			}
			verified[d.Digest] = d.Size
		} else if !known {
			if err := verifyFilesystemTar(ctx, blobs, d); err != nil {
				return nil, err
			}
			verified[d.Digest] = d.Size
		}
		provider.sizes[d.Digest] = d.Size
		d.Annotations = map[string]string{labels.LabelUncompressed: d.Digest.String()}
		img.chain.Layers = append(img.chain.Layers, bkcache.ExportLayer{Descriptor: d})
	}
	return img, nil
}

func workspaceTarGitPath(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

// Only multi-delta chains use this profile. The ordinary base + cumulative
// delta has no path inventory limit. When keeping the inventory would be
// expensive, the writer can always emit another cumulative delta instead.
var errWorkspaceAppendProfile = errors.New("checkpoint: workspace delta needs compaction")

type workspaceAppendEntry struct {
	layer int
	kind  byte // 0 denotes a tombstone
}

type workspaceAppendProfile struct {
	paths map[string]workspaceAppendEntry
	bytes int
}

func (p *workspaceAppendProfile) checkLayer(ctx context.Context, blobs agentcheckpoint.BlobReader, d oci.Descriptor, layer int) error {
	valid := true
	err := walkFilesystemTar(ctx, blobs, d, func(h *tar.Header) {
		if valid {
			valid = p.add(layer, h)
		}
	})
	// Even a failed profile must finish verifying the operand. I/O and
	// format failures are errors, not permission to fall back to another tar.
	if err != nil {
		return err
	}
	if !valid {
		return errWorkspaceAppendProfile
	}
	return nil
}

func (p *workspaceAppendProfile) add(layer int, h *tar.Header) bool {
	name, kind := h.Name, h.Typeflag
	if kind == tar.TypeDir {
		name = strings.TrimSuffix(name, "/")
	}
	if name == "." || !fs.ValidPath(name) || strings.ContainsRune(name, 0) || len(name) > 4096 {
		return false
	}
	parent, leaf := path.Dir(name), path.Base(name)
	// The change writer includes every parent directory before its members.
	// Never infer an implicit directory (or follow a lower symlink).
	if parent != "." && p.paths[parent] != (workspaceAppendEntry{layer, tar.TypeDir}) {
		return false
	}
	if target, ok := strings.CutPrefix(leaf, ".wh."); ok {
		if layer != 1 || kind != tar.TypeReg || h.Size != 0 || target == "" || target == "." || target == ".." || strings.HasPrefix(target, ".wh.") {
			return false
		}
		name, kind = path.Join(parent, target), 0
	}
	if kind == tar.TypeLink && (layer != 1 || p.paths[h.Linkname] != (workspaceAppendEntry{layer, tar.TypeReg})) {
		return false
	}
	if old, ok := p.paths[name]; ok {
		// Repeated parent headers do not mask a body. A cumulative delta
		// may also delete then replace an entry from the authorized base.
		if !(kind == tar.TypeDir && old.kind == tar.TypeDir) && !(layer == 1 && old.kind == 0 && kind != 0) {
			return false
		}
	} else {
		if len(p.paths) >= 1<<16 || p.bytes+len(name) > 4<<20 {
			return false
		}
		if p.paths == nil {
			p.paths = make(map[string]workspaceAppendEntry)
		}
		p.bytes += len(name)
	}
	p.paths[name] = workspaceAppendEntry{layer, kind}
	return true
}

func verifyFilesystemTar(ctx context.Context, blobs agentcheckpoint.BlobReader, d oci.Descriptor) error {
	return walkFilesystemTar(ctx, blobs, d, nil)
}

func walkFilesystemTar(ctx context.Context, blobs agentcheckpoint.BlobReader, d oci.Descriptor, visit func(*tar.Header)) (rerr error) {
	f, err := blobs.OpenBlob(ctx, d.Digest)
	if err != nil {
		return err
	}
	defer func() { rerr = errors.Join(rerr, f.Close()) }()
	s, ok := f.(io.ReadSeeker)
	if !ok {
		return errors.New("checkpoint: filesystem layer is not seekable")
	}
	n, err := s.Seek(0, io.SeekEnd)
	if err != nil || n != d.Size || n < 1024 || n%512 != 0 {
		return errors.New("checkpoint: filesystem layer size mismatch")
	}
	a, ok := f.(io.ReaderAt)
	if !ok {
		return errors.New("checkpoint: filesystem layer is not addressable")
	}
	body := io.NewSectionReader(a, 0, n)
	// OpenBlob already hashed the raw file. A matching digest alone doesn't
	// prove its claimed media type (e.g. a compressed tar mislabeled raw).
	// Next skips regular bodies using the seekable file.
	t := tar.NewReader(body)
	var nextHeader int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := t.Next()
		pos, _ := body.Seek(0, io.SeekCurrent)
		if err == io.EOF {
			// Go's Reader also accepts EOF on a header boundary without
			// the two end-of-archive blocks our workspace writer emits.
			if n-nextHeader < 1024 {
				return errors.New("checkpoint: missing filesystem tar terminator")
			}
			// Start at the last entry's end, not Reader.Next's final offset:
			// Next can consume extension headers before reporting EOF.
			if _, err := body.Seek(nextHeader, io.SeekStart); err != nil {
				return err
			}
			// tar may pad its last record after the end-of-archive marker.
			// Permit zero padding, not a second payload after the archive.
			var buf [8192]byte
			for {
				if err := ctx.Err(); err != nil {
					return err
				}
				n, err := body.Read(buf[:])
				if len(bytes.Trim(buf[:n], "\x00")) != 0 {
					return errors.New("checkpoint: trailing bytes in filesystem layer")
				}
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return err
				}
			}
		}
		if err != nil {
			return fmt.Errorf("checkpoint: invalid OCI filesystem tar: %w", err)
		}
		// Every layer is exported, including members a later delta removes.
		// Apply the writer's .git exclusion to member names, not symlink
		// values (those are data and are never followed by the writer).
		if workspaceTarGitPath(h.Name) || h.Typeflag == tar.TypeLink && workspaceTarGitPath(h.Linkname) {
			return errors.New("checkpoint: raw Git metadata in workspace image")
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return errors.New("checkpoint: unsupported sparse filesystem tar member")
			}
			if strings.HasPrefix(key, "SCHILY.xattr.") || strings.HasPrefix(key, "LIBARCHIVE.xattr.") {
				return errors.New("checkpoint: nonportable filesystem tar xattrs")
			}
		}
		switch h.Typeflag {
		case tar.TypeReg:
		case tar.TypeDir, tar.TypeSymlink, tar.TypeLink:
			if h.Size != 0 {
				return errors.New("checkpoint: header-only filesystem tar member has a size")
			}
		default:
			return fmt.Errorf("checkpoint: unsupported filesystem tar member type %d", h.Typeflag)
		}
		if h.Size < 0 || h.Size > n-pos {
			return errors.New("checkpoint: invalid filesystem tar member size")
		}
		if visit != nil {
			visit(h)
		}
		end := pos + h.Size
		nextHeader = end + (-end & 511) // body plus its 512-byte block padding
	}
}

// Overlay denotes a pending Changeset, even when the delta tar is empty.
// The OCI manifest, not a parent receipt or snapshot, specifies that delta's
// complete history. The workspace receipt describes only its two endpoints.
func workspaceLayersMatch(n int, overlay bool) bool {
	if overlay {
		return n >= 2 && n <= maxWorkspaceImageLayers
	}
	return n == 1
}

func (r *CheckpointSnapshotReader) readFilesystemImage(ctx context.Context, desc oci.Descriptor, overlay bool) (*checkedFilesystemImage, error) {
	if r.imageTars == nil {
		r.imageTars = filesystemTarSizes{}
	}
	img, err := r.imageTars.verifyFilesystemImage(ctx, r.store, desc)
	if err != nil {
		return nil, err
	}
	if !workspaceLayersMatch(len(img.chain.Layers), overlay) {
		return nil, errors.New("checkpoint: filesystem image does not match workspace")
	}
	return img, nil
}

func (img *checkedFilesystemImage) importRoot(ctx context.Context, full bool) (bkcache.ImmutableRef, error) {
	chain := img.chain
	if !full {
		chain.Layers = chain.Layers[:1]
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	return q.SnapshotManager().ImportChain(ctx, &chain)
}
