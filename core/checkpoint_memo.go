package core

import (
	"github.com/dagger/dagger/dagql"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// One previous save, including across names. Numeric result IDs aren't reused
// within the engine cache; they aren't meaningful on disk or across sessions.
// No result, snapshot reference, descriptor payload or lease is kept.
const maxCheckpointProjections = 64

type checkpointProjectionKey struct {
	result  uint64
	kind    string
	variant uint64 // selected after result, for multiple images of one base
}

type checkpointProjection struct {
	bundle, layer digest.Digest
	size          int64
	workspace     *workspaceImageProjection
}

// Weak facts about an image this process wrote. snapshot is an identity for
// an ancestry check, not authority to open an arbitrary root. layers holds
// only plain (type, digest, size) descriptors emitted by workspaceImageLayer.
// Neither the previous manifest nor these facts are inputs to restore.
type workspaceImageProjection struct {
	pinned   uint64
	snapshot string
	selected string
	layers   []oci.Descriptor
}

type checkpointProjections map[checkpointProjectionKey]checkpointProjection

type checkpointSaveMemo struct {
	name        string
	revision    digest.Digest
	projections checkpointProjections
}

func projectionKey(obj dagql.AnyObjectResult, kind string) checkpointProjectionKey {
	id, err := obj.ID()
	if err != nil || id == nil {
		return checkpointProjectionKey{}
	}
	return checkpointProjectionKey{result: id.EngineResultID(), kind: kind}
}

func (m checkpointProjections) record(k checkpointProjectionKey, p checkpointProjection) {
	if k.result != 0 && m != nil && len(m) < maxCheckpointProjections {
		m[k] = p
	}
}

// Multiple workspaces in a cut may share an agent and base. Offer all their
// matching selections, not just the last one frozen. The caller looks up a
// candidate by exact snapshot ID while walking the current snapshot's parents.
func (m checkpointProjections) workspaceCandidates(key checkpointProjectionKey, pinned uint64, selected string, base oci.Descriptor) map[string]*workspaceImageProjection {
	out := map[string]*workspaceImageProjection{}
	for k, p := range m {
		v := p.workspace
		if k.result != key.result || k.kind != key.kind || v == nil || v.pinned != pinned || v.selected != selected || v.layers[0].Digest != base.Digest {
			continue
		}
		// Distinct Directory results can represent one snapshot. Any is
		// authoritative; prefer the shortest chain that preserves it.
		if old := out[v.snapshot]; old == nil || len(v.layers) < len(old.layers) {
			out[v.snapshot] = v
		}
	}
	return out
}

// The caller has verified the previous revision via Store.Load. Lost/stale
// updates between concurrent writers only cause misses; Commit still CASes.
func (ars *AgentRuntimes) previousProjections(name string, rev digest.Digest) checkpointProjections {
	ars.mu.Lock()
	defer ars.mu.Unlock()
	m := ars.checkpointMemo
	if rev == "" || m.name != name || m.revision != rev {
		return nil
	}
	return m.projections // immutable after successful publication
}

func (ars *AgentRuntimes) rememberProjections(name string, rev digest.Digest, w *CheckpointSnapshotWriter) {
	// Even if an adapter abandoned a candidate, remember only parts included
	// in the complete receipt that Commit just verified.
	for k, p := range w.next {
		if p.workspace != nil {
			for _, d := range p.workspace.layers {
				if !w.required[d.Digest] {
					delete(w.next, k)
					break
				}
			}
		} else if !w.required[p.layer] || (p.bundle != "" && !w.required[p.bundle]) {
			delete(w.next, k)
		}
	}
	ars.mu.Lock()
	ars.checkpointMemo = checkpointSaveMemo{name, rev, w.next}
	ars.mu.Unlock()
	w.next = nil
}

// This projection is only the normalized uncompressed base working-tree tar.
// The caller checks the selected Directory's authority before lookup and
// includes the returned digest in required just as for a newly written base.
func (w *CheckpointSnapshotWriter) cachedWorkspaceBase(dir dagql.ObjectResult[*Directory]) (oci.Descriptor, bool) {
	k := projectionKey(dir, "workspace-base")
	// Several workspaces in one cut can share this exact base. Reuse its
	// completed local put (or earlier verified hit) before consulting history.
	p, ok := w.next[k]
	if !ok || !w.required[p.layer] {
		p, ok = w.previous[k]
		if !ok {
			return oci.Descriptor{}, false
		}
		w.next.record(k, p)
	}
	return oci.Descriptor{MediaType: oci.MediaTypeImageLayer, Digest: p.layer, Size: p.size}, true
}

func (w *CheckpointSnapshotWriter) rememberWorkspaceBase(dir dagql.ObjectResult[*Directory], d oci.Descriptor) {
	if d.MediaType == oci.MediaTypeImageLayer && d.Size >= 0 && len(d.Annotations) == 0 && len(d.Data) == 0 && len(d.URLs) == 0 && d.ArtifactType == "" && d.Platform == nil {
		w.next.record(projectionKey(dir, "workspace-base"), checkpointProjection{layer: d.Digest, size: d.Size})
	}
}
