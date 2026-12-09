package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
	"github.com/opencontainers/go-digest"
)

// A destination binding is not part of the transferable checkpoint format.
// Only the private, main-client automatic checkpoint path sets this key.
type installedCheckpointKey struct{}

func withInstalledCheckpointModules(ctx context.Context) context.Context {
	return context.WithValue(ctx, installedCheckpointKey{}, true)
}

func acceptsInstalledModules(ctx context.Context) bool {
	ok, _ := ctx.Value(installedCheckpointKey{}).(bool)
	return ok
}

var checkpointSegment = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

func (d *checkpointDangModule) validateInstalled() error {
	if d == nil || !checkpointSegment.MatchString(d.Name) || digest.Digest(d.Installed).Validate() != nil || d.Commit != "" || d.Ref != "" || d.Clone != "" || d.Version != "" || d.Selector != 0 || !d.Manifest.Empty() || !d.Program.Empty() {
		return errors.New("invalid installed checkpoint module descriptor")
	}
	return nil
}

func (d *checkpointDangModule) validate(ctx context.Context) error {
	if d != nil && d.Installed != "" {
		if !acceptsInstalledModules(ctx) {
			return errors.New("installed checkpoint module requires a local destination workspace")
		}
		return d.validateInstalled()
	}
	_, err := d.checkedPin()
	return err
}

// Use the engine's effective code identity (includes SDK versions, source
// context and dependencies), definition, and the distinct authority-bearing
// source origin. Never serialize a module recipe, user settings or SDK runtime.
func describeInstalledModule(ctx context.Context, mod dagql.ObjectResult[*Module]) (*checkpointDangModule, error) {
	m := mod.Self()
	if m == nil || !checkpointSegment.MatchString(m.Name()) || !m.Definition.Valid || m.Definition.Value.Self() == nil {
		return nil, errors.New("missing installed module definition")
	}
	src := m.GetSource()
	if src == nil || src.SDK == nil || src.SDK.Source != "dang" || src.SDK.Debug || src.Entrypoint != nil || src.Kind != ModuleSourceKindGit || src.Git == nil || src.Git.Commit == "" || !m.ContextSource.Valid || m.ContextSource.Value.Self() != src {
		return nil, fmt.Errorf("unsupported source or context for installed module %q", m.Name())
	}
	implementation, err := src.SourceImplementationDigest(ctx)
	if err != nil {
		return nil, fmt.Errorf("checkpoint module %q implementation: %w", m.Name(), err)
	}
	definition, err := m.Definition.Value.ContentPreferredDigest(ctx)
	if err != nil {
		return nil, fmt.Errorf("checkpoint module %q definition: %w", m.Name(), err)
	}
	g := src.Git
	b, err := json.Marshal([]any{m.Name(), m.OriginalName, implementation, definition, m.AsModuleVariantDigest, src.SDK, g.CloneRef, g.Symbolic, g.Commit, g.Ref, g.Selector, g.Version})
	if err != nil {
		return nil, err
	}
	return &checkpointDangModule{Name: m.Name(), Installed: digest.FromBytes(b).String()}, nil
}

// Per-cut only. Never retain loaded modules or a workspace in the writer's
// cross-cut memo, which survives until the retiring session disconnects.
type checkpointModuleSet struct {
	modules     *InstalledWorkspaceModules
	descriptors map[*Module]*checkpointDangModule
}

func (s *checkpointModuleSet) describe(ctx context.Context, m dagql.ObjectResult[*Module]) (*checkpointDangModule, error) {
	if d := s.descriptors[m.Self()]; d != nil {
		return d, nil
	}
	d, err := describeInstalledModule(ctx, m)
	if err != nil {
		return nil, err
	}
	if s.descriptors == nil {
		s.descriptors = make(map[*Module]*checkpointDangModule)
	}
	s.descriptors[m.Self()] = d
	return d, nil
}

func (s *checkpointModuleSet) resolve(ctx context.Context, srv *dagql.Server, opening *checkpointOpeningCheckout, d *checkpointDangModule) (zero dagql.ObjectResult[*Module], _ error) {
	if err := d.validate(ctx); err != nil {
		return zero, err
	}
	if s.modules == nil {
		// Exactly the workspace selection used by normal `dagger agent`.
		// Inputs come from the destination client, never the receipt. Discover
		// definitions, not artifact values, constructors, or @agent methods.
		ws, err := opening.snapshot(ctx, srv)
		if err != nil {
			return zero, fmt.Errorf("snapshot destination workspace for checkpoint tools: %w", err)
		}
		installed, err := LoadWorkspaceModules(dagql.ContextWithServer(ctx, srv), ws)
		if err != nil {
			return zero, fmt.Errorf("discover destination checkpoint tools: %w", err)
		}
		s.modules = installed
	}
	for _, mod := range s.modules.Loaded {
		if mod.Self().Name() != d.Name {
			continue
		}
		got, err := s.describe(ctx, mod)
		if err != nil {
			return zero, err
		}
		if got.Installed != d.Installed {
			return zero, fmt.Errorf("installed module %q changed since checkpoint (%s != %s)", d.Name, got.Installed, d.Installed)
		}
		return mod, nil
	}
	for _, f := range s.modules.Failures {
		if f.Name == d.Name {
			return zero, fmt.Errorf("destination module %q failed to load: %s", d.Name, f.Message)
		}
	}
	return zero, fmt.Errorf("checkpoint module %q is not installed in the destination workspace", d.Name)
}

// Most Dang private state is plain SDK JSON (including nested records/maps,
// e.g. Context's blocks). Accept data, not JSON-marshallable Go objects. A
// raw call ID in an unknown slot could be an SDK reference: never guess its
// intent, carry it across sessions, or evaluate it. The specialized reference
// slots below have their own declared edges and registry authorization.
func checkpointPlainValue(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, int, int64, float64, json.Number:
		return v, nil
	case checkpointDangString:
		return checkpointPlainValue(string(x))
	case string:
		var id call.ID
		if id.Decode(x) == nil && id.Type() != nil {
			return nil, errors.New("opaque object ID in checkpoint module state")
		}
		return x, nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			y, err := checkpointPlainValue(item)
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", i, err)
			}
			out[i] = y
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			if _, err := checkpointPlainValue(k); err != nil {
				return nil, fmt.Errorf("invalid module state map key: %w", err)
			}
			if k == collectionBaseField {
				return nil, errors.New("unsupported collection base in module state")
			}
			y, err := checkpointPlainValue(item)
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", k, err)
			}
			out[k] = y
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported checkpoint module state %T", v)
	}
}

func (d *checkpointDangModule) fields(ctx context.Context, typ string, fields map[string]any, ref checkpointDangReference) (map[string]any, error) {
	if d.Installed == "" || checkpointDangLayouts[d.Name][typ] != nil {
		return checkpointDangFields(ctx, d.Name, typ, fields, ref)
	}
	plain, err := checkpointPlainValue(fields)
	if err != nil {
		return nil, err
	}
	return plain.(map[string]any), nil
}
