package dagql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"time"

	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/pkg/labels"
	"github.com/dagger/dagger/engine/snapshots"
	"github.com/dagger/dagger/engine/snapshots/config"
	"github.com/dagger/dagger/internal/buildkit/util/compression"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// ExportSnapshotValue exports one already-completed, dependency-free directory
// at its snapshot root. The caller must own the result and authorize transfer
// of its entire backing chain (including lower layers) and record. A subpath
// alone doesn't grant that authority. The caller publishes the returned bundle
// only after success. put must commit the descriptor's exact bytes to a local
// immutable store, or confirm it already holds them. The snapshot and platform
// have the fidelity of their registered transfer codecs, not an OS backup's.
// It always requests uncompressed tar layers, binding the snapshot's diff IDs
// directly to the bytes checked on import; cfg controls the layer build limits.
func (c *Cache) ExportSnapshotValue(ctx context.Context, result AnyResult, part PersistedPartAddress, cfg config.RefConfig, put func(context.Context, ocispec.Descriptor, io.Reader) error) (ValueBundle, error) {
	if put == nil {
		return ValueBundle{}, errors.New("export snapshot value: missing blob store")
	}
	cfg = config.RefConfig{Builds: cfg.Builds, Compression: compression.New(compression.Uncompressed).SetForce(true)}
	var bundle ValueBundle
	err := c.WithExportedValues(ctx, ValueSelection{
		Roots: []AnyResult{result}, Outputs: []SelectedValueOutput{{Result: result, Address: part}}, EveryRoot: true,
	}, cfg, func(ctx context.Context, values *ExportedValues) error {
		// The native scratch exporter can leave its layer slice nil. Write
		// scratch explicitly so a missing layer list is not read as empty.
		if len(values.Bundle.Outputs) == 1 {
			if chain := values.Bundle.Outputs[0].Chain; chain != nil && chain.Layers == nil {
				chain.Layers = []snapshots.ExportLayer{}
			}
		}
		out, err := standaloneSnapshot(values.Bundle)
		if err != nil {
			return err
		}
		if len(values.Chains.Entries) != 1 || values.Chains.Entries[0].Ordinal != out.Ordinal {
			return errors.New("export snapshot value: missing selected chain")
		}
		entry := values.Chains.Entries[0]
		for _, layer := range entry.Layers {
			desc := layer.Descriptor
			err := withSnapshotBlob(ctx, entry.Provider, desc, func(r io.Reader) error {
				return put(ctx, desc, r)
			})
			if err != nil {
				return err
			}
		}
		bundle = values.Bundle
		return nil
	})
	if err != nil {
		return ValueBundle{}, err
	}
	return bundle, nil
}

// ImportSnapshotValue opens the exact JSON of an ExportSnapshotValue bundle
// from a trusted local producer. expected must come from an independently
// authorized manifest; a digest supplied by the bundle's presenter is not
// authorization. blobs is the caller's local, immutable CAS, not the engine's
// fallback content source. Verify even on warm import: ImportChain may reuse
// local snapshots without reading a layer. The returned ref is caller-owned.
// This does not teach any recipe, resolve a selector or merge a cache row.
func ImportSnapshotValue(ctx context.Context, wire []byte, expected digest.Digest, blobs content.InfoReaderProvider, manager snapshots.SnapshotManager) (SnapshotValue, snapshots.ImmutableRef, error) {
	if blobs == nil || manager == nil || expected == "" || digest.FromBytes(wire) != expected {
		return SnapshotValue{}, nil, errors.New("import snapshot value: missing store, manager or matching manifest digest")
	}
	var bundle ValueBundle
	if err := json.Unmarshal(wire, &bundle); err != nil {
		return SnapshotValue{}, nil, fmt.Errorf("import snapshot value: %w", err)
	}
	out, err := standaloneSnapshot(bundle)
	if err != nil {
		return SnapshotValue{}, nil, err
	}
	for _, layer := range out.Chain.Layers {
		desc := layer.Descriptor
		err := withSnapshotBlob(ctx, blobs, desc, func(r io.Reader) error {
			v := desc.Digest.Verifier()
			n, err := io.Copy(v, r)
			if err == nil && (n != desc.Size || !v.Verified()) {
				return errors.New("content does not match descriptor")
			}
			return err
		})
		if err != nil {
			return SnapshotValue{}, nil, err
		}
	}
	ref, err := manager.ImportChain(ctx, &snapshots.ExportChain{Layers: out.Chain.Layers, Provider: blobs})
	if err != nil {
		return SnapshotValue{}, nil, err
	}
	return *out.Value, ref, nil
}

// CheckSnapshotValue validates a standalone snapshot bundle without mounting
// or importing it. Only the validated output names its required layer bytes.
func CheckSnapshotValue(bundle ValueBundle) (TransferredOutput, error) {
	return standaloneSnapshot(bundle)
}

// standaloneSnapshot recognizes only the direct, self-contained subset
// written above. Normal cache reuse accepts offers, recipe dependencies and
// held rows; none is evidence of an independently materialized value.
func standaloneSnapshot(bundle ValueBundle) (TransferredOutput, error) {
	var zero TransferredOutput
	if len(bundle.Values) != 1 || len(bundle.Roots) != 1 || len(bundle.Outputs) != 1 ||
		len(bundle.Calls) != 0 || len(bundle.Layers) != 0 || len(bundle.Addresses) != 0 || bundle.SenderCache != "" {
		return zero, errors.New("snapshot value: need one standalone root and output")
	}
	row, root, out := bundle.Values[0], bundle.Roots[0], bundle.Outputs[0]
	env := row.Record.Envelope
	if row.Held != "" || row.Parts != nil || len(row.DependencyIDs) != 0 ||
		env.SessionResourceHandle != "" || env.BoundSession != "" || len(env.PendingOffers) != 0 || len(env.StoredParts) != 0 {
		return zero, errors.New("snapshot value: record is held or depends on external state")
	}
	now := time.Now().Unix()
	if (row.ExpiresAtUnix != 0 && row.ExpiresAtUnix <= now) || (root.ExpiresAtUnix != 0 && root.ExpiresAtUnix <= now) {
		return zero, errors.New("snapshot value: expired record")
	}
	if out.Ordinal != root.Ordinal || out.Address.Part != "snapshot" || len(out.Address.OutputPath) != 0 ||
		out.State != "completed" || out.Value == nil || out.Value.Kind != "directory" || out.Value.Path != "/" ||
		len(out.Value.Services) != 0 || out.Owner == nil || len(out.Owner.DependencyIDs) != 0 ||
		out.Chain == nil || out.Chain.Layers == nil || out.Prefix != nil || out.Layers != nil {
		return zero, errors.New("snapshot value: need a completed, whole directory chain")
	}
	if len(out.Chain.Addresses) != 0 || len(out.Chain.Packs) != 0 || out.Chain.RenewalKey != "" {
		return zero, errors.New("snapshot value: external content addresses are not supported")
	}
	if _, err := validateValueBundle(bundle); err != nil {
		return zero, fmt.Errorf("snapshot value: %w", err)
	}
	parts, err := mapTransferredOutputs(row.Record)
	if err != nil {
		return zero, err
	}
	// A reusable cache offer can replace a pending descriptor; the exact
	// materialized value cannot. Check its path, platform and bindings.
	if len(parts) != 1 || !reflect.DeepEqual(parts[0].Value, out.Value) {
		return zero, errors.New("snapshot value: output disagrees with its recorded value")
	}
	for _, layer := range out.Chain.Layers {
		desc := layer.Descriptor
		if !compression.IsMediaType(compression.Uncompressed, desc.MediaType) || desc.Annotations[labels.LabelUncompressed] != desc.Digest.String() || len(desc.URLs) != 0 || len(desc.Data) != 0 {
			return zero, fmt.Errorf("snapshot value: layer %s is not a local uncompressed tar", desc.Digest)
		}
	}
	return out, nil
}

func withSnapshotBlob(ctx context.Context, provider content.Provider, desc ocispec.Descriptor, use func(io.Reader) error) error {
	ra, err := provider.ReaderAt(ctx, desc)
	if err != nil {
		return fmt.Errorf("snapshot blob %s: %w", desc.Digest, err)
	}
	if ra.Size() != desc.Size {
		err = errors.New("size does not match descriptor")
	} else {
		err = use(io.NewSectionReader(ra, 0, desc.Size))
	}
	if err := errors.Join(err, ra.Close()); err != nil {
		return fmt.Errorf("snapshot blob %s: %w", desc.Digest, err)
	}
	return nil
}
