package core

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// OpenCheckpointStore installs the same checkpoint-format verifier at the local
// writer, reader, and trusted transfer client. A generic opaque store cannot
// attest that the inputs of this particular format have been included.
func OpenCheckpointStore(baseDir string) (*agentcheckpoint.Store, error) {
	s, err := agentcheckpoint.Open(baseDir)
	if err != nil {
		return nil, err
	}
	return s.WithVerifier(verifyCheckpointManifest), nil
}

func readCheckpointBlob(ctx context.Context, blobs agentcheckpoint.BlobReader, d digest.Digest) ([]byte, error) {
	blob, err := blobs.OpenBlob(ctx, d)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(blob, maxCheckpointGraphBytes+1))
	if err := errors.Join(err, blob.Close()); err != nil {
		return nil, err
	}
	if len(b) > maxCheckpointGraphBytes {
		return nil, fmt.Errorf("checkpoint: oversized bundle")
	}
	return b, nil
}

// Follow only the operands of the authorized format. In particular neither
// the revision's pin list nor arbitrary strings in frozen object JSON name
// inputs to fetch. OpenBlob is revision-scoped and verifies the bytes even
// when the destination engine already holds the corresponding snapshot.
func verifyCheckpointManifest(ctx context.Context, manifest []byte, blobs agentcheckpoint.BlobReader) error {
	var image checkpointImage
	if err := decodeSnapshotJSON(manifest, &image); err != nil {
		return err
	}
	if image.Version != 2 {
		return fmt.Errorf("unsupported checkpoint manifest version %d", image.Version)
	}
	wire, err := readCheckpointBlob(ctx, blobs, image.Graph)
	if err != nil {
		return err
	}
	var graph dagql.ValueBundle
	if err := decodeSnapshotJSON(wire, &graph); err != nil {
		return err
	}
	if err := dagql.CheckMaterializedGraph(graph, snapshotPolicy); err != nil {
		return err
	}

	// The dagql check proves that *all* rows form the exact transitive
	// closure of the single root's codec-declared references. Check logical
	// operand types before opening any filesystem bundle in that closure.
	states := make([]snapshotPayload, len(graph.Values)+1)
	root := uint64(graph.Roots[0].Ordinal)
	definitions := map[digest.Digest]bool{}
	verifyModule := func(d *checkpointDangModule) error {
		if err := d.validate(ctx); err != nil {
			return err
		}
		if p := d.Captured; p != nil && !definitions[p.Definition] {
			if _, err := readCheckpointBlob(ctx, blobs, p.Definition); err != nil {
				return fmt.Errorf("checkpoint definition %q: %w", d.Name, err)
			}
			definitions[p.Definition] = true
		}
		return nil
	}
	for i, row := range graph.Values {
		env := row.Record.Envelope
		state, peers, err := snapshotStates[env.TypeName](env.ObjectJSON)
		if err != nil {
			return err
		}
		if uint64(i+1) == root {
			roster, ok := state.(*checkpointRoster)
			if !ok || len(peers) != 0 {
				return fmt.Errorf("checkpoint graph must root at a roster")
			}
			if err := roster.validate(); err != nil {
				return err
			}
		}
		switch p := state.(type) {
		case *checkpointConversation:
			// A normal store reader (including transfer) is recording-only.
			if p.Live {
				if _, err := p.liveDestination(ctx); err != nil {
					return err
				}
			}
		case *checkpointExpertise:
			if _, err := p.checkedField(); err != nil {
				return err
			}
			if err := verifyModule(p.Module); err != nil {
				return err
			}
		case *checkpointDangObject:
			if err := verifyModule(p.Module); err != nil {
				return err
			}
			if p.Module.Installed == "" && checkpointDangLayouts[p.Module.Name][p.Type] == nil {
				return fmt.Errorf("unknown checkpoint tool class %q", p.Type)
			}
			// Only the pinned class's own workspace slots are graph inputs.
			if _, err := p.loadState(); err != nil {
				return err
			}
		case *checkpointWorkspace:
			if p.Opening != nil && !acceptsInstalledModules(ctx) {
				return errors.New("opening checkout is not a portable input")
			}
			if p.Delta != nil {
				if err := p.checkBacking(); err != nil {
					return err
				}
				if err := p.Delta.verify(ctx, blobs, nil); err != nil {
					return err
				}
			}
		case *checkpointFilesystem:
			if err := p.checkEntry(); err != nil {
				return err
			}
		}
		states[i+1] = state
	}
	for _, p := range states[1:] {
		if s, ok := p.(*checkpointSelection); ok {
			if s.Parent.Row >= uint64(len(states)) {
				return errors.New("invalid checkpoint selection parent")
			}
			parent, ok := states[s.Parent.Row].(*checkpointFilesystem)
			if !ok || parent.Kind != "Directory" {
				return errors.New("checkpoint selection needs a saved Directory")
			}
		}
		if x, ok := p.(hasSnapshotEdges); ok {
			err := x.snapshotEdges(func(e *snapshotEdge, want string) error {
				if e.Row == 0 || e.Row >= uint64(len(states)) || want == "" || snapshotLogicalType(states[e.Row]) != want {
					return fmt.Errorf("invalid %s operand for %s", want, p.snapshotName())
				}
				if _, selection := states[e.Row].(*checkpointSelection); selection {
					if _, conversation := p.(*checkpointConversation); !conversation {
						return errors.New("checkpoint selection is not a direct conversation binding")
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	// A selection may reuse a tree bound by this conversation; it must not
	// add a wider filesystem input merely to replay one subpath. All row
	// ordinals and operand types have been checked above.
	for _, p := range states[1:] {
		c, ok := p.(*checkpointConversation)
		if !ok {
			continue
		}
		roots := map[uint64]bool{}
		var selections []*checkpointSelection
		binding := func(row uint64) {
			switch v := states[row].(type) {
			case *checkpointFilesystem:
				if v.Kind == "Directory" {
					roots[row] = true
				}
			case *checkpointSelection:
				selections = append(selections, v)
			}
		}
		toolTypes := map[string]bool{}
		for _, t := range c.Tools {
			// Restore keeps one binding per type. A superseded tool is not
			// an independent root, even if the receipt includes its row.
			if toolTypes[t.Type] {
				return errors.New("duplicate checkpoint tool binding type")
			}
			toolTypes[t.Type] = true
			binding(t.Value.Row)
		}
		for _, s := range c.Skills {
			if !s.Unavailable {
				binding(s.Value.Row)
			}
		}
		for _, s := range selections {
			if !roots[s.Parent.Row] {
				return errors.New("checkpoint selection parent is not directly bound by its conversation")
			}
		}
	}
	for _, a := range states[root].(*checkpointRoster).Agents {
		conversation, ok := states[a.Conversation.Row].(*checkpointConversation)
		if !ok || conversation.Owner != a.Handle {
			return fmt.Errorf("checkpoint conversation owner mismatch")
		}
	}
	files := checkpointFilesystemVerifier{blobs, map[digest.Digest]int{}, map[digest.Digest]int64{}}
	tars := filesystemTarSizes{}
	images := make(map[digest.Digest]struct {
		size   int64
		layers int
	})
	visitImage := func(d oci.Descriptor, overlay bool) error {
		if err := checkFilesystemDescriptor(d, oci.MediaTypeImageManifest); err != nil {
			return err
		}
		v, ok := images[d.Digest]
		if !ok {
			img, err := tars.verifyFilesystemImage(ctx, blobs, d)
			if err != nil {
				return err
			}
			v.size, v.layers = d.Size, len(img.chain.Layers)
			images[d.Digest] = v
		}
		if v.size != d.Size || !workspaceLayersMatch(v.layers, overlay) {
			return errors.New("checkpoint: filesystem image does not match workspace")
		}
		return nil
	}
	for _, p := range states[1:] {
		if src, ok := p.(interface {
			snapshotImages(func(oci.Descriptor, bool) error) error
		}); ok {
			if err := src.snapshotImages(visitImage); err != nil {
				return err
			}
		}
		if fs, ok := p.(*checkpointFilesystem); ok {
			if err := files.verify(ctx, fs); err != nil {
				return err
			}
		}
	}
	return nil
}

// Cache verification facts only within one immutable revision preflight. A
// repeated descriptor still has to agree with the size actually verified.
type checkpointFilesystemVerifier struct {
	blobs       agentcheckpoint.BlobReader
	layerCounts map[digest.Digest]int
	sizes       map[digest.Digest]int64
}

func (v *checkpointFilesystemVerifier) verify(ctx context.Context, fs *checkpointFilesystem) error {
	if count, ok := v.layerCounts[fs.Bundle]; ok {
		return fs.checkLayerCount(count)
	}
	wire, err := readCheckpointBlob(ctx, v.blobs, fs.Bundle)
	if err != nil {
		return err
	}
	var b dagql.ValueBundle
	if err := decodeSnapshotJSON(wire, &b); err != nil {
		return err
	}
	if err := fs.checkBundle(b); err != nil {
		return err
	}
	out, err := dagql.CheckSnapshotValue(b)
	if err != nil {
		return err
	}
	if out.Value.Platform == nil {
		return errors.New("checkpoint: missing filesystem platform")
	}
	for _, layer := range out.Chain.Layers {
		d := layer.Descriptor
		n, ok := v.sizes[d.Digest]
		if !ok {
			n, err = verifiedCheckpointBlobSize(ctx, v.blobs, d.Digest)
			if err != nil {
				return err
			}
			v.sizes[d.Digest] = n
		}
		if n != d.Size {
			return fmt.Errorf("checkpoint: layer size mismatch for %s", d.Digest)
		}
	}
	v.layerCounts[fs.Bundle] = len(out.Chain.Layers)
	return nil
}

func verifiedCheckpointBlobSize(ctx context.Context, blobs agentcheckpoint.BlobReader, d digest.Digest) (int64, error) {
	f, err := blobs.OpenBlob(ctx, d)
	if err != nil {
		return 0, err
	}
	// The scoped reader already hashed this immutable file and rewound it.
	s, ok := f.(io.Seeker)
	if !ok {
		return 0, errors.Join(errors.New("checkpoint: layer is not seekable"), f.Close())
	}
	n, err := s.Seek(0, io.SeekEnd)
	return n, errors.Join(err, f.Close())
}
