package dagql

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"time"

	"github.com/opencontainers/go-digest"
)

// MaterializedGraphPolicy admits an exact concrete type, codec family and
// payload. A nil payload asks whether its live encoder may run. Registration
// alone is never permission. The caller must audit the admitted codecs: the
// value must be immutable, all references must be reported by its visitor,
// and decode must need only its payload and declared ResultRefs. A visitor
// cannot prove that arbitrary Go code is inert or that bytes contain no
// secrets. Policy must not retain or mutate its input.
type MaterializedGraphPolicy func(typeName, family string, payload json.RawMessage) error

// A materialized graph has no recorded calls, not even a root recipe. It is
// deliberately not mergeable as evidence that any call returned a value.
// Locally a typed result needs a frame; supply a new synthetic name, never a
// producer or a digest derived from local row numbers.
func materializedFrame(typeName, name string) *ResultCall {
	return &ResultCall{Kind: ResultCallKindSynthetic, SyntheticOp: name, Type: &ResultCallType{NamedType: typeName, NonNull: true}}
}

func graphChild(ref *PersistedRef) error {
	if ref.Kind != PersistedRefChild || ref.RecipeID != nil || ref.ResultID == 0 || ref.Role != "" || ref.RefKey != "" {
		return fmt.Errorf("materialized graph: %s is not a child row", ref.Path)
	}
	return nil
}

// validateMaterializedGraph verifies that the dependency table is *exactly*
// the set of references declared by the payloads, not an extra source of
// edges. Sender numbers on this wire are ordinals, never local handles.
func validateMaterializedGraph(b ValueBundle, approve MaterializedGraphPolicy) ([]uint64, error) {
	if approve == nil || b.Version != ValueBundleVersion || len(b.Roots) != 1 || b.Roots[0].ExpiresAtUnix != 0 || len(b.Outputs)+len(b.Calls)+len(b.Layers)+len(b.Addresses) != 0 || b.SenderCache != "" {
		return nil, errors.New("materialized graph: expected a single standalone root")
	}
	rows := make(bundleRows, len(b.Values)+1)
	for i := range b.Values {
		v := &b.Values[i]
		r := v.Record
		env := r.Envelope
		id := uint64(i + 1)
		if uint64(v.Ordinal) != id || v.SenderNumber != id || r.ResultID != id || v.Held != "" || v.Parts != nil || v.SenderReplacements != 0 || v.SenderStamp != 0 || v.ExpiresAtUnix != 0 || r.Call != nil || len(r.SnapshotLinks) != 0 {
			return nil, fmt.Errorf("materialized graph: non-standalone row %d", id)
		}
		if env.Kind != persistedResultKindObject || env.Imported || env.PersistDeclined || env.BoundSession != "" || env.SessionResourceHandle != "" || len(env.StoredParts)+len(env.PendingOffers) != 0 || env.Run != nil || env.RunRan != 0 {
			return nil, fmt.Errorf("materialized graph: row %d is not an inert object", id)
		}
		if err := approve(env.TypeName, env.ObjectCodec, env.ObjectJSON); err != nil {
			return nil, err
		}
		// Reuse record validation under the declared type without accepting a call
		// from the wire. No producer is installed or consulted.
		r.Call = materializedFrame(env.TypeName, "materialized")
		direct, err := validateTransferRecordContent(r, v.DependencyIDs)
		if err != nil {
			return nil, err
		}
		outputs, err := mapTransferredOutputs(r)
		if err != nil {
			return nil, err
		}
		if len(outputs) != 0 {
			return nil, fmt.Errorf("materialized graph: row %d declares output parts", id)
		}
		seen := map[uint64]bool{}
		_, _, err = visitEncodedPayloadReferences(r, func(ref *PersistedRef) error {
			if err := graphChild(ref); err != nil {
				return err
			}
			if !direct[ref.ResultID] {
				return fmt.Errorf("materialized graph: undeclared dependency %d at %s", ref.ResultID, ref.Path)
			}
			seen[ref.ResultID] = true
			return nil
		})
		if err != nil {
			return nil, err
		}
		if len(seen) != len(direct) {
			return nil, fmt.Errorf("materialized graph: extra dependency of %d", id)
		}
		rows[id] = v
	}
	return bundleClosure(b, rows, nil)
}

// CheckMaterializedGraph validates a bundle's standalone root closure using
// the same typed reference visitors and structural checks as import. It does
// not decode or publish any results.
func CheckMaterializedGraph(bundle ValueBundle, approve MaterializedGraphPolicy) error {
	_, err := validateMaterializedGraph(bundle, approve)
	return err
}

// graphExportIDs checks object references by pointer, not just local number:
// numbers from two caches may coincide. Pre-encoded references reported by a
// visitor additionally have to be owned edges of the row naming them.
type graphExportIDs struct{ cache *Cache }

// Check the caller's view before reducing it to a row number. In
// particular, Result[Typed] of an absent value has no Type to ask.
func checkGraphView(r AnyResult) error {
	if v := reflect.ValueOf(r); v.IsValid() && !(v.Kind() == reflect.Pointer && v.IsNil()) && r.cacheSharedResult() != nil {
		if obj, ok := r.Unwrap().(PersistedObject); ok && obj != nil {
			if t := obj.Type(); t != nil && t.NonNull && t.Elem == nil {
				return nil
			}
		}
	}
	return errors.New("materialized graph: expected a concrete non-null object")
}

func (g graphExportIDs) PersistedResultID(r AnyResult) (uint64, error) {
	if err := checkGraphView(r); err != nil {
		return 0, err
	}
	id, err := g.cache.PersistedResultID(r)
	if err != nil {
		return 0, err
	}
	g.cache.egraphMu.RLock()
	defer g.cache.egraphMu.RUnlock()
	if g.cache.resultsByID[sharedResultID(id)] != r.cacheSharedResult() {
		return 0, errors.New("materialized graph: foreign reference")
	}
	return id, nil
}

type graphRevision struct{ transfer, deps, resources uint64 }

func (c *Cache) graphRevisionLocked(row *sharedResult) (graphRevision, error) {
	if row == nil || row.id == 0 || c.resultsByID[row.id] != row || row.attachmentState() != resultAttachmentClean || row.persistDeclined || row.boundSession != "" || row.sessionResourceHandle != "" || row.requiredSessionResources != nil && !row.requiredSessionResources.Empty() || row.expiresAtUnix != 0 {
		return graphRevision{}, errors.New("materialized graph: detached, scoped, expiring or unavailable result")
	}
	return graphRevision{row.transferRevision, row.dependencyOwnershipRevision, row.requiredSessionResourcesGen.Load()}, nil
}

// ExportMaterializedGraph exports a caller-owned, already materialized
// concrete object. Only the registered payload visitor selects edges; a
// selected reference must already be owned by that row. Receiver, argument
// and other provenance edges provide no reason to export another row.
func (c *Cache) ExportMaterializedGraph(ctx context.Context, root AnyResult, approve MaterializedGraphPolicy) (ValueBundle, error) {
	if root == nil || approve == nil {
		return ValueBundle{}, errors.New("materialized graph: missing root or policy")
	}
	if err := checkGraphView(root); err != nil {
		return ValueBundle{}, err
	}
	op, err := c.beginCacheOperation()
	if err != nil {
		return ValueBundle{}, err
	}
	defer op.finish(false)
	rows := []*sharedResult{root.cacheSharedResult()}
	ord := map[*sharedResult]uint64{rows[0]: 1}
	revs := map[*sharedResult]graphRevision{}
	b := ValueBundle{Version: ValueBundleVersion, Roots: []TransferredRoot{{Ordinal: 1}}}
	for i := 0; i < len(rows); i++ {
		row := rows[i]
		c.egraphMu.RLock()
		rev, err := c.graphRevisionLocked(row)
		if err == nil && i == 0 {
			err = c.checkRequirementClosureLocked(row)
		}
		c.egraphMu.RUnlock()
		if err != nil {
			return ValueBundle{}, err
		}
		revs[row] = rev
		r, err := c.materializedRecord(ctx, row, approve)
		if err != nil {
			return ValueBundle{}, err
		}
		id := uint64(i + 1)
		seen := map[uint64]bool{}
		var deps []uint64
		r.Envelope, _, err = visitEncodedPayloadReferences(r, func(ref *PersistedRef) error {
			if err := graphChild(ref); err != nil {
				return err
			}
			childID := sharedResultID(ref.ResultID)
			c.egraphMu.RLock()
			child := c.resultsByID[childID]
			owned := row.deps.has(childID)
			c.egraphMu.RUnlock()
			if child == nil || !owned {
				return fmt.Errorf("materialized graph: reference %s is not an owned child", ref.Path)
			}
			n := ord[child]
			if n == 0 {
				rows = append(rows, child)
				n = uint64(len(rows))
				ord[child] = n
			}
			ref.ResultID = n
			if !seen[n] {
				deps = append(deps, n)
				seen[n] = true
			}
			return nil
		})
		if err != nil {
			return ValueBundle{}, err
		}
		// json.Marshal of the completed bundle compacts and HTML-escapes raw
		// JSON. Apply policy to the bytes it will actually carry.
		r.Envelope.ObjectJSON, err = json.Marshal(r.Envelope.ObjectJSON)
		if err != nil {
			return ValueBundle{}, err
		}
		r.ResultID = id
		r.Envelope.ResultID = id
		b.Values = append(b.Values, TransferredValue{Ordinal: TransferOrdinal(id), SenderNumber: id, Record: r, DependencyIDs: deps})
	}
	if _, err := validateMaterializedGraph(b, approve); err != nil {
		return ValueBundle{}, err
	}
	c.egraphMu.RLock()
	defer c.egraphMu.RUnlock()
	for row, old := range revs {
		rev, err := c.graphRevisionLocked(row)
		if err != nil || rev != old {
			return ValueBundle{}, fmt.Errorf("%w: materialized graph changed during capture", ErrPersistStateNotReady)
		}
	}
	if err := c.checkRequirementClosureLocked(rows[0]); err != nil {
		return ValueBundle{}, err
	}
	return b, nil
}

func (c *Cache) materializedRecord(ctx context.Context, row *sharedResult, approve MaterializedGraphPolicy) (record PersistedRecord, rerr error) {
	// Hold the row across encoding, but neither walk nor copy its frame. Restrict
	// this route to live values: it is never a reason to load a persisted body.
	held, release := c.holdRowsForCapture(ctx, []*sharedResult{row})
	defer func() { rerr = errors.Join(rerr, release()) }()
	_, err := held[0].run(func(imported bool, offers []PersistedPartOffer, v *capturedRowRevision) error {
		p := row.loadPayloadState()
		v.payload = p
		if imported || len(offers) != 0 || !p.hasValue || p.self == nil || p.persistedEnvelope != nil || p.snapshotLinkIntent != nil || len(p.snapshotOwnerLinks) != 0 {
			return errors.New("materialized graph: expected live object without external state")
		}
		family, ok := PersistedObjectFamilyFor(p.self)
		if !ok {
			return errors.New("materialized graph: unregistered live object")
		}
		name := p.self.Type().Name()
		if !p.self.Type().NonNull || name == "Query" {
			return errors.New("materialized graph: expected concrete non-null object")
		}
		if err := approve(name, family.Name, nil); err != nil {
			return err
		}
		if err := inertGraphValue(p.self); err != nil {
			return err
		}
		// Invoke the exact approved encoder, not a nullable/list dispatch which
		// could select a different, unapproved concrete value.
		encoder, ok := p.self.(PersistedObject)
		if !ok {
			return errors.New("materialized graph: missing persisted object encoder")
		}
		enc := NewPersistEncodeContext(graphExportIDs{c}, uint64(row.id), nil)
		encoding, err := encoder.EncodePersistedObject(ctx, enc)
		if err != nil {
			return err
		}
		if len(encoding.SnapshotLinks) != 0 {
			return errors.New("materialized graph: object has backing storage")
		}
		env := PersistedResultEnvelope{Version: persistedResultEnvelopeVersion, Kind: persistedResultKindObject, TypeName: name, ObjectCodec: family.Name, ResultID: uint64(row.id), ObjectJSON: slices.Clone(encoding.JSON)}
		if err := approve(env.TypeName, env.ObjectCodec, env.ObjectJSON); err != nil {
			return err
		}
		record = PersistedRecord{ResultID: uint64(row.id), Envelope: env}
		return nil
	})
	return record, err
}

func inertGraphValue(v Typed) error {
	switch v.(type) {
	case HasLazyEvaluation, HasLazyEvaluationParts, HasPartHost, OnReleaser:
		return fmt.Errorf("materialized graph: %T has runtime state", v)
	}
	if deps, ok := v.(HasDecodedDependencyResults); ok && len(deps.DecodedDependencyResults()) != 0 {
		return fmt.Errorf("materialized graph: %T has implicit dependencies", v)
	}
	return nil
}

// ImportMaterializedGraph verifies the exact bytes against the digest from
// an independently authorized manifest. It stages all typed values and their
// relocated references before publishing the closed graph. No selector, row
// lookup, cache merge or dependency attachment hook is used to decode it.
func (c *Cache) ImportMaterializedGraph(ctx context.Context, dag *Server, sessionID string, wire []byte, expected digest.Digest, approve MaterializedGraphPolicy) (ret AnyResult, rerr error) {
	if dag == nil || sessionID == "" || digest.FromBytes(wire) != expected {
		return nil, errors.New("materialized graph: missing server, session or matching digest")
	}
	var b ValueBundle
	d := json.NewDecoder(bytes.NewReader(wire))
	d.DisallowUnknownFields()
	if err := d.Decode(&b); err != nil {
		return nil, err
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, errors.New("materialized graph: trailing input")
	}
	order, err := validateMaterializedGraph(b, approve)
	if err != nil {
		return nil, err
	}
	op, err := c.beginSessionOperation(sessionID)
	if err != nil {
		return nil, err
	}
	defer func() {
		if op.finish(rerr == nil) {
			ret = nil
			rerr = fmt.Errorf("materialized graph: %w", ErrCacheSessionReleased)
		}
	}()
	first := uint64(c.takeResultIDs(uint64(len(order))))
	local := func(i uint64) uint64 { return first + i - 1 }
	// Check every relocated payload before any typed decoder runs. Local IDs
	// can have more digits than ordinals, including for a size-limited codec.
	for _, n := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := b.Values[n-1]
		rec := row.Record
		direct := make(map[uint64]bool, len(row.DependencyIDs))
		for _, dep := range row.DependencyIDs {
			direct[dep] = true
		}
		env, _, err := visitEncodedPayloadReferences(rec, func(ref *PersistedRef) error {
			if err := graphChild(ref); err != nil {
				return err
			}
			id := local(ref.ResultID)
			if !direct[ref.ResultID] {
				return fmt.Errorf("materialized graph: missing child at %s", ref.Path)
			}
			ref.ResultID = id
			return nil
		})
		if err != nil {
			return nil, err
		}
		env.ResultID = local(n)
		if err := approve(env.TypeName, env.ObjectCodec, env.ObjectJSON); err != nil {
			return nil, err
		}
		b.Values[n-1].Record.Envelope = env
	}
	byID := make(map[uint64]AnyResult, len(order))
	nonce := rand.Text()
	for _, n := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r := b.Values[n-1]
		env := r.Record.Envelope
		direct := make(map[uint64]AnyResult, len(r.DependencyIDs))
		for _, dep := range r.DependencyIDs {
			direct[local(dep)] = byID[local(dep)]
		}
		frame := materializedFrame(env.TypeName, fmt.Sprintf("materialized_%s_%d", nonce, n))
		dec := NewPersistDecodeContext(dag, local(n), frame).WithSnapshotRoles(nil)
		dec.graphRefs = direct
		res, err := decodePersistedResultEnvelope(ctx, dec, env, true)
		if err != nil {
			return nil, err
		}
		self := res.Unwrap()
		if err := inertGraphValue(self); err != nil {
			return nil, err
		}
		family, ok := PersistedObjectFamilyFor(self)
		if !ok || family.Name != env.ObjectCodec || self.Type().Name() != env.TypeName {
			return nil, errors.New("materialized graph: decoder changed concrete type")
		}
		shared := res.cacheSharedResult()
		// A subsequent call may return this entry concurrently with another.
		// Initialize all ordinary publication metadata before either can see it.
		shared.recordType = internString(env.TypeName)
		shared.description = internString("materialized " + env.TypeName)
		shared.createdAtUnixNano = time.Now().UnixNano()
		touchSharedResultLastUsed(shared, shared.createdAtUnixNano)
		shared.payloadBytes.Store(cachePayloadBytes(self))
		shared.payloadRevision++
		shared.id = sharedResultID(local(n))
		shared.isObject = true
		shared.setObjClass(res.(AnyObjectResult).ObjectType())
		byID[local(n)] = res
	}
	root := byID[local(uint64(b.Roots[0].Ordinal))]
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.lockGraphFor(ctx, workOther)
	defer c.egraphMu.Unlock()
	c.initEgraphLocked()
	// Claim the root first, under the same lock as the entire publication. A
	// session released while we decoded must leave no registered rows.
	c.putResultLocked(root.cacheSharedResult())
	if _, _, err := c.acquireSessionResultLocked(ctx, sessionID, root.cacheSharedResult()); err != nil {
		c.deleteResultLocked(root.cacheSharedResult())
		return nil, err
	}
	for _, n := range order {
		parent := byID[local(n)].cacheSharedResult()
		c.putResultLocked(parent)
		for _, dep := range b.Values[n-1].DependencyIDs {
			child := byID[local(dep)].cacheSharedResult()
			parent.deps.add(child.id)
			parent.dependencyOwnershipRevision++
			c.rememberDependencyEdgeLocked(parent, child)
			c.incrementIncomingOwnershipLocked(ctx, child)
		}
	}
	return root, nil
}
