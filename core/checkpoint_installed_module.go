package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/dagger/dagger/core/workspace"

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

// CheckpointModuleDiscovery requires source selection independent of any
// caller-local directory that happens to be spelled like a Git address.
func CheckpointModuleDiscovery(ctx context.Context) bool { return acceptsInstalledModules(ctx) }

func acceptsInstalledModules(ctx context.Context) bool {
	ok, _ := ctx.Value(installedCheckpointKey{}).(bool)
	return ok
}

var checkpointSegment = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

func (d *checkpointDangModule) validateInstalled() error {
	if d == nil || !checkpointSegment.MatchString(d.Name) || digest.Digest(d.Installed).Validate() != nil || d.Commit != "" || d.Ref != "" || d.Clone != "" || d.Version != "" || d.Selector != 0 || !d.Manifest.Empty() || !d.Program.Empty() {
		return errors.New("invalid installed checkpoint module descriptor")
	}
	if d.Captured != nil {
		return d.Captured.validate()
	}
	return nil
}

func (d *checkpointDangModule) validate(ctx context.Context) error {
	if d != nil && (d.Installed != "" || d.Captured != nil) {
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
	return describeInstalledVariant(ctx, mod, false)
}
func describeInstalledVariant(ctx context.Context, mod dagql.ObjectResult[*Module], configured bool) (*checkpointDangModule, error) {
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
	variant := m.AsModuleVariantDigest
	if slot, _, ok := checkpointSecretSetting(m); configured && ok {
		if key, ok := checkpointCredentialVariant(m, slot); ok {
			variant = key
		}
	}
	g := src.Git
	b, err := json.Marshal([]any{m.Name(), m.OriginalName, implementation, definition, variant, src.SDK, g.CloneRef, g.Symbolic, g.Commit, g.Ref, g.Selector, g.Version})
	if err != nil {
		return nil, err
	}
	return &checkpointDangModule{Name: m.Name(), Installed: digest.FromBytes(b).String()}, nil
}

// Per-cut only. Never retain loaded modules or a workspace in the writer's
// cross-cut memo, which survives until the retiring session disconnects.
type checkpointModuleSet struct {
	credentialSettings map[string]string
	restored           map[string]dagql.ObjectResult[*Module]
	modules            *InstalledWorkspaceModules // legacy receipt only
	descriptors        map[*Module]*checkpointDangModule
}

func (s *checkpointModuleSet) describe(ctx context.Context, m dagql.ObjectResult[*Module]) (*checkpointDangModule, error) {
	if d := s.descriptors[m.Self()]; d != nil {
		return d, nil
	}
	d, err := describeInstalledVariant(ctx, m, s.credentialSettings[m.Self().Name()] != "")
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
		clientRoots := map[string]bool{}
		paths, err := checkpointConfigInputs(ctx, srv, ws.Self(), clientRoots)
		if err != nil {
			return zero, err
		}
		check, err := checkpointModuleInputCheck(ctx, ws.Self())
		if err != nil {
			return zero, err
		}
		if err := check(paths); err != nil {
			return zero, fmt.Errorf("verify opening tool configuration: %w", err)
		}
		installed, err := LoadWorkspaceModules(dagql.ContextWithServer(ctx, srv), ws)
		if err != nil {
			return zero, fmt.Errorf("discover destination checkpoint tools: %w", err)
		}
		// Definitions were loaded from the immutable opening base, never from
		// newly introduced local code. Before using any, prove its local
		// source operands (including transitive dependencies) still match it.
		seen := map[*ModuleSource]bool{}
		for _, mod := range installed.Loaded {
			if err := checkpointSourceInputs(ws.Self(), mod.Self().GetSource(), paths, seen); err != nil {
				return zero, err
			}
		}
		for src := range seen {
			if checkpointWorkspaceModule(ws.Self(), src) {
				delete(clientRoots, path.Clean(src.SourceRootSubpath))
			}
		}
		if len(clientRoots) != 0 {
			return zero, fmt.Errorf("cannot verify source closure of workspace SDK client %q", slices.Sorted(maps.Keys(clientRoots))[0])
		}
		if err := check(paths); err != nil {
			return zero, fmt.Errorf("verify opening tool sources: %w", err)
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

// Paths are derived only from the independently selected destination base.
// Check selection metadata before discovering definitions, then check local
// source trees before trusting the discovered set. A matching name or HEAD
// alone says nothing about the working tree's current module implementation.
func checkpointConfigInputs(ctx context.Context, srv *dagql.Server, ws *Workspace, clientRoots map[string]bool) (map[string]bool, error) {
	if ws == nil || !fs.ValidPath(ws.ConfigFile) {
		return nil, errors.New("checkpoint tools need an opening workspace config")
	}
	paths := map[string]bool{ws.ConfigFile: true}
	dir := path.Dir(ws.ConfigFile)
	lock := ws.LockFile
	if lock == "" {
		lock = path.Join(dir, "dagger.lock")
	}
	paths[workspace.CanonicalLockFilePath(lock)] = true
	paths[workspace.LegacyLockFilePathForCanonical(lock)] = true
	// A nearer config that didn't exist in the opening commit would change
	// which workspace the next CLI discovers.
	for p := path.Clean(ws.Cwd); ; p = path.Dir(p) {
		for _, name := range []string{"dagger.toml", "dagger.json", "dagger.lock", workspace.LegacyLockFilePath, ".env"} {
			paths[path.Join(p, name)] = true
		}
		if p == "." {
			break
		}
		if !fs.ValidPath(p) {
			return nil, errors.New("invalid opening workspace cwd")
		}
	}
	var config dagql.String
	if err := srv.Select(ctx, ws.rootfs, &config, dagql.Selector{Field: "file", Args: []dagql.NamedInput{{Name: "path", Value: dagql.String(ws.ConfigFile)}}}, dagql.Selector{Field: "contents"}); err != nil {
		return nil, err
	}
	cfg, err := workspace.ParseConfig([]byte(config))
	if err != nil {
		return nil, err
	}
	for _, clients := range workspace.ModuleScopeLocalClients(cfg, dir) {
		for _, client := range clients {
			clientRoots[path.Clean(client)] = true
		}
	}
	for _, inc := range cfg.Include {
		if !IncludeSourceIsGit(inc.Source) {
			p, err := workspace.ResolveSDKManagedPath(dir, inc.Source)
			if err != nil || !fs.ValidPath(p) {
				return nil, errors.New("checkpoint tools cannot verify an external config include")
			}
			paths[includeConfigPath(p)] = true
		}
	}
	return paths, nil
}

func checkpointModuleInputCheck(ctx context.Context, base *Workspace) (func(map[string]bool) error, error) {
	q, err := CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	live, err := q.CurrentWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	if live == nil {
		return nil, errors.New("missing opening client workspace")
	}
	if live.IsValueWorkspace() {
		return func(map[string]bool) error { return nil }, nil
	} // no independent working tree
	host, ok := live.LocalSourceHostPath()
	if !ok || host == "" {
		return nil, errors.New("missing opening checkout path")
	}
	ref, ok := base.SourceGitRef()
	if !ok || ref.Self() == nil || ref.Self().Ref == nil {
		return nil, errors.New("missing opening checkout commit")
	}
	bk, err := q.Engine(ctx)
	if err != nil {
		return nil, err
	}
	return func(paths map[string]bool) error {
		return bk.CheckGitModuleInputs(ctx, host, ref.Self().Ref.SHA, slices.Sorted(maps.Keys(paths)))
	}, nil
}

func checkpointWorkspaceModule(ws *Workspace, src *ModuleSource) bool {
	if src.Workspace.Self() != nil {
		return true
	}
	ref, ok := ws.SourceGitRef()
	return ok && src.Git != nil && ref.Self().Ref != nil && src.Git.Commit == ref.Self().Ref.SHA && workspace.NormalizeGitRemote(src.Git.CloneRef) == WorkspaceOrigin(ws)
}

func checkpointSourceInputs(ws *Workspace, src *ModuleSource, paths map[string]bool, seen map[*ModuleSource]bool) error {
	if src == nil || seen[src] {
		return nil
	}
	seen[src] = true
	if src.Kind != ModuleSourceKindGit || src.Git == nil {
		return errors.New("cannot verify non-Git source in installed checkpoint toolset")
	}
	if checkpointWorkspaceModule(ws, src) {
		// Nondefault source declarations may include workspace files outside
		// their module. If the implementation isn't bounded by these trees,
		// require a clean checkout rather than authorizing an unknown input.
		if src.Entrypoint != nil || len(src.IncludePaths) != 0 || len(src.ConfigClients) != 0 {
			paths["."] = true
		}
		if src.SDKImpl != nil {
			if sdk, ok := src.SDKImpl.AsModule(); ok && sdk.Self() != nil {
				if err := checkpointSourceInputs(ws, sdk.Self().GetSource(), paths, seen); err != nil {
					return err
				}
			}
		}
		root := path.Clean(src.SourceRootSubpath)
		for a := root; ; a = path.Dir(a) {
			paths[path.Join(a, "dagger.toml")] = true
			if a == "." {
				break
			}
			if !fs.ValidPath(a) {
				return errors.New("invalid module root path")
			}
		}
		for _, name := range []string{"dagger-module.toml", "dagger.json", src.ConfigFilename} {
			if name != "" {
				paths[path.Join(root, name)] = true
			}
		}
		source := src.SourceSubpath
		if source == "" {
			source = root
		}
		for _, p := range append([]string{source}, ws.ModuleClients(src.SourceRootSubpath)...) {
			p = path.Clean(p)
			if !fs.ValidPath(p) || strings.ContainsAny(p, "\\\x00") {
				return errors.New("unsafe local module source path")
			}
			paths[p] = true
			for a := path.Dir(p); ; a = path.Dir(a) {
				paths[path.Join(a, "dang.toml")] = true
				if a == "." {
					break
				}
			}
		}
	}
	for _, deps := range []dagql.ObjectResultArray[*ModuleSource]{src.Dependencies, src.Toolchains} {
		for _, dep := range deps {
			if err := checkpointSourceInputs(ws, dep.Self(), paths, seen); err != nil {
				return err
			}
		}
	}
	return checkpointSourceInputs(ws, src.Blueprint.Self(), paths, seen)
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
