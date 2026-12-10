package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/opencontainers/go-digest"
)

// The publication is deliberately not a serialization of the registry or a
// second object dictionary. Its sole graph root is a verified native bundle.
type checkpointImage struct {
	Version int           `json:"version"`
	Graph   digest.Digest `json:"graph"`
}

const maxCheckpointGraphBytes = 64 << 20

// Marks an ordinary nonportable resource refusal, not a missing or invalid
// agent reference, unsettled cache entry or other checkpoint failure.
var errCheckpointSessionResource = errors.New("needs nonportable session resources")

func recordingCheckpointStore(ctx context.Context, q *Query) (*agentcheckpoint.Store, error) {
	if err := q.RequireMainClient(ctx); err != nil {
		return nil, err
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if md.InertAttachables {
		return nil, fmt.Errorf("checkpoint: inert client")
	}
	p := os.Getenv("_DAGGER_RECORDING_CHECKPOINT_DIR")
	if !filepath.IsAbs(p) || p == "/" {
		return nil, fmt.Errorf("checkpoint: disabled; isolated engine volume required")
	}
	return OpenCheckpointStore(filepath.Join(p, "checkpoints"))
}
func frozenSchema(ctx context.Context, q *Query) (*dagql.Server, error) {
	s, err := dagql.NewServer(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(snapshotClasses)) {
		if _, ok := s.ObjectType(name); ok {
			return nil, fmt.Errorf("snapshot type collision: %s", name)
		}
		snapshotClasses[name](s)
	}
	return s, nil
}
func SaveRecordingCheckpoint(ctx context.Context, q *Query, name string) (string, error) {
	store, err := recordingCheckpointStore(ctx, q)
	if err != nil {
		return "", err
	}
	prev, _, err := store.Load(ctx, name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return saveCheckpointSnapshot(ctx, q, store, name, prev)
}

// prev is the caller's compare-and-swap expectation. In particular, an
// automatic writer never adopts a revision written by another session.
func saveCheckpointSnapshot(ctx context.Context, q *Query, store *agentcheckpoint.Store, name string, prev digest.Digest) (string, error) {
	ars, err := q.Agents(ctx)
	if err != nil {
		return "", err
	}
	var rotationClient string
	if strict, _ := ctx.Value(rotationCutKey{}).(bool); strict {
		md, err := engine.ClientMetadataFromContext(ctx)
		if err != nil || md == nil || md.ClientID == "" {
			return "", errors.New("rotation needs main client metadata")
		}
		rotationClient = md.ClientID
	}
	cut, tips, err := ars.checkpointCutFor(rotationClient)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errCheckpointCutUnavailable, err)
	}
	srv, err := CurrentDagqlServer(ctx)
	if err != nil {
		return "", err
	}
	graph, err := dagql.NewCache(ctx, "", nil, nil)
	if err != nil {
		return "", err
	}
	defer graph.Close(context.WithoutCancel(ctx))
	graphCtx := dagql.ContextWithCache(ctx, graph)
	s, err := frozenSchema(graphCtx, q)
	if err != nil {
		return "", err
	}
	w := &CheckpointSnapshotWriter{previous: ars.previousProjections(name, prev), next: checkpointProjections{}, graphCache: graph, srv: srv, frozen: s, store: store, required: map[digest.Digest]bool{}, seen: map[uint64]snapshotEdge{}, visiting: map[uint64]bool{}}
	if acceptsInstalledModules(ctx) {
		w.opening = new(checkpointOpeningCheckout)
		w.opening.slots = map[string]string{}
		w.installed.credentialSettings = w.opening.slots
		for _, tip := range tips {
			m := tip.conversation.Self().mcp
			if m == nil {
				continue
			}
			for _, b := range m.boundTools {
				if slot, _ := sourceCheckpointSlot(ctx, b.object); slot != nil {
					o, _ := dagql.UnwrapAs[*ModuleObject](b.object)
					w.opening.slots[o.Module.Self().Name()] = slot.Setting
				}
			}
		}
	}
	p, err := freezeCheckpointCut(cut, tips, func(slot string, l dagql.AnyObjectResult) (snapshotEdge, error) {
		w.agentHandle = slot
		return w.edge(ctx, l)
	})
	if err != nil {
		return "", err
	}
	root, err := freezePayload(ctx, w, p)
	if err != nil {
		return "", err
	}
	bundle, err := graph.ExportMaterializedGraph(graphCtx, root, snapshotPolicy)
	if err != nil {
		return "", fmt.Errorf("capture checkpoint graph: %w", err)
	}
	wire, err := json.Marshal(bundle)
	if err != nil {
		return "", err
	}
	if len(wire) > maxCheckpointGraphBytes {
		return "", fmt.Errorf("checkpoint graph exceeds %d bytes", maxCheckpointGraphBytes)
	}
	d, err := store.PutBlob(ctx, bytes.NewReader(wire))
	if err != nil {
		return "", err
	}
	w.required[d] = true
	manifest, err := json.Marshal(checkpointImage{Version: 2, Graph: d})
	if err != nil {
		return "", err
	}
	rev, err := store.Commit(ctx, name, prev, manifest, slices.Sorted(maps.Keys(w.required)))
	if err == nil {
		ars.rememberProjections(name, rev, w)
	}
	return rev.String(), err
}
func LoadRecordingCheckpoint(ctx context.Context, q *Query, name string) (string, error) {
	store, err := recordingCheckpointStore(ctx, q)
	if err != nil {
		return "", err
	}
	return loadCheckpointSnapshot(ctx, q, store, name, "", false)
}

func loadCheckpointSnapshot(ctx context.Context, q *Query, store *agentcheckpoint.Store, name string, revision digest.Digest, automatic bool) (string, error) {
	rev, data, blobs, err := store.LoadScoped(ctx, name)
	if err != nil {
		if automatic && revision == "" && errors.Is(err, os.ErrNotExist) {
			// Only LoadScoped's missing head is a miss. A missing backing
			// input during reconstruction must not trigger a legacy fallback.
			return "", nil
		}
		return "", err
	}
	if revision != "" && revision != rev {
		return "", fmt.Errorf("%w: expected parked receipt %s, got %s", agentcheckpoint.ErrConflict, revision, rev)
	}
	var img checkpointImage
	if err = decodeSnapshotJSON(data, &img); err != nil {
		return "", err
	}
	if img.Version != 2 || img.Graph.Validate() != nil {
		return "", fmt.Errorf("checkpoint: invalid snapshot manifest version/digest")
	}
	wire, err := readCheckpointBlob(ctx, blobs, img.Graph)
	if err != nil {
		return "", err
	}
	srv, err := CurrentDagqlServer(ctx)
	if err != nil {
		return "", err
	}
	graph, err := dagql.NewCache(ctx, "", nil, nil)
	if err != nil {
		return "", err
	}
	defer graph.Close(context.WithoutCancel(ctx))
	graphCtx := dagql.ContextWithCache(ctx, graph)
	s, err := frozenSchema(graphCtx, q)
	if err != nil {
		return "", err
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return "", err
	}
	res, err := graph.ImportMaterializedGraph(graphCtx, s, md.SessionID, wire, img.Graph, snapshotPolicy)
	if err != nil {
		return "", fmt.Errorf("import checkpoint graph: %w", err)
	}
	root, ok := dagql.UnwrapAs[*frozen[*checkpointRoster]](res)
	if !ok || root.State == nil || len(root.Peers) != 0 {
		return "", fmt.Errorf("checkpoint graph must root at a roster")
	}
	r := &CheckpointSnapshotReader{srv: srv, store: blobs, seen: map[uint64]dagql.AnyObjectResult{}}
	var base checkpointBase
	if automatic {
		r.opening = new(checkpointOpeningCheckout)
		base = checkpointBase{name, rev}
		if err = r.prepareCredentialSlots(ctx, root.State); err != nil {
			return "", err
		}
	}
	err = restoreCheckpointAgents(ctx, root.State, base, func(ctx context.Context, e snapshotEdge) (dagql.ObjectResult[*LLM], error) {
		return thawEdge[*LLM](ctx, r, e)
	}, func(ctx context.Context, e snapshotEdge) (dagql.ObjectResult[*Workspace], error) {
		return thawEdge[*Workspace](ctx, r, e)
	})
	return rev.String(), err
}

// Projection is a domain operation: freeze the approved state of the live
// value, not its producer or dependency closure. dagql handles relocation
// and wire sharing between the resulting immutable typed values.
func (w *CheckpointSnapshotWriter) edge(ctx context.Context, o dagql.AnyObjectResult) (snapshotEdge, error) {
	var empty snapshotEdge
	if o == nil {
		return empty, fmt.Errorf("nil checkpoint value")
	}
	// Only the roster tips have verified source routes. Reject a nested
	// LLM (possibly inside a tool's state) even if its row was seen.
	if strict, _ := ctx.Value(rotationCutKey{}).(bool); strict && len(w.visiting) != 0 {
		if _, llm := o.(dagql.ObjectResult[*LLM]); llm {
			return empty, errors.New("rotation cannot verify a bound conversation route")
		}
	}
	id, err := o.ID()
	if err != nil {
		return empty, err
	}
	key := id.EngineResultID()
	if key == 0 {
		return empty, fmt.Errorf("detached checkpoint value")
	}
	if e, ok := w.seen[key]; ok {
		return e, nil
	}
	if w.visiting[key] {
		return empty, fmt.Errorf("cyclic checkpoint state: %s", o.Type().Name())
	}
	w.visiting[key] = true
	defer delete(w.visiting, key)
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return empty, err
	}
	reqs, err := cache.RequiredSessionResources(ctx, o)
	if err != nil {
		return empty, err
	}
	var peers []string
	var nonportable []dagql.SessionResourceHandle
	for _, req := range reqs {
		p := strings.SplitN(string(req), ":", 3)
		if p[0] != "agent-reference" {
			nonportable = append(nonportable, req)
			continue
		}
		if len(p) != 3 || p[1] == "" || p[2] == "" || strings.Contains(p[2], ":") {
			return empty, fmt.Errorf("checkpoint: malformed agent resource on %s", o.Type().Name())
		}
		q, err := CurrentQuery(ctx)
		if err != nil {
			return empty, err
		}
		ars, err := q.Agents(ctx)
		if err != nil {
			return empty, err
		}
		ars.mu.Lock()
		known := ars.incarnation == p[1] && ars.entries[p[2]] != nil
		ars.mu.Unlock()
		if !known {
			return empty, fmt.Errorf("checkpoint: foreign agent resource on %s", o.Type().Name())
		}
		peers = append(peers, p[2])
	}
	if len(nonportable) != 0 && !mappedCheckpointResource(ctx, o, nonportable) {
		if tip, ok := o.(dagql.ObjectResult[*LLM]); ok {
			if tool := tip.Self().checkpointToolHoldingSecret(nonportable); tool != "" {
				return empty, fmt.Errorf("checkpoint: LLM %w: bound tool %s retains a Secret", errCheckpointSessionResource, tool)
			}
		}
		return empty, fmt.Errorf("checkpoint: %s %w", o.Type().Name(), errCheckpointSessionResource)
	}
	slices.Sort(peers)
	ctx = context.WithValue(ctx, snapshotPeersKey{}, peers)
	var v dagql.AnyObjectResult
	switch x := o.(type) {
	case dagql.ObjectResult[*LLM]:
		v, err = w.conversation(ctx, x)
	case dagql.ObjectResult[*Workspace]:
		v, err = w.workspace(ctx, x)
	case dagql.ObjectResult[*GitRef]:
		v, err = w.gitRef(ctx, x)
	case dagql.ObjectResult[*Expertise]:
		v, err = w.expertise(ctx, x)
	case dagql.ObjectResult[*Changeset]:
		v, err = w.changeset(ctx, x)
	case dagql.ObjectResult[*Directory], dagql.ObjectResult[*File]:
		v, err = w.filesystemOrSelection(ctx, o, reqs...)
	default:
		if _, ok := dagql.UnwrapAs[*ModuleObject](o); !ok {
			return empty, fmt.Errorf("unsupported checkpoint value %s", o.Type().Name())
		}
		v, err = w.moduleObject(ctx, o)
	}
	if err != nil {
		return empty, fmt.Errorf("freeze %s: %w", o.Type().Name(), err)
	}
	ref, err := v.ID()
	if err != nil {
		return empty, err
	}
	e := snapshotEdge{Row: ref.EngineResultID(), value: v}
	// The same row may also back an eager workspace or an SDK context.
	// A lazy direct binding isn't its general-purpose materialized value.
	if _, selection := dagql.UnwrapAs[*frozen[*checkpointSelection]](v); !selection {
		w.seen[key] = e
	}
	return e, nil
}
func (r *CheckpointSnapshotReader) value(ctx context.Context, e snapshotEdge) (dagql.AnyObjectResult, error) {
	if e.value == nil {
		return nil, fmt.Errorf("missing checkpoint edge")
	}
	id, err := e.value.ID()
	if err != nil {
		return nil, err
	}
	key := id.EngineResultID()
	if o, ok := r.seen[key]; ok {
		return o, nil
	}
	v, ok := e.value.Unwrap().(interface {
		projected() (snapshotPayload, []string)
	})
	if !ok {
		return nil, fmt.Errorf("unexpected checkpoint value %s", e.value.Type().Name())
	}
	state, peers := v.projected()
	var o dagql.AnyObjectResult
	switch p := state.(type) {
	case *checkpointWorkspace:
		o, err = r.workspace(ctx, p)
	case *checkpointGitRef:
		o, err = r.gitRef(ctx, p)
	case *checkpointChangeset:
		o, err = r.changeset(ctx, p)
	case *checkpointSelection:
		o, err = r.selection(ctx, p)
	case *checkpointFilesystem:
		o, err = r.filesystem(ctx, p)
	case *checkpointExpertise:
		o, err = r.expertise(ctx, p)
	case *checkpointDangObject:
		o, err = r.moduleObject(ctx, p)
	case *checkpointConversation:
		o, err = r.conversation(ctx, p)
	default:
		return nil, fmt.Errorf("unsupported checkpoint state %T", p)
	}
	if err != nil {
		return nil, err
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, err
	}
	for _, h := range peers {
		id, err := CheckpointAgentID(ctx, h)
		if err != nil {
			return nil, err
		}
		peer, err := r.srv.Load(ctx, id)
		if err != nil {
			return nil, err
		}
		if err = cache.AddExplicitDependency(ctx, o, peer, "restored checkpoint capability"); err != nil {
			return nil, err
		}
	}
	r.seen[key] = o
	return o, nil
}

// Check the logical type before invoking an adapter that opens files or a
// pinned module. A malformed edge isn't a request to instantiate its target.
func (r *CheckpointSnapshotReader) valueOfType(ctx context.Context, e snapshotEdge, want string) (dagql.AnyObjectResult, error) {
	if e.value == nil {
		return nil, fmt.Errorf("missing checkpoint edge to %s", want)
	}
	v, ok := e.value.Unwrap().(interface {
		projected() (snapshotPayload, []string)
	})
	if !ok {
		return nil, fmt.Errorf("invalid checkpoint edge to %s", want)
	}
	p, _ := v.projected()
	got := snapshotLogicalType(p)
	if want == "" || got != want {
		return nil, fmt.Errorf("checkpoint edge expects %q, got %q", want, got)
	}
	return r.value(ctx, e)
}

func snapshotLogicalType(p snapshotPayload) string {
	var got string
	switch s := p.(type) {
	case *checkpointConversation:
		got = "LLM"
	case *checkpointDangObject:
		got = s.Type
	case *checkpointExpertise:
		got = "Expertise"
	case *checkpointSelection:
		got = s.Kind
	case *checkpointFilesystem:
		got = s.Kind
	case *checkpointGitRef:
		got = "GitRef"
	case *checkpointWorkspace:
		got = "Workspace"
	case *checkpointChangeset:
		got = "Changeset"
	}
	return got
}
func thawEdge[T dagql.Typed](ctx context.Context, r *CheckpointSnapshotReader, e snapshotEdge) (out dagql.ObjectResult[T], err error) {
	var want T
	v, err := r.valueOfType(ctx, e, want.Type().Name())
	if err != nil {
		return out, err
	}
	out, ok := v.(dagql.ObjectResult[T])
	if !ok {
		return out, fmt.Errorf("checkpoint edge expected %T, got %s", out, v.Type().Name())
	}
	return out, nil
}
func (*checkpointRoster) snapshotName() string { return "FrozenRoster" }
func (p *checkpointRoster) snapshotEdges(visit snapshotEdgeVisitor) error {
	for i := range p.Agents {
		if edge := p.Agents[i].Baseline; edge != nil {
			if err := visit(edge, "Workspace"); err != nil {
				return err
			}
		}
		if err := visit(&p.Agents[i].Conversation, "LLM"); err != nil {
			return err
		}
	}
	return nil
}
func init() {
	registerFrozen[*checkpointRoster]()
	registerFrozen[*checkpointConversation]()
	registerFrozen[*checkpointChangeset]()
	registerFrozen[*checkpointWorkspace]()
	registerFrozen[*checkpointGitRef]()
	registerFrozen[*checkpointDangObject]()
	registerFrozen[*checkpointExpertise]()
	registerFrozen[*checkpointFilesystem]()
	registerFrozen[*checkpointSelection]()
}
