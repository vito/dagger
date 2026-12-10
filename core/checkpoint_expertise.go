package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/dagger/dagger/core/artifact"
	"github.com/dagger/dagger/dagql"
	"github.com/iancoleman/strcase"
)

// No recipe, pattern, absolute address or workspace configuration is a source
// of executable code. These are the only direct roles in the pinned tools.
func checkpointRole(owner, uri string) (field string, ok bool) {
	switch uri {
	case "dag://editor/agent":
		return "agent", owner == "editor"
	case "dag://committer/agent":
		return "agent", owner == "committer"
	case "dag://committer/readonly":
		return "readonly", owner == "committer"
	case "dag://staff/agent":
		return "agent", owner == "staff"
	case "dag://staff/worker":
		return "worker", owner == "staff"
	default:
		return "", false
	}
}

type checkpointExpertise struct {
	Module           *checkpointDangModule `json:"module"`
	URI              string                `json:"uri"`                     // exact module-qualified path, relative to its captured workspace
	Identity         string                `json:"identity"`                // must match the actual reconstructed entry
	TypeDimension    string                `json:"typeDimension,omitempty"` // workspace-local display name, never used to select code
	Workspace        snapshotEdge          `json:"workspace,omitempty"`
	ContextWorkspace snapshotEdge          `json:"contextWorkspace,omitempty"`
	Receiver         snapshotEdge          `json:"receiver,omitempty"`
}

func (*checkpointExpertise) snapshotName() string { return "FrozenExpertise" }

func (p *checkpointExpertise) snapshotEdges(visit snapshotEdgeVisitor) error {
	if err := p.Module.snapshotEdges(visit); err != nil {
		return err
	}
	if !p.Workspace.Empty() && !p.ContextWorkspace.Empty() {
		return fmt.Errorf("ambiguous expertise workspace")
	}
	for _, slot := range []struct {
		edge *snapshotEdge
		want string
	}{{&p.Workspace, "Workspace"}, {&p.ContextWorkspace, "Workspace"}, {&p.Receiver, strcase.ToCamel(p.Module.Name)}} {
		if !slot.edge.Empty() {
			if err := visit(slot.edge, slot.want); err != nil {
				return err
			}
		}
	}
	return nil
}

func describeCheckpointExpertise(e *Expertise) (*checkpointExpertise, error) {
	if e == nil || e.Artifact == nil || e.Artifact.Node == nil {
		return nil, fmt.Errorf("expertise has no module tree")
	}
	a := e.Artifact
	n := a.Node
	r := n.Parent
	// Only main-object methods, never a collection item, dependency of an
	// installed module, workspace-main shorthand, or filtered execution view.
	if r == nil || r.Parent == nil || r.Parent.Parent != nil || r.Parent.Module.Self() != nil || r.Parent.RootValue != nil || r.Parent.Type.Self() != nil || r.WorkspaceMain || n.RootValue != nil || a.View != nil || a.LoadFailure != nil {
		return nil, fmt.Errorf("unsupported expertise scope")
	}
	mod := n.OriginalModule.Self()
	if mod == nil || r.Module.Self() != mod || r.OriginalModule.Self() != mod || n.Module.Self() != mod || a.ModuleName != mod.Name() || r.Name != mod.Name() || !slices.Equal(a.Path, n.CLIPath()) {
		return nil, fmt.Errorf("unsupported expertise provenance")
	}
	uri := "dag://" + r.Name + "/" + n.Name
	if !checkpointSegment.MatchString(r.Name) || !checkpointSegment.MatchString(n.Name) {
		return nil, fmt.Errorf("unsupported expertise role %q", uri)
	}
	for _, node := range []*ModTreeNode{r, n} {
		if node.CollectionDimension != nil || node.CollectionKey != nil || len(node.LegacyBatchKeys) != 0 {
			return nil, fmt.Errorf("unsupported collection expertise")
		}
	}
	for _, key := range a.DimensionKeys {
		if key == nil || !artifact.IsStaticDimension(key.Dimension) {
			return nil, fmt.Errorf("unsupported expertise dimension")
		}
	}
	if _, err := NewExpertise(a); err != nil {
		return nil, err
	}
	main, ok := mod.mainObjectTypeDefResult()
	if !ok || main.Self() == nil || r.ObjectType() == nil || r.ObjectType().Name != main.Self().ToType().Name() {
		return nil, fmt.Errorf("expertise is not on its owner's main object")
	}
	if val := r.RootValue; val != nil {
		v, ok := dagql.UnwrapAs[*ModuleObject](val)
		if !ok || v.Module.Self() != mod || val.Type().Name() != r.ObjectType().Name || v.ArtifactView != nil || v.CollectionBase != nil {
			return nil, fmt.Errorf("unsupported expertise receiver")
		}
	}
	if a.Workspace.Self() != nil && a.ContextWorkspace.Self() != nil {
		return nil, fmt.Errorf("ambiguous expertise workspace")
	}
	id, err := e.Identity()
	if err != nil {
		return nil, err
	}
	return &checkpointExpertise{URI: uri, Identity: id, TypeDimension: a.DimensionNames["type:"+a.TypeName]}, nil
}

func (w *CheckpointSnapshotWriter) expertise(ctx context.Context, obj dagql.ObjectResult[*Expertise]) (dagql.AnyObjectResult, error) {
	e := obj.Self()
	p, err := describeCheckpointExpertise(e)
	if err != nil {
		return nil, err
	}
	a := e.Artifact
	p.Module, err = w.describeModule(ctx, a.Node.OriginalModule)
	if err != nil {
		return nil, err
	}
	if a.Workspace.Self() != nil {
		p.Workspace, err = w.edge(ctx, a.Workspace)
	} else if a.ContextWorkspace.Self() != nil {
		p.ContextWorkspace, err = w.edge(ctx, a.ContextWorkspace)
	}
	if err != nil {
		return nil, err
	}
	if v := a.Node.Parent.RootValue; v != nil {
		p.Receiver, err = w.edge(ctx, v)
		if err != nil {
			return nil, err
		}
	}
	return freezePayload(ctx, w, p)
}

func (p *checkpointExpertise) checkedField() (string, error) {
	if p == nil || p.Module == nil || p.Identity == "" || (!p.Workspace.Empty() && !p.ContextWorkspace.Empty()) {
		return "", fmt.Errorf("invalid expertise descriptor")
	}
	if p.Module.Installed != "" {
		field, ok := strings.CutPrefix(p.URI, "dag://"+p.Module.Name+"/")
		if !ok || !checkpointSegment.MatchString(field) {
			return "", fmt.Errorf("invalid installed module role %q", p.URI)
		}
		return field, nil
	}
	field, ok := checkpointRole(p.Module.Name, p.URI)
	if !ok {
		return "", fmt.Errorf("unsupported expertise role %q for %q", p.URI, p.Module.Name)
	}
	return field, nil
}

func (r *CheckpointSnapshotReader) expertise(ctx context.Context, p *checkpointExpertise) (dagql.ObjectResult[*Expertise], error) {
	var zero dagql.ObjectResult[*Expertise]
	field, err := p.checkedField()
	if err != nil {
		return zero, err
	}
	mod, err := r.pinnedDangModule(ctx, p.Module)
	if err != nil {
		return zero, err
	}
	if mod.Self() == nil || mod.Self().Name() != p.Module.Name {
		return zero, fmt.Errorf("expertise module mismatch")
	}
	// Schema metadata only, from the verified module plus core. No workspace
	// discovery, constructor evaluation, module transport or role invocation.
	var receiver dagql.AnyObjectResult
	if !p.Receiver.Empty() {
		v, err := r.value(ctx, p.Receiver)
		if err != nil {
			return zero, err
		}
		if v == nil {
			return zero, fmt.Errorf("missing expertise receiver")
		}
		o, ok := dagql.UnwrapAs[*ModuleObject](v)
		// The receiver's schema belongs to its own rebuilt module. Its handle
		// may differ, but its code and authority-bearing origin must match.
		if !ok || o == nil || o.Module.Self() == nil || o.Module.Self().Name() != p.Module.Name || o.ArtifactView != nil || o.CollectionBase != nil {
			return zero, fmt.Errorf("expertise receiver provenance mismatch")
		}
		src := o.Module.Self().GetSource()
		if p.Module.Installed != "" {
			if o.Module.Self() != mod.Self() {
				return zero, fmt.Errorf("expertise receiver is from another installed module")
			}
		} else if src == nil || !p.Module.matchesOrigin(src.Git) {
			return zero, fmt.Errorf("expertise receiver pin mismatch")
		}
		mod, receiver = o.Module, v
	}
	root, err := NewModTree(ctx, mod)
	if err != nil {
		return zero, err
	}
	if receiver != nil && receiver.Type().Name() != root.ObjectType().Name {
		return zero, fmt.Errorf("expertise receiver is not its module's main object")
	}
	root.Name, root.Parent, root.RootValue = mod.Self().Name(), &ModTreeNode{}, receiver
	entry, err := checkpointExpertiseFromRoot(ctx, root, field, p.Identity, p.TypeDimension)
	if err != nil {
		return zero, err
	}
	edge := p.Workspace
	if edge.Empty() {
		edge = p.ContextWorkspace
	}
	if !edge.Empty() {
		ws, err := thawEdge[*Workspace](ctx, r, edge)
		if err != nil {
			return zero, err
		}
		if !p.Workspace.Empty() {
			entry.Artifact.Workspace = ws
		} else {
			entry.Artifact.ContextWorkspace = ws
		}
	}
	return checkpointAttach(ctx, r.srv, entry)
}

func checkpointExpertiseFromRoot(ctx context.Context, root *ModTreeNode, field, identity, typeDimension string) (*Expertise, error) {
	n, err := root.Child(ctx, field)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, fmt.Errorf("pinned role %q not found", field)
	}
	n = projectArtifactNode(n)
	if n.ObjectType() == nil {
		return nil, fmt.Errorf("checkpoint role %q does not return an object", field)
	}
	a := &Artifact{ModuleName: root.Name, Path: n.CLIPath(), Node: n, TypeName: n.ObjectType().Name, Directives: n.Directives}
	if typeDimension != "" {
		a.DimensionNames = map[string]string{"type:" + a.TypeName: typeDimension}
	}
	a.setStaticDimensions()
	e, err := NewExpertise(a)
	if err != nil {
		return nil, err
	}
	id, err := e.Identity()
	if err != nil {
		return nil, err
	}
	if id != identity {
		return nil, fmt.Errorf("expertise identity changed: %q != %q", id, identity)
	}
	return e, nil
}
