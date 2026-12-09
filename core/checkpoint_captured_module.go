package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/opencontainers/go-digest"
)

// A local automatic receipt already has a trusted writer. Unlike a portable
// recording it can retain that writer's selected implementation. It is NOT a
// module ref to discover at the new client. Each Directory is the effective
// SDK context, not an owning client, an unfiltered repository, or a recipe.
// Sources are topologically ordered: the last source defines the tool.
type checkpointCapturedModule struct {
	SDK               string                     `json:"sdk"`
	Definition        digest.Digest              `json:"definition"`
	Sources           []checkpointCapturedSource `json:"sources"`
	Settings          map[string]any             `json:"settings,omitempty"`
	LegacyDefaultPath bool                       `json:"legacyDefaultPath,omitempty"`
}
type checkpointCapturedSource struct {
	Name, OriginalName, Root, Source, ConfigFilename                       string
	EngineVersion, ConfigEngineVersion, EngineVersionOverride, DangVersion string
	ConfigExists, DangVersionDeclared, DisableDefaultFunctionCaching       bool
	ConfigDisableDefaultFunctionCaching                                    *bool
	IncludePaths                                                           []string
	Experimental                                                           map[string]bool
	Git                                                                    *persistedGitModuleSourcePayload `json:"git,omitempty"`
	Dependencies                                                           []int                            `json:"dependencies,omitempty"`
	Context                                                                snapshotEdge                     `json:"context"`
}

func checkpointDangSDKIdentity() string {
	if b, ok := debug.ReadBuildInfo(); ok {
		for _, d := range b.Deps {
			if d.Path == "github.com/vito/dang/v2" {
				if d.Replace != nil {
					d = d.Replace
				}
				return engine.Version + "/" + d.Path + "@" + d.Version + "/" + d.Sum
			}
		}
	}
	return ""
}
func (p *checkpointCapturedModule) validate() error {
	if p.SDK == "" || len(p.Sources) == 0 || p.Definition.Validate() != nil {
		return errors.New("missing captured module implementation, SDK or definition")
	}
	for i, s := range p.Sources {
		if s.Context.Empty() || !checkpointSegment.MatchString(s.Name) || !checkpointSegment.MatchString(s.OriginalName) || !fs.ValidPath(s.Root) || !fs.ValidPath(s.Source) || strings.ContainsAny(s.Root+s.Source, "\\\x00") || s.EngineVersion == "" {
			return errors.New("invalid captured module source")
		}
		for _, dep := range s.Dependencies {
			if dep < 0 || dep >= i {
				return errors.New("missing or cyclic captured module dependency")
			}
		}
	}
	return nil
}

// The saved definition is a witness, not executable input: compare it with
// the builtin SDK's output rather than installing a typedef from receipt JSON.
func checkpointDefinition(ctx context.Context, m *Module) ([]byte, error) {
	if !m.Definition.Valid || m.Definition.Value.Self() == nil {
		return nil, errors.New("missing module definition")
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, err
	}
	// Dang's top-level bindings are unordered. Normalize just the three type
	// sets, not argument, field or enum member order, before assigning graph
	// ordinals. Otherwise identical code on two engines can fail comparison.
	ordered := func(defs dagql.ObjectResultArray[*TypeDef]) dagql.ObjectResultArray[*TypeDef] {
		defs = slices.Clone(defs)
		slices.SortFunc(defs, func(a, b dagql.ObjectResult[*TypeDef]) int {
			return strings.Compare(a.Self().typeName(), b.Self().typeName())
		})
		return defs
	}
	def := *m.Definition.Value.Self()
	def.ObjectDefs, def.InterfaceDefs, def.EnumDefs = ordered(def.ObjectDefs), ordered(def.InterfaceDefs), ordered(def.EnumDefs)
	srv, err := CurrentDagqlServer(ctx)
	if err != nil {
		return nil, err
	}
	root, err := checkpointAttach(ctx, srv, &def)
	if err != nil {
		return nil, err
	}
	bundle, err := cache.ExportMaterializedGraph(ctx, root, func(name, family string, _ json.RawMessage) error {
		switch family {
		case "core.Module", "core.TypeDef", "core.ObjectTypeDef", "core.FieldTypeDef", "core.ScalarTypeDef", "core.ListTypeDef", "core.EnumTypeDef", "core.EnumMemberTypeDef", "core.InputTypeDef", "core.InterfaceTypeDef", "core.Function", "core.FunctionArg", "core.SourceMap":
			return nil
		}
		return fmt.Errorf("unsupported checkpoint definition input %s (%s)", name, family)
	})
	if err != nil {
		return nil, fmt.Errorf("capture %q definition: %w", m.Name(), err)
	}
	return json.Marshal(bundle)
}

func (w *CheckpointSnapshotWriter) captureInstalledModule(ctx context.Context, mod dagql.ObjectResult[*Module]) (*checkpointDangModule, error) {
	m := mod.Self()
	if m == nil {
		return nil, errors.New("missing defining module")
	}
	if d := w.installed.descriptors[m]; d != nil {
		return d, nil
	}
	if !checkpointSegment.MatchString(m.Name()) || m.GetSource() == nil || !m.ContextSource.Valid || m.ContextSource.Value.Self() != m.GetSource() || len(m.LegacyArgCustomizations) != 0 || m.EntrypointDeps != nil {
		return nil, fmt.Errorf("unsupported context or customizations for checkpoint module %q", m.Name())
	}
	p := &checkpointCapturedModule{SDK: checkpointDangSDKIdentity(), LegacyDefaultPath: m.LegacyDefaultPath}
	cfg, err := checkpointModuleSettings(m, w.installed.credentialSettings[m.Name()])
	if err != nil {
		return nil, err
	}
	p.Settings = cfg
	seen := map[*ModuleSource]int{}
	var add func(*ModuleSource) (int, error)
	add = func(src *ModuleSource) (int, error) {
		if i, ok := seen[src]; ok {
			if i < 0 {
				return 0, errors.New("cyclic checkpoint module dependency")
			}
			return i, nil
		}
		seen[src] = -1
		if src == nil || src.SDK == nil || src.SDK.Source != "dang" || src.SDK.Debug || len(src.SDK.Config) != 0 || src.SDKImpl == nil || src.Entrypoint != nil || src.EntrypointOnlyDependencies || src.Blueprint.Self() != nil || len(src.Toolchains) != 0 || len(src.ConfigClients) != 0 || src.ContextDirectory.Self() == nil {
			return 0, errors.New("checkpoint requires resolved builtin Dang sources and dependencies")
		}
		if _, ok := src.SDKImpl.AsModule(); ok {
			return 0, errors.New("module-provided checkpoint SDK unsupported")
		}
		if src.UserDefaults != nil && (len(src.UserDefaults.Environ) != 0 || len(src.UserDefaults.Context) != 0) {
			return 0, errors.New("checkpoint cannot capture module environment defaults")
		}
		s := checkpointCapturedSource{Name: src.ModuleName, OriginalName: src.ModuleOriginalName, Root: path.Clean(src.SourceRootSubpath), Source: path.Clean(src.SourceSubpath), ConfigFilename: src.ConfigFilename, ConfigExists: src.ConfigExists, EngineVersion: src.EngineVersion, ConfigEngineVersion: src.ConfigEngineVersion, EngineVersionOverride: src.EngineVersionOverride, DangVersion: src.DangVersion, DangVersionDeclared: src.DangVersionDeclared, DisableDefaultFunctionCaching: src.DisableDefaultFunctionCaching, ConfigDisableDefaultFunctionCaching: src.ConfigDisableDefaultFunctionCaching, IncludePaths: src.IncludePaths, Experimental: src.SDK.Experimental}
		switch {
		case src.Kind == ModuleSourceKindGit && src.Git != nil:
			g := src.Git
			// Do not save URLs carrying transport credentials.
			for _, v := range []string{g.CloneRef, g.ResolvedCloneRef, g.Symbolic, g.HTMLRepoURL, g.HTMLURL, g.RepoRootPath} {
				if strings.ContainsAny(v, "@?#") {
					return 0, errors.New("unsupported checkpoint Git transport metadata")
				}
			}
			s.Git = &persistedGitModuleSourcePayload{CloneRef: g.CloneRef, ResolvedCloneRef: g.ResolvedCloneRef, Symbolic: g.Symbolic, HTMLRepoURL: g.HTMLRepoURL, HTMLURL: g.HTMLURL, RepoRootPath: g.RepoRootPath, Version: g.Version, VersionQuery: g.VersionQuery, Selector: g.Selector, Commit: g.Commit, Ref: g.Ref}
		case src.Kind == ModuleSourceKindDir || src.Kind == ModuleSourceKindLocal:
			// A local source becomes a Directory, never a path in the next client.
		default:
			return 0, errors.New("unsupported checkpoint module origin")
		}
		for _, dep := range src.Dependencies {
			i, err := add(dep.Self())
			if err != nil {
				return 0, fmt.Errorf("dependency of %q: %w", s.Name, err)
			}
			s.Dependencies = append(s.Dependencies, i)
		}
		dir := src.ContextDirectory
		// Git transport metadata can contain credentials and is not Dang source.
		// Never archive it with the module tree.
		if err := w.srv.Select(ctx, dir, &dir, dagql.Selector{Field: "filter", Args: []dagql.NamedInput{{Name: "exclude", Value: dagql.ArrayInput[dagql.String]{".git", "**/.git"}}}}); err != nil {
			return 0, err
		}
		cache, err := dagql.EngineCache(ctx)
		if err != nil {
			return 0, err
		}
		if err = cache.Evaluate(ctx, dir); err != nil {
			return 0, err
		}
		s.Context, err = w.edge(ctx, dir)
		if err != nil {
			return 0, err
		}
		i := len(p.Sources)
		p.Sources = append(p.Sources, s)
		seen[src] = i
		return i, nil
	}
	if _, err := add(m.GetSource()); err != nil {
		return nil, fmt.Errorf("capture %q: %w", m.Name(), err)
	}
	def, err := checkpointDefinition(ctx, m)
	if err != nil {
		return nil, err
	}
	p.Definition, err = w.store.PutBlob(ctx, bytes.NewReader(def))
	if err != nil {
		return nil, err
	}
	w.required[p.Definition] = true
	d := &checkpointDangModule{Name: m.Name(), Captured: p}
	d.Installed, err = d.captureKey()
	if err != nil {
		return nil, err
	}
	if err = d.validate(ctx); err != nil {
		return nil, err
	}
	if w.installed.descriptors == nil {
		w.installed.descriptors = map[*Module]*checkpointDangModule{}
	}
	w.installed.descriptors[m] = d
	return d, nil
}

func checkpointModuleSettings(m *Module, credential string) (map[string]any, error) {
	cfg := maps.Clone(m.WorkspaceConfig)
	if len(cfg) == 0 {
		return nil, nil
	}
	obj, ok := m.MainObject()
	if !ok || !obj.Constructor.Valid {
		return nil, errors.New("unverified checkpoint module settings")
	}
	for key, val := range cfg {
		if credential != "" && strings.EqualFold(key, credential) {
			setting, _, ok := checkpointSecretSetting(m)
			if !ok || setting != credential {
				return nil, errors.New("invalid credential setting")
			}
			delete(cfg, key)
			continue
		}
		var kind TypeDefKind
		for _, arg := range obj.Constructor.Value.Self().Args {
			if strings.EqualFold(key, arg.Self().Name) {
				kind = arg.Self().TypeDef.Self().Kind
				break
			}
		}
		switch kind {
		case TypeDefKindString, TypeDefKindInteger, TypeDefKindFloat, TypeDefKindBoolean, TypeDefKindEnum:
		default:
			return nil, fmt.Errorf("cannot capture capability or unknown checkpoint setting %s.%s", m.Name(), key)
		}
		if _, err := checkpointPlainValue(val); err != nil {
			return nil, err
		}
		switch x := val.(type) {
		case string:
			if strings.Contains(x, "://") {
				return nil, fmt.Errorf("cannot capture locator in checkpoint setting %s.%s", m.Name(), key)
			}
		case bool, int, int64, float64, json.Number:
		default:
			return nil, fmt.Errorf("unsupported checkpoint setting %s.%s", m.Name(), key)
		}
	}
	return cfg, nil
}

// Graph row ordinals change during relocation. Key by the content objects
// at the ends of the edges, not source-engine IDs or a name-only cache.
func (d *checkpointDangModule) captureKey() (string, error) {
	p := *d.Captured
	p.Sources = append([]checkpointCapturedSource(nil), p.Sources...)
	var bundles []digest.Digest
	for i := range p.Sources {
		e := p.Sources[i].Context
		f, ok := dagql.UnwrapAs[*frozen[*checkpointFilesystem]](e.value)
		if !ok || f.State == nil || f.State.Kind != "Directory" {
			return "", errors.New("missing captured SDK context")
		}
		bundles = append(bundles, f.State.Bundle)
		p.Sources[i].Context = snapshotEdge{}
	}
	b, err := json.Marshal([]any{d.Name, p, bundles})
	return digest.FromBytes(b).String(), err
}
func (r *CheckpointSnapshotReader) capturedModule(ctx context.Context, d *checkpointDangModule) (out dagql.ObjectResult[*Module], err error) {
	if err = d.validate(ctx); err != nil {
		return out, err
	}
	p := d.Captured
	if p.SDK != checkpointDangSDKIdentity() {
		return out, errors.New("captured Dang SDK unavailable in this engine")
	}
	key, err := d.captureKey()
	if err != nil {
		return out, err
	}
	if key != d.Installed {
		return out, errors.New("captured module identity mismatch")
	}
	if m, ok := r.installed.restored[key]; ok {
		return m, nil
	}
	if moduleSourceSDKLoader == nil {
		return out, errors.New("builtin Dang SDK unavailable")
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return out, err
	}
	var sources []dagql.ObjectResult[*ModuleSource]
	for _, s := range p.Sources {
		dir, err := thawEdge[*Directory](ctx, r, s.Context)
		if err != nil {
			return out, err
		}
		src := &ModuleSource{ModuleName: s.Name, ModuleOriginalName: s.OriginalName, ConfigExists: s.ConfigExists, ConfigFilename: s.ConfigFilename, SourceRootSubpath: s.Root, SourceSubpath: s.Source, OriginalSubpath: s.Root, EngineVersion: s.EngineVersion, ConfigEngineVersion: s.ConfigEngineVersion, EngineVersionOverride: s.EngineVersionOverride, DangVersion: s.DangVersion, DangVersionDeclared: s.DangVersionDeclared, DisableDefaultFunctionCaching: s.DisableDefaultFunctionCaching, ConfigDisableDefaultFunctionCaching: s.ConfigDisableDefaultFunctionCaching, IncludePaths: s.IncludePaths, ContextDirectory: dir, UserDefaults: NewEnvFile(false), SDK: &SDKConfig{Source: "dang", Experimental: s.Experimental}}
		if g := s.Git; g != nil {
			src.Kind = ModuleSourceKindGit
			src.Git = &GitModuleSource{CloneRef: g.CloneRef, ResolvedCloneRef: g.ResolvedCloneRef, Symbolic: g.Symbolic, HTMLRepoURL: g.HTMLRepoURL, HTMLURL: g.HTMLURL, RepoRootPath: g.RepoRootPath, Commit: g.Commit, Ref: g.Ref, Version: g.Version, VersionQuery: g.VersionQuery, Selector: g.Selector, UnfilteredContextDir: dir}
		} else {
			src.Kind = ModuleSourceKindDir
			src.DirSrc = &DirModuleSource{OriginalContextDir: dir, OriginalSourceRootSubpath: s.Root}
		}
		for _, i := range s.Dependencies {
			src.Dependencies = append(src.Dependencies, sources[i])
		}
		src.SDKImpl, err = moduleSourceSDKLoader(ctx, q, src.SDK, src)
		if err != nil {
			return out, err
		}
		attached, err := checkpointAttachAs(ctx, r.srv, src, "checkpointCapturedSource")
		if err != nil {
			return out, err
		}
		sources = append(sources, attached)
	}
	args := []dagql.NamedInput{{Name: "legacyNameOverride", Value: dagql.String(d.Name)}, {Name: "legacyDefaultPath", Value: dagql.Boolean(p.LegacyDefaultPath)}}
	if len(p.Settings) > 0 {
		b, err := json.Marshal(p.Settings)
		if err != nil {
			return out, err
		}
		args = append(args, dagql.NamedInput{Name: "legacyWorkspaceConfigJson", Value: dagql.String(b)})
	}
	if err = r.srv.Select(ctx, sources[len(sources)-1], &out, dagql.Selector{Field: "asModule", Args: args}); err != nil {
		return out, err
	}
	b, err := checkpointDefinition(ctx, out.Self())
	if err != nil {
		return out, err
	}
	if digest.FromBytes(b) != p.Definition {
		return out, fmt.Errorf("captured definition of %q does not match reloaded SDK definition", d.Name)
	}
	if r.installed.restored == nil {
		r.installed.restored = map[string]dagql.ObjectResult[*Module]{}
	}
	r.installed.restored[key] = out
	return out, nil
}
