package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
)

// storeState takes the already layout-checked, detached map returned by
// checkpointDangFields. Move the two Workspace-bearing fields out of SDK JSON;
// their positions are fixed by this pin, not by the strings in the value.
func (p *checkpointDangObject) storeState(fields map[string]any) error {
	if p.Module.Name == "committer" && p.Type == "Committer" {
		saved, ok := fields["savedWorkspaces"].(map[string]any)
		if !ok {
			return fmt.Errorf("missing saved workspaces")
		}
		ws := &checkpointCommitterWorkspaces{Saved: make(map[string]*snapshotEdge, len(saved))}
		for k, val := range saved {
			edge, ok := val.(snapshotEdge)
			if !ok || edge.Empty() {
				return fmt.Errorf("saved workspace %q missing projected edge", k)
			}
			ws.Saved[k] = &edge
		}
		if origin := fields["rebaseOrigin"]; origin != nil {
			edge, ok := origin.(snapshotEdge)
			if !ok || edge.Empty() {
				return fmt.Errorf("rebase origin missing projected edge")
			}
			ws.Origin = edge
		}
		p.Workspaces = ws
		delete(fields, "savedWorkspaces")
		delete(fields, "rebaseOrigin")
	}
	p.Fields = fields
	return nil
}

func (p *checkpointDangObject) loadState() (map[string]any, error) {
	fields := maps.Clone(p.Fields) // don't mutate the immutable projection
	if fields == nil {
		return nil, fmt.Errorf("missing module state")
	}
	if (p.Module.Name == "committer" && p.Type == "Committer") != (p.Workspaces != nil) {
		return nil, fmt.Errorf("wrong workspace state for %s.%s", p.Module.Name, p.Type)
	}
	if ws := p.Workspaces; ws != nil {
		for _, k := range []string{"savedWorkspaces", "rebaseOrigin"} {
			if _, ok := fields[k]; ok {
				return nil, fmt.Errorf("unexpected workspace field %q in SDK JSON", k)
			}
		}
		if ws.Saved == nil {
			return nil, fmt.Errorf("missing saved workspaces")
		}
		saved := make(map[string]any, len(ws.Saved))
		for k, e := range ws.Saved {
			if e == nil || e.Empty() {
				return nil, fmt.Errorf("empty saved workspace edge for %q", k)
			}
			saved[k] = *e
		}
		fields["savedWorkspaces"] = saved
		fields["rebaseOrigin"] = nil
		if !ws.Origin.Empty() {
			fields["rebaseOrigin"] = ws.Origin
		}
	}
	return fields, nil
}

// Logical references are capability requirements, not graph children. Only
// these two positions in the pinned Staff implementation can contain them.
// The reader separately validates each field's exact SDK representation.
func (p *checkpointDangObject) snapshotPeerHandles() []string {
	if p.Module == nil || p.Module.Name != "staff" {
		return nil
	}
	switch p.Type {
	case "StaffPeers":
		h, _ := p.Fields["me"].(string)
		return []string{h}
	case "Staff":
		agents, _ := p.Fields["agents"].(map[string]any)
		hs := make([]string, 0, len(agents))
		for _, v := range agents {
			h, _ := v.(string)
			hs = append(hs, h)
		}
		slices.Sort(hs)
		return slices.Compact(hs)
	default:
		return nil
	}
}

func (d *checkpointDangModule) snapshotEdges(visit snapshotEdgeVisitor) error {
	if d != nil && d.Installed != "" {
		if err := d.validateInstalled(); err != nil {
			return err
		}
		if d.Captured != nil {
			for i := range d.Captured.Sources {
				if ws := &d.Captured.Sources[i].Workspace; !ws.Empty() {
					if err := visit(ws, "Workspace"); err != nil {
						return err
					}
				}
				if err := visit(&d.Captured.Sources[i].Context, "Directory"); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if d == nil || d.Manifest.Empty() || d.Program.Empty() {
		return fmt.Errorf("missing pinned module files")
	}
	if err := visit(&d.Manifest, "File"); err != nil {
		return err
	}
	return visit(&d.Program, "File")
}

func (p *checkpointDangObject) snapshotEdges(visit snapshotEdgeVisitor) error {
	if err := p.Module.snapshotEdges(visit); err != nil {
		return err
	}
	if ws := p.Workspaces; ws != nil {
		for _, k := range slices.Sorted(maps.Keys(ws.Saved)) {
			e := ws.Saved[k]
			if e == nil || e.Empty() {
				return fmt.Errorf("missing edge for saved workspace %q", k)
			}
			if err := visit(e, "Workspace"); err != nil {
				return err
			}
		}
		if !ws.Origin.Empty() {
			return visit(&ws.Origin, "Workspace")
		}
	}
	return nil
}

// Private Dang fields (let) are SDK state, absent from the GraphQL schema.
// These layouts go with the content pins in checkpointDangPins, not with a type
// name from the caller's workspace. The checkpoint cannot supply a layout.
var checkpointDangLayouts = map[string]map[string]map[string]string{
	"editor":    {"Editor": {"todos": "[]TODO"}},
	"staff":     {"Staff": {"agents": "map:Agent", "plumbing": "[]String", "chiefPrompt": "String", "workerPrompt": "String"}, "StaffPeers": {"me": "Agent"}},
	"committer": {"Committer": {"savedWorkspaces": "map:Workspace", "rebaseOrigin": "?Workspace", "rebaseRemaining": "[]String", "rebaseStopped": "String", "rebaseStoppedHead": "String", "rebaseOnto": "String", "rebaseOntoSha": "String", "rebaseOldHead": "String", "rebaseBranch": "String", "plumbing": "[]String", "readOnlyMode": "Boolean", "searchWindow": "Int", "messageLines": "Int", "maxFiles": "Int", "replayBound": "Int", "systemPrompt": "String"}},
}

type checkpointDangReference func(context.Context, string, any) (any, error)

// Use a distinct Go type so the old generic attachment path for *private*
// strings doesn't try to decode an opaque string as a live engine handle.
// At the SDK JSON boundary this is still just a string.
type checkpointDangString string

func checkpointDangFields(ctx context.Context, module, typ string, fields map[string]any, ref checkpointDangReference) (map[string]any, error) {
	layout, ok := checkpointDangLayouts[module][typ]
	if !ok {
		return nil, fmt.Errorf("unrecognized tool class %s.%s", module, typ)
	}
	return checkpointDangRecord(ctx, layout, fields, ref)
}

func checkpointDangRecord(ctx context.Context, layout map[string]string, fields map[string]any, ref checkpointDangReference) (map[string]any, error) {
	if fields == nil {
		return nil, fmt.Errorf("missing module state")
	}
	out := make(map[string]any, len(fields))
	for _, key := range slices.Sorted(maps.Keys(layout)) {
		if _, ok := fields[key]; !ok {
			return nil, fmt.Errorf("missing module state field %q", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		typ, ok := layout[key]
		if !ok {
			return nil, fmt.Errorf("undeclared stored field %q", key)
		}
		v, err := checkpointDangValue(ctx, typ, fields[key], ref)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", key, err)
		}
		out[key] = v
	}
	return out, nil
}

func checkpointDangValue(ctx context.Context, t string, v any, ref checkpointDangReference) (any, error) {
	if inner, optional := strings.CutPrefix(t, "?"); optional {
		if v == nil {
			return nil, nil
		}
		return checkpointDangValue(ctx, inner, v, ref)
	}
	if inner, list := strings.CutPrefix(t, "[]"); list {
		if items, ok := v.([]any); ok {
			out := make([]any, len(items))
			for i, x := range items {
				var err error
				out[i], err = checkpointDangValue(ctx, inner, x, ref)
				if err != nil {
					return nil, fmt.Errorf("item %d: %w", i, err)
				}
			}
			return out, nil
		}
	}
	if inner, isMap := strings.CutPrefix(t, "map:"); isMap {
		if entries, ok := v.(map[string]any); ok {
			out := make(map[string]any, len(entries))
			for _, k := range slices.Sorted(maps.Keys(entries)) {
				if k == collectionBaseField {
					return nil, fmt.Errorf("reserved map key %q", k)
				}
				x, err := checkpointDangValue(ctx, inner, entries[k], ref)
				if err != nil {
					return nil, fmt.Errorf("key %s: %w", k, err)
				}
				out[k] = x
			}
			return out, nil
		}
	}
	switch t {
	case "String":
		switch x := v.(type) {
		case string:
			return checkpointDangString(x), nil
		case checkpointDangString:
			return x, nil
		}
	case "Boolean":
		if _, ok := v.(bool); ok {
			return v, nil
		}
	case "Int":
		switch x := v.(type) {
		case int, int64:
			return x, nil
		case json.Number:
			return x.Int64()
		}
	case "TODO":
		if fields, ok := v.(map[string]any); ok {
			return checkpointDangRecord(ctx, map[string]string{"description": "String", "status": "TODOStatus"}, fields, ref)
		}
	case "TODOStatus":
		switch v {
		case "PENDING", "IN_PROGRESS", "DONE", checkpointDangString("PENDING"), checkpointDangString("IN_PROGRESS"), checkpointDangString("DONE"):
			return v, nil
		}
	case "Agent", "Workspace":
		return ref(ctx, t, v)
	}
	return nil, fmt.Errorf("invalid stored value (%T) for %s", v, t)
}

func (w *CheckpointSnapshotWriter) encodeDangRef(ctx context.Context, t string, v any) (any, error) {
	var id *call.ID
	var err error
	switch x := v.(type) {
	case dagql.IDable:
		id, err = x.ID()
	case *call.ID:
		id = x
	case string:
		id = new(call.ID)
		err = id.Decode(x)
	default:
		return nil, fmt.Errorf("expected attached %s, got %T", t, v)
	}
	if err != nil {
		return nil, err
	}
	if id == nil || id.Type() == nil || id.Type().NamedType() != t {
		return nil, fmt.Errorf("expected typed %s ID", t)
	}
	if t == "Agent" {
		return CheckpointAgentHandle(ctx, id)
	}
	if !id.IsHandle() {
		return nil, fmt.Errorf("expected live %s handle", t)
	}
	obj, ok := v.(dagql.AnyObjectResult)
	if !ok {
		obj, err = w.srv.Load(ctx, id)
		if err != nil {
			return nil, err
		}
	}
	if obj.Type().Name() != t {
		return nil, fmt.Errorf("handle resolved to %s, not %s", obj.Type().Name(), t)
	}
	return w.edge(ctx, obj)
}

func (r *CheckpointSnapshotReader) decodeDangRef(ctx context.Context, t string, v any) (any, error) {
	if t == "Agent" {
		key, ok := v.(string)
		if !ok || key == "" {
			return nil, fmt.Errorf("expected logical Agent reference")
		}
		id, err := CheckpointAgentID(ctx, key)
		if err != nil {
			return nil, err
		}
		if id == nil || !id.IsHandle() || id.Type().NamedType() != t {
			return nil, fmt.Errorf("staged agent %q has no typed handle", key)
		}
		return r.srv.Load(ctx, id)
	}
	edge, ok := v.(snapshotEdge)
	if t != "Workspace" || !ok || edge.Empty() {
		return nil, fmt.Errorf("expected Workspace edge, got %T", v)
	}
	return thawEdge[*Workspace](ctx, r, edge)
}
