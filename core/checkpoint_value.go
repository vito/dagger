package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"

	"github.com/dagger/dagger/dagql"
	"github.com/vektah/gqlparser/v2/ast"
)

// An edge is an ordinary attached payload reference. Its row number is meaningful
// only to the codec context that wrote/read it. No producer ID is serialized.
type snapshotEdge struct {
	Row   uint64 `json:"row,omitempty"`
	value dagql.AnyObjectResult
}

func (e snapshotEdge) Empty() bool { return e.Row == 0 && e.value == nil }

type snapshotPayload interface{ snapshotName() string }

// The expected logical type belongs to the operand slot, not its target.
type snapshotEdgeVisitor func(*snapshotEdge, string) error

type hasSnapshotEdges interface {
	snapshotEdges(snapshotEdgeVisitor) error
}

func walkSnapshotEdges(p snapshotPayload, visit func(*snapshotEdge) error) error {
	if v, ok := p.(hasSnapshotEdges); ok {
		return v.snapshotEdges(func(e *snapshotEdge, _ string) error { return visit(e) })
	}
	return nil
}

// Each instantiation has its own registered codec and GraphQL type, local to
// the serialization server. The projected schema is not installed in a client.
type frozen[P snapshotPayload] struct {
	State P        `json:"state"`
	Peers []string `json:"peers,omitempty"`
}

func (*frozen[P]) Type() *ast.Type {
	var p P
	return &ast.Type{NamedType: p.snapshotName(), NonNull: true}
}
func (v *frozen[P]) projected() (snapshotPayload, []string) { return v.State, v.Peers }
func (v *frozen[P]) EncodePersistedObject(_ context.Context, enc *dagql.PersistEncodeContext) (dagql.PersistedObjectEncoding, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return dagql.PersistedObjectEncoding{}, err
	}
	// Bind each declared edge through the encoder; never mutate the live value.
	refs := map[uint64]uint64{}
	err = walkSnapshotEdges(v.State, func(e *snapshotEdge) error {
		if e.Empty() {
			return nil
		}
		id, err := enc.ResultRef(e.value)
		refs[e.Row] = id
		return err
	})
	if err != nil {
		return dagql.PersistedObjectEncoding{}, err
	}
	if len(refs) > 0 {
		var cp frozen[P]
		if err := decodeSnapshotJSON(raw, &cp); err != nil {
			return dagql.PersistedObjectEncoding{}, err
		}
		err = walkSnapshotEdges(cp.State, func(e *snapshotEdge) error {
			if e.Row == 0 {
				return nil
			}
			id, ok := refs[e.Row]
			if !ok {
				return fmt.Errorf("unknown projected edge")
			}
			e.Row = id
			return nil
		})
		if err != nil {
			return dagql.PersistedObjectEncoding{}, fmt.Errorf("inconsistent projected edges: %v", err)
		}
		raw, err = json.Marshal(cp)
	}
	return dagql.PersistedObjectEncoding{JSON: raw}, err
}
func (*frozen[P]) DecodePersistedObject(ctx context.Context, dec *dagql.PersistDecodeContext, raw json.RawMessage) (dagql.Typed, error) {
	var v frozen[P]
	if err := decodeSnapshotJSON(raw, &v); err != nil {
		return nil, err
	}
	if isNilSnapshot(v.State) {
		return nil, fmt.Errorf("empty snapshot payload")
	}
	err := walkSnapshotEdges(v.State, func(e *snapshotEdge) error {
		if e.Empty() {
			return nil
		}
		r, err := dec.ResultRef(ctx, e.Row)
		if err != nil {
			return err
		}
		o, ok := r.(dagql.AnyObjectResult)
		if !ok {
			return fmt.Errorf("expected projected object, got %T", r)
		}
		e.value = o
		return nil
	})
	return &v, err
}
func (v *frozen[P]) AttachDependencyResults(ctx context.Context, owner dagql.AnyResult, attach func(dagql.AnyResult) (dagql.AnyResult, error)) ([]dagql.AnyResult, error) {
	var deps []dagql.AnyResult
	err := walkSnapshotEdges(v.State, func(e *snapshotEdge) error {
		if e.Empty() {
			return nil
		}
		if e.value == nil {
			return fmt.Errorf("detached projected edge")
		}
		r, err := attach(e.value)
		if err == nil {
			deps = append(deps, r)
		}
		return err
	})
	return deps, err
}
func (*frozen[P]) VisitPersistedReferences(v dagql.PersistedPayloadVisit, visit dagql.PersistedRefVisitor) (json.RawMessage, error) {
	if len(v.SnapshotLinks) != 0 {
		return nil, fmt.Errorf("unexpected projected snapshot link")
	}
	var p frozen[P]
	if err := decodeSnapshotJSON(v.Payload, &p); err != nil {
		return nil, err
	}
	if isNilSnapshot(p.State) {
		return nil, fmt.Errorf("missing snapshot state")
	}
	if err := checkSnapshotPeers(p.State, p.Peers); err != nil {
		return nil, err
	}
	i := 0
	changed := false
	err := walkSnapshotEdges(p.State, func(e *snapshotEdge) error {
		idx := i
		i++
		c, err := dagql.VisitPersistedRow(visit, dagql.PersistedRefChild, v.Path.Field("state").Index(idx), &e.Row)
		changed = changed || c
		return err
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return v.Payload, nil
	}
	return json.Marshal(p)
}

var snapshotClasses = map[string]func(*dagql.Server){}
var snapshotStates = map[string]func(json.RawMessage) (snapshotPayload, []string, error){}

func registerFrozen[P snapshotPayload]() {
	var v *frozen[P]
	name := v.Type().Name()
	dagql.RegisterPersistedObjectFamily(dagql.PersistedObjectFamily{Name: "core.checkpoint." + name, Typed: v, Visitor: v})
	snapshotClasses[name] = func(s *dagql.Server) { s.InstallObject(dagql.NewClass[*frozen[P]](s)) }
	snapshotStates[name] = func(raw json.RawMessage) (snapshotPayload, []string, error) {
		var f frozen[P]
		err := decodeSnapshotJSON(raw, &f)
		return f.State, f.Peers, err
	}
}
func snapshotPolicy(typeName, family string, _ json.RawMessage) error {
	if _, ok := snapshotClasses[typeName]; !ok || family != "core.checkpoint."+typeName {
		return fmt.Errorf("unsupported checkpoint codec %s/%s", typeName, family)
	}
	return nil
}
func freezePayload[P snapshotPayload](ctx context.Context, w *CheckpointSnapshotWriter, p P) (dagql.AnyObjectResult, error) {
	peers, _ := ctx.Value(snapshotPeersKey{}).([]string)
	if w.graphCache != nil {
		ctx = dagql.ContextWithCache(ctx, w.graphCache)
	}
	v, err := checkpointAttach(ctx, w.frozen, &frozen[P]{State: p, Peers: peers})
	return v, err
}

type snapshotPeersKey struct{}

func isNilSnapshot(p snapshotPayload) bool { return p == nil || reflect.ValueOf(p).IsNil() }

func decodeSnapshotJSON(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("checkpoint: trailing input")
	}
	return nil
}

// A live peer ID in a projected semantic field must correspond to authority
// on the original row. Decoding cannot grant a capability just by naming it.
func checkSnapshotPeers(p snapshotPayload, peers []string) error {
	if v, ok := p.(interface{ snapshotPeerHandles() []string }); ok {
		for _, h := range v.snapshotPeerHandles() {
			if h == "" || !slices.Contains(peers, h) {
				return fmt.Errorf("checkpoint: undeclared peer reference")
			}
		}
	}
	return nil
}
