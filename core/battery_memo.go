package core

import (
	"github.com/dagger/dagger/dagql"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

// One previous save, including across names. Numeric result IDs aren't reused
// within the engine cache; they aren't meaningful on disk or across sessions.
// Keep only digests and sizes, never a result, descriptor payload or lease.
const maxBatteryProjections = 64

type batteryProjectionKey struct {
	result uint64
	kind   string
}

type batteryProjection struct {
	bundle, layer digest.Digest
	size          int64
}

type batteryProjections map[batteryProjectionKey]batteryProjection

type batterySaveMemo struct {
	name        string
	revision    digest.Digest
	projections batteryProjections
}

func projectionKey(obj dagql.AnyObjectResult, kind string) batteryProjectionKey {
	id, err := obj.ID()
	if err != nil || id == nil {
		return batteryProjectionKey{}
	}
	return batteryProjectionKey{id.EngineResultID(), kind}
}

func (m batteryProjections) record(k batteryProjectionKey, p batteryProjection) {
	if k.result != 0 && m != nil && len(m) < maxBatteryProjections {
		m[k] = p
	}
}

// The caller has verified the previous revision via Store.Load. Lost/stale
// updates between concurrent writers only cause misses; Commit still CASes.
func (ars *AgentRuntimes) previousProjections(name string, rev digest.Digest) batteryProjections {
	ars.mu.Lock()
	defer ars.mu.Unlock()
	m := ars.batteryMemo
	if rev == "" || m.name != name || m.revision != rev {
		return nil
	}
	return m.projections // immutable after successful publication
}

func (ars *AgentRuntimes) rememberProjections(name string, rev digest.Digest, w *BatteryWriter) {
	// Even if an adapter abandoned a candidate, remember only parts included
	// in the complete receipt that Commit just verified.
	for k, p := range w.next {
		if !w.required[p.layer] || (p.bundle != "" && !w.required[p.bundle]) {
			delete(w.next, k)
		}
	}
	ars.mu.Lock()
	ars.batteryMemo = batterySaveMemo{name, rev, w.next}
	ars.mu.Unlock()
	w.next = nil
}

// This projection is only the normalized uncompressed base working-tree tar.
// The caller checks the selected Directory's authority before lookup and
// includes the returned digest in required just as for a newly written base.
func (w *BatteryWriter) cachedWorkspaceBase(dir dagql.ObjectResult[*Directory]) (oci.Descriptor, bool) {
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

func (w *BatteryWriter) rememberWorkspaceBase(dir dagql.ObjectResult[*Directory], d oci.Descriptor) {
	if d.MediaType == oci.MediaTypeImageLayer && d.Size >= 0 && len(d.Annotations) == 0 && len(d.Data) == 0 && len(d.URLs) == 0 && d.ArtifactType == "" && d.Platform == nil {
		w.next.record(projectionKey(dir, "workspace-base"), batteryProjection{layer: d.Digest, size: d.Size})
	}
}
