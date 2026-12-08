package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"

	"github.com/dagger/dagger/core/artifact"
	"github.com/dagger/dagger/dagql"
)

// No recipe, pattern, absolute address or workspace configuration is a source
// of executable code. These are the only direct roles in the pinned tools.
func batteryRole(owner, uri string) (field string, ok bool) {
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

type batteryExpertise struct {
	Module           *batteryDangModule `json:"module"`
	URI              string             `json:"uri"`                     // exact module-qualified path, relative to its captured workspace
	Identity         string             `json:"identity"`                // must match the actual reconstructed entry
	TypeDimension    string             `json:"typeDimension,omitempty"` // workspace-local display name, never used to select code
	Workspace        string             `json:"workspace,omitempty"`
	ContextWorkspace string             `json:"contextWorkspace,omitempty"`
	Receiver         string             `json:"receiver,omitempty"`
}

func describeBatteryExpertise(e *Expertise) (*batteryExpertise, error) {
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
	if mod == nil || r.Module.Self() != mod || r.OriginalModule.Self() != mod || n.Module.Self() != mod || a.ModuleName != mod.Name() || r.Name != mod.Name() || !slices.Equal(a.Path, []string{r.Name, n.Name}) {
		return nil, fmt.Errorf("unsupported expertise provenance")
	}
	uri := "dag://" + r.Name + "/" + n.Name
	if _, ok := batteryRole(mod.Name(), uri); !ok {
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
	return &batteryExpertise{URI: uri, Identity: id, TypeDimension: a.DimensionNames["type:"+a.TypeName]}, nil
}

func (w *BatteryWriter) expertise(ctx context.Context, obj dagql.ObjectResult[*Expertise]) (json.RawMessage, error) {
	e := obj.Self()
	p, err := describeBatteryExpertise(e)
	if err != nil {
		return nil, err
	}
	a := e.Artifact
	p.Module, err = w.pinnedDangModule(ctx, a.Node.OriginalModule)
	if err != nil {
		return nil, err
	}
	if a.Workspace.Self() != nil {
		p.Workspace, err = w.put(ctx, a.Workspace)
	} else if a.ContextWorkspace.Self() != nil {
		p.ContextWorkspace, err = w.put(ctx, a.ContextWorkspace)
	}
	if err != nil {
		return nil, err
	}
	if v := a.Node.Parent.RootValue; v != nil {
		p.Receiver, err = w.put(ctx, v)
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(p)
}

func (r *BatteryReader) expertise(ctx context.Context, raw json.RawMessage) (dagql.ObjectResult[*Expertise], error) {
	var zero dagql.ObjectResult[*Expertise]
	var p batteryExpertise
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return zero, err
	}
	if dec.Decode(new(any)) != io.EOF || p.Module == nil || p.Identity == "" || (p.Workspace != "" && p.ContextWorkspace != "") {
		return zero, fmt.Errorf("invalid expertise descriptor")
	}
	field, ok := batteryRole(p.Module.Name, p.URI)
	if !ok {
		return zero, fmt.Errorf("unsupported expertise role %q for %q", p.URI, p.Module.Name)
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
	if p.Receiver != "" {
		v, err := r.get(ctx, p.Receiver)
		if err != nil {
			return zero, err
		}
		if v == nil {
			return zero, fmt.Errorf("missing expertise receiver")
		}
		o, ok := dagql.UnwrapAs[*ModuleObject](v)
		// Module-object slots are restored by the same exact pinned codec. A
		// new result per slot need not have the very same engine handle.
		if !ok || o == nil || o.Module.Self() == nil || o.Module.Self().Name() != p.Module.Name || o.ArtifactView != nil || o.CollectionBase != nil {
			return zero, fmt.Errorf("expertise receiver provenance mismatch")
		}
		src := o.Module.Self().GetSource()
		if src == nil || src.Git == nil || src.Git.Commit != p.Module.Commit {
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
	entry, err := batteryExpertiseFromRoot(ctx, root, field, p.Identity, p.TypeDimension)
	if err != nil {
		return zero, err
	}
	slot := p.Workspace
	if slot == "" {
		slot = p.ContextWorkspace
	}
	if slot != "" {
		v, err := r.get(ctx, slot)
		if err != nil {
			return zero, err
		}
		ws, ok := v.(dagql.ObjectResult[*Workspace])
		if !ok || ws.Self() == nil {
			return zero, fmt.Errorf("expertise workspace slot is not a Workspace")
		}
		if p.Workspace != "" {
			entry.Artifact.Workspace = ws
		} else {
			entry.Artifact.ContextWorkspace = ws
		}
	}
	return batteryAttach(ctx, r.srv, entry)
}

func batteryExpertiseFromRoot(ctx context.Context, root *ModTreeNode, field, identity, typeDimension string) (*Expertise, error) {
	n, err := root.Child(ctx, field)
	if err != nil {
		return nil, err
	}
	if n == nil {
		return nil, fmt.Errorf("pinned role %q not found", field)
	}
	n = projectArtifactNode(n)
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
