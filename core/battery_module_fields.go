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

// Private Dang fields (let) are SDK state, absent from the GraphQL schema.
// These layouts go with the content pins in batteryDangPins, not with a type
// name from the caller's workspace. The checkpoint cannot supply a layout.
var batteryDangLayouts = map[string]map[string]map[string]string{
	"editor":    {"Editor": {"todos": "[]TODO"}},
	"staff":     {"Staff": {"agents": "map:Agent", "plumbing": "[]String", "chiefPrompt": "String", "workerPrompt": "String"}, "StaffPeers": {"me": "Agent"}},
	"committer": {"Committer": {"savedWorkspaces": "map:Workspace", "rebaseOrigin": "?Workspace", "rebaseRemaining": "[]String", "rebaseStopped": "String", "rebaseStoppedHead": "String", "rebaseOnto": "String", "rebaseOntoSha": "String", "rebaseOldHead": "String", "rebaseBranch": "String", "plumbing": "[]String", "readOnlyMode": "Boolean", "searchWindow": "Int", "messageLines": "Int", "maxFiles": "Int", "replayBound": "Int", "systemPrompt": "String"}},
}

type batteryDangReference func(context.Context, string, any) (any, error)

// Use a distinct Go type so the old generic attachment path for *private*
// strings doesn't try to decode an opaque string as a live engine handle.
// At the SDK JSON boundary this is still just a string.
type batteryDangString string

func batteryDangFields(ctx context.Context, module, typ string, fields map[string]any, ref batteryDangReference) (map[string]any, error) {
	layout, ok := batteryDangLayouts[module][typ]
	if !ok {
		return nil, fmt.Errorf("unrecognized tool class %s.%s", module, typ)
	}
	return batteryDangRecord(ctx, layout, fields, ref)
}

func batteryDangRecord(ctx context.Context, layout map[string]string, fields map[string]any, ref batteryDangReference) (map[string]any, error) {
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
		v, err := batteryDangValue(ctx, typ, fields[key], ref)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", key, err)
		}
		out[key] = v
	}
	return out, nil
}

func batteryDangValue(ctx context.Context, t string, v any, ref batteryDangReference) (any, error) {
	if inner, optional := strings.CutPrefix(t, "?"); optional {
		if v == nil {
			return nil, nil
		}
		return batteryDangValue(ctx, inner, v, ref)
	}
	if inner, list := strings.CutPrefix(t, "[]"); list {
		if items, ok := v.([]any); ok {
			out := make([]any, len(items))
			for i, x := range items {
				var err error
				out[i], err = batteryDangValue(ctx, inner, x, ref)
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
				x, err := batteryDangValue(ctx, inner, entries[k], ref)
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
			return batteryDangString(x), nil
		case batteryDangString:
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
			return batteryDangRecord(ctx, map[string]string{"description": "String", "status": "TODOStatus"}, fields, ref)
		}
	case "TODOStatus":
		switch v {
		case "PENDING", "IN_PROGRESS", "DONE", batteryDangString("PENDING"), batteryDangString("IN_PROGRESS"), batteryDangString("DONE"):
			return v, nil
		}
	case "Agent", "Workspace":
		return ref(ctx, t, v)
	}
	return nil, fmt.Errorf("invalid stored value (%T) for %s", v, t)
}

func (w *BatteryWriter) encodeDangRef(ctx context.Context, t string, v any) (any, error) {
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
		return BatteryAgentHandle(ctx, id)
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
	return w.put(ctx, obj)
}

func (r *BatteryReader) decodeDangRef(ctx context.Context, t string, v any) (any, error) {
	key, ok := v.(string)
	if !ok || key == "" {
		return nil, fmt.Errorf("expected %s checkpoint reference", t)
	}
	if t == "Agent" {
		id, err := BatteryAgentID(ctx, key)
		if err != nil {
			return nil, err
		}
		if id == nil || !id.IsHandle() || id.Type().NamedType() != t {
			return nil, fmt.Errorf("staged agent %q has no typed handle", key)
		}
		return r.srv.Load(ctx, id)
	}
	obj, err := r.get(ctx, key)
	if err != nil {
		return nil, err
	}
	if obj == nil || obj.Type().Name() != t {
		return nil, fmt.Errorf("slot %q is not %s", key, t)
	}
	return obj, nil
}
