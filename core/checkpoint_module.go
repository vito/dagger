package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"path"
	"strings"

	"github.com/dagger/dagger/core/gitref"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
)

// A checkpoint is input, not permission to evaluate a module recipe. This
// prototype knows the executable inputs and private state schema of three
// dependency-free, built-in Dang tools. Verify those inputs before asking
// the engine to interpret even the manifest. No code is fetched by ref.
type checkpointDangPin struct{ repo, root, commit, manifestHash, programHash string }

var checkpointDangPins = map[string]checkpointDangPin{
	"editor":    {"github.com/vito/editor", ".", "9ced619d9f65ec73dbae0a8215bc1bf8fc4573d0", "fb559a983643e667f70f07227979f0d5dbef35912052c9822311fa4d69bb37f2", "dc3391254011f50e0d68715ee4b9ffa201b5e035b94ea264cb2622a61f87e6bf"},
	"committer": {"github.com/vito/agents", "committer", "28d2e2298269c69099c19bc53d106d93eb5f64e1", "bc3b85345490425d86d701935d5c30f79ac036cab1d8c0a44f072b3ca1d62abc", "c0bc3a40eb64c2b89f98bff6bee1dbed9916b34ea1199bfa62b1a793c0b30f35"},
	"staff":     {"github.com/vito/agents", "staff", "28d2e2298269c69099c19bc53d106d93eb5f64e1", "e2b2150ff73a756625d389e89085439bae42e5431aee59b4fdc03e1ca63d3027", "4da7f70937ce1daf1a8b7b92943f91a6320dc26fda99df5f43adc92dcd687a74"},
}

type checkpointDangModule struct {
	// Installed identifies a private automatic checkpoint's tool. Captured
	// selects its saved source closure; older descriptors instead require an
	// exact installation in the opening workspace. Neither executes a ref.
	Installed string                    `json:"installed,omitempty"`
	Captured  *checkpointCapturedModule `json:"captured,omitempty"`
	Name      string                    `json:"name"`
	Commit    string                    `json:"commit"`
	Manifest  snapshotEdge              `json:"manifest"` // verified File values, not source recipes
	Program   snapshotEdge              `json:"program"`
	// Labels used in permission checks and provenance, never evaluated as refs.
	Clone    string              `json:"clone"`
	Version  string              `json:"version"`
	Ref      string              `json:"ref"`
	Selector gitref.SelectorType `json:"selector"`
}
type checkpointDangObject struct {
	Module *checkpointDangModule `json:"module"`
	Type   string                `json:"type"`
	// Private state follows the pinned SDK layout. Logical Agent names and
	// ordinary JSON live here, never engine handles or ValueBundle references.
	Fields     map[string]any                 `json:"fields"`
	Workspaces *checkpointCommitterWorkspaces `json:"workspaces,omitempty"`
	Credential *checkpointCredentialSlot      `json:"credential,omitempty"`
}

func (*checkpointDangObject) snapshotName() string { return "FrozenModuleObject" }

// Only the pinned Committer carries Workspace values. Model these slots as
// ordinary declared edges; their map keys are user data, not reference paths.
// Keep nil saved maps invalid and empty saved maps distinct from missing state.
type checkpointCommitterWorkspaces struct {
	Saved  map[string]*snapshotEdge `json:"saved"`
	Origin snapshotEdge             `json:"origin,omitempty"`
}

// Reject unrelated origins and injected URL/fragment syntax. Version and ref
// are recorded for display only; the pin and verified files govern execution.
func (d *checkpointDangModule) validOrigin(p checkpointDangPin) bool {
	repo := strings.TrimSuffix(strings.TrimPrefix(d.Clone, "https://"), ".git")
	if d.Selector == gitref.GitRefSelector && (!strings.HasPrefix(d.Clone, "https://") || d.Version == "") {
		return false
	}
	if repo != p.repo || d.Selector < gitref.NoSelector || d.Selector > gitref.GitRefSelector {
		return false
	}
	for _, label := range []string{d.Version, d.Ref} {
		if len(label) > 256 || strings.Contains(label, "..") {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("/._+-", c)) {
				return false
			}
		}
	}
	return true
}

func (d *checkpointDangModule) matchesOrigin(g *GitModuleSource) bool {
	return g != nil && g.CloneRef == d.Clone && g.Commit == d.Commit && g.Version == d.Version && g.Ref == d.Ref && g.Selector == d.Selector
}

func (d *checkpointDangModule) symbolic(p checkpointDangPin) string {
	if p.root == "." {
		return d.Clone
	}
	return d.Clone + "/" + p.root
}

func checkpointCheckDangFile(b []byte, want string) error {
	if fmt.Sprintf("%x", sha256.Sum256(b)) != want {
		return fmt.Errorf("pinned Dang file content mismatch (expected SHA256 %s)", want)
	}
	return nil
}

func (w *CheckpointSnapshotWriter) describeModule(ctx context.Context, mod dagql.ObjectResult[*Module]) (*checkpointDangModule, error) {
	if acceptsInstalledModules(ctx) {
		// A restored portable pin has the inert, unversioned source from
		// checkpointInertDangSource, not the destination's normal installation.
		// Keep that representation on subsequent saves, rechecking the pin.
		if m := mod.Self(); m != nil && m.GetSource() != nil {
			src := m.GetSource()
			sourceCall, err := m.Source.Value.ResultCall()
			if err != nil {
				return nil, err
			}
			if p, ok := checkpointDangPins[m.Name()]; ok && sourceCall != nil && sourceCall.Kind == dagql.ResultCallKindSynthetic && sourceCall.SyntheticOp == "checkpointState" && src.Git != nil && src.Git.Commit == p.commit {
				return w.pinnedDangModule(ctx, mod)
			}
		}
		return w.captureInstalledModule(ctx, mod)
	}
	return w.pinnedDangModule(ctx, mod)
}

func (w *CheckpointSnapshotWriter) pinnedDangModule(ctx context.Context, mod dagql.ObjectResult[*Module]) (*checkpointDangModule, error) {
	m := mod.Self()
	if m == nil {
		return nil, fmt.Errorf("missing defining module")
	}
	src := m.GetSource()
	p, known := checkpointDangPins[m.Name()]
	if !known || src == nil || src.Kind != ModuleSourceKindGit || src.Git == nil || src.Git.Commit != p.commit ||
		path.Clean(src.SourceRootSubpath) != p.root || path.Clean(src.SourceSubpath) != p.root || m.OriginalName != m.Name() {
		return nil, fmt.Errorf("unrecognized pinned source for module %q", m.Name())
	}
	// LLM permission checks use the context source, not just the program's
	// source. Don't silently replace a separate legacy default-path context.
	if !m.ContextSource.Valid || m.ContextSource.Value.Self() != src {
		return nil, fmt.Errorf("unsupported default-path context on pinned module %q", m.Name())
	}
	repo := strings.TrimSuffix(strings.TrimPrefix(src.Git.CloneRef, "https://"), ".git")
	if repo != p.repo || src.SDK == nil || src.SDK.Source != "dang" || src.SDK.Debug || len(src.SDK.Config) != 0 || len(src.SDK.Experimental) != 0 ||
		src.Entrypoint != nil || len(src.Dependencies) != 0 || len(src.Toolchains) != 0 || src.EngineVersionOverride != "" || src.DangVersionDeclared ||
		src.Blueprint.Self() != nil || len(m.WorkspaceConfig) != 0 || len(m.LegacyArgCustomizations) != 0 ||
		(src.UserDefaults != nil && (len(src.UserDefaults.Environ) != 0 || len(src.UserDefaults.Context) != 0)) {
		return nil, fmt.Errorf("unsupported variant of pinned module %q", m.Name())
	}
	if src.ContextDirectory.Self() == nil || src.Git.UnfilteredContextDir.Self() == nil {
		return nil, fmt.Errorf("module %s missing captured directories", m.Name())
	}
	fileEdge := func(dir dagql.ObjectResult[*Directory], name, hash string) (snapshotEdge, error) {
		var file dagql.ObjectResult[*File]
		err := w.srv.Select(ctx, dir, &file, dagql.Selector{Field: "file", Args: []dagql.NamedInput{{Name: "path", Value: dagql.String(path.Join(p.root, name))}}})
		if err != nil {
			return snapshotEdge{}, err
		}
		b, err := file.Self().Contents(ctx, file, nil, nil)
		if err != nil {
			return snapshotEdge{}, err
		}
		if err := checkpointCheckDangFile(b, hash); err != nil {
			return snapshotEdge{}, err
		}
		return w.edge(ctx, file)
	}
	payload := &checkpointDangModule{Name: m.Name(), Commit: p.commit, Clone: src.Git.CloneRef, Version: src.Git.Version, Ref: src.Git.Ref, Selector: src.Git.Selector}
	if !payload.validOrigin(p) || src.Git.Symbolic != payload.symbolic(p) || src.Git.VersionQuery != "" || src.Workspace.Self() != nil {
		return nil, fmt.Errorf("unsupported pinned module provenance or workspace-backed source for %s", m.Name())
	}
	if err := src.ContextDirectory.Self().Mount(ctx, src.ContextDirectory, func(root string) error { return checkpointCheckDangInventory(root, p.root) }); err != nil {
		return nil, fmt.Errorf("verify %s source inventory: %w", m.Name(), err)
	}
	var err error
	payload.Manifest, err = fileEdge(src.ContextDirectory, "dagger-module.toml", p.manifestHash)
	if err != nil {
		return nil, fmt.Errorf("capture %s manifest: %w", m.Name(), err)
	}
	payload.Program, err = fileEdge(src.ContextDirectory, "main.dang", p.programHash)
	if err != nil {
		return nil, fmt.Errorf("capture %s program: %w", m.Name(), err)
	}
	return payload, nil
}

func (data *checkpointDangModule) checkedPin() (checkpointDangPin, error) {
	if data == nil {
		return checkpointDangPin{}, fmt.Errorf("missing module descriptor")
	}
	p, ok := checkpointDangPins[data.Name]
	if !ok || !data.validOrigin(p) || data.Commit != p.commit || data.Manifest.Empty() || data.Program.Empty() {
		return checkpointDangPin{}, fmt.Errorf("unknown module pin or missing executable inputs for %q", data.Name)
	}
	return p, nil
}

func (r *CheckpointSnapshotReader) pinnedDangModule(ctx context.Context, data *checkpointDangModule) (mod dagql.ObjectResult[*Module], err error) {
	if data != nil && data.Captured != nil {
		return r.capturedModule(ctx, data)
	}
	if data != nil && data.Installed != "" {
		return r.installed.resolve(ctx, r.srv, r.opening, data)
	}
	p, err := data.checkedPin()
	if err != nil {
		return mod, err
	}
	var dir dagql.ObjectResult[*Directory]
	if err := r.srv.Select(ctx, r.srv.Root(), &dir, dagql.Selector{Field: "directory"}); err != nil {
		return mod, err
	}
	for _, f := range []struct {
		edge       snapshotEdge
		name, hash string
	}{{data.Manifest, "dagger-module.toml", p.manifestHash}, {data.Program, "main.dang", p.programHash}} {
		file, err := thawEdge[*File](ctx, r, f.edge)
		if err != nil {
			return mod, fmt.Errorf("module %s: %s: %w", data.Name, f.name, err)
		}
		b, err := file.Self().Contents(ctx, file, nil, nil)
		if err != nil {
			return mod, err
		}
		if err := checkpointCheckDangFile(b, f.hash); err != nil {
			return mod, err
		}
		if err := r.srv.Select(ctx, dir, &dir, dagql.Selector{Field: "withNewFile", Args: []dagql.NamedInput{{Name: "path", Value: dagql.String(path.Join(p.root, f.name))}, {Name: "contents", Value: dagql.String(b)}}}); err != nil {
			return mod, err
		}
	}
	src, err := checkpointInertDangSource(p, data, dir)
	if err != nil {
		return mod, err
	}
	if moduleSourceSDKLoader == nil {
		return mod, fmt.Errorf("built-in SDK loader unavailable")
	}
	query, err := CurrentQuery(ctx)
	if err != nil {
		return mod, err
	}
	// The built-in name is fixed, not supplied by the checkpoint. This only
	// instantiates the in-engine Dang runtime; ordinary asModuleSource would
	// also consult the destination client's .env via LoadUserDefaults.
	src.SDKImpl, err = moduleSourceSDKLoader(ctx, query, src.SDK, src)
	if err != nil {
		return mod, err
	}
	source, err := checkpointAttach(ctx, r.srv, src)
	if err != nil {
		return mod, err
	}
	err = r.srv.Select(ctx, source, &mod, dagql.Selector{Field: "asModule"})
	return mod, err
}

func (w *CheckpointSnapshotWriter) moduleObject(ctx context.Context, obj dagql.AnyObjectResult) (dagql.AnyObjectResult, error) {
	v, ok := dagql.UnwrapAs[*ModuleObject](obj)
	if !ok || v == nil || v.TypeDef == nil || v.Module.Self() == nil {
		return nil, fmt.Errorf("module object: missing module or type definition")
	}
	if v.ArtifactView != nil || v.CollectionBase != nil {
		return nil, fmt.Errorf("unsupported collection or artifact view for tool %s", v.TypeDef.Name)
	}
	m, err := w.describeModule(ctx, v.Module)
	if err != nil {
		return nil, err
	}
	encode := w.encodeDangRef
	if m.Installed != "" {
		encode = func(ctx context.Context, typ string, val any) (any, error) {
			// A same-named private field is not authority to look up a raw ID.
			// Generic bindings can project only a dependency already attached
			// to the actual receiver and checked by the normal edge policy.
			if _, ok := val.(dagql.AnyObjectResult); !ok {
				return nil, fmt.Errorf("unattached %s in checkpoint module state", typ)
			}
			return w.encodeDangRef(ctx, typ, val)
		}
	}
	inputFields := v.Fields
	slot, _ := sourceCheckpointSlot(ctx, obj)
	if slot != nil {
		srv, err := v.Module.Self().Deps.Append(NewUserMod(v.Module)).Schema(ctx)
		if err != nil {
			return nil, err
		}
		if err = verifyCheckpointContributor(ctx, srv, v.Module, v.Fields, false); err != nil {
			return nil, err
		}
		// Implementation-owned constants (including shell commands) come
		// from the verified module at the destination, never the receipt.
		inputFields = map[string]any{"token": nil, "remote": v.Fields["remote"], "readOnlyMode": v.Fields["readOnlyMode"]}
	}
	fields, err := m.fields(ctx, v.TypeDef.Name, inputFields, encode)
	if err != nil {
		return nil, err
	}
	p := &checkpointDangObject{Module: m, Type: v.TypeDef.Name, Credential: slot}
	if err := p.storeState(fields); err != nil {
		return nil, err
	}
	return freezePayload(ctx, w, p)
}

func (r *CheckpointSnapshotReader) moduleObject(ctx context.Context, payload *checkpointDangObject) (dagql.AnyObjectResult, error) {
	if payload == nil || payload.Module == nil {
		return nil, fmt.Errorf("missing defining module")
	}
	stored, err := payload.loadState()
	if err != nil {
		return nil, err
	}
	fields, err := payload.Module.fields(ctx, payload.Type, stored, r.decodeDangRef)
	if err != nil {
		return nil, err
	}
	mod, err := r.pinnedDangModule(ctx, payload.Module)
	if err != nil {
		return nil, err
	}
	def, ok := mod.Self().ObjectByName(payload.Type)
	if !ok || def.Name != payload.Type {
		return nil, fmt.Errorf("restored module %q does not define %q", payload.Module.Name, payload.Type)
	}
	// Declared scalar fields use the schema-aware attachment path (no ID
	// guessing) and their trivial resolver expects the native SDK string.
	for k, v := range fields {
		if x, ok := v.(checkpointDangString); ok {
			if f, declared := def.FieldByOriginalName(k); declared && f.TypeDef.Self().Kind == TypeDefKindString {
				fields[k] = string(x)
			}
		}
	}
	user := NewUserMod(mod)
	srv, err := mod.Self().Deps.Append(user).Schema(ctx)
	if err != nil {
		return nil, err
	}
	_, provider, err := user.FieldModule()
	if err != nil {
		return nil, err
	}
	provenance, err := provider(ctx, srv)
	if err != nil {
		return nil, err
	}
	value := &ModuleObject{Module: mod, TypeDef: def, Fields: fields}
	if slot := payload.Credential; slot != nil {
		setting, addr, ok := checkpointSecretSetting(mod.Self())
		v, exists := fields[slot.Field]
		main, isMain := mod.Self().MainObject()
		if !acceptsInstalledModules(ctx) || payload.Module.Installed == "" || !ok || slot.Setting != setting || !checkpointSegment.MatchString(slot.Field) || !exists || v != nil || !isMain || main.Name != def.Name {
			return nil, fmt.Errorf("invalid configured Secret slot")
		}
		if slot.Field != "token" {
			return nil, fmt.Errorf("invalid contributor credential field")
		}
		if err := verifyCheckpointContributor(ctx, srv, mod, fields, true); err != nil {
			return nil, err
		}
		binding := &restoredCheckpointSlot{slot: *slot}
		if payload.Module.Captured != nil {
			if addr != "" || !slot.Scope.valid() {
				return nil, fmt.Errorf("invalid captured credential slot")
			}
		} else {
			// Legacy receipts selected the destination installation by exact
			// match. Preserve that behavior for this opening; a subsequent
			// save carries only the matched scope, never its current URI.
			if slot.Scope != nil || r.opening == nil {
				return nil, fmt.Errorf("invalid legacy credential slot")
			}
			binding.legacy, binding.addr = true, addr
			binding.slot.Scope = checkpointOwnerScope(r.opening.value.Self())
			if binding.slot.Scope == nil {
				return nil, fmt.Errorf("missing legacy credential workspace")
			}
		}
		value.restoredSlot = binding
	}
	frame := &dagql.ResultCall{Kind: dagql.ResultCallKindSynthetic, SyntheticOp: "checkpointModuleObject", Type: dagql.NewResultCallType(value.Type()), Module: provenance, Args: []*dagql.ResultCallArg{{Name: "instance", Value: &dagql.ResultCallLiteral{Kind: dagql.ResultCallLiteralKindString, StringValue: rand.Text()}}}}
	detached, err := dagql.NewObjectResultForCall(value, srv, frame)
	if err != nil {
		return nil, err
	}
	cache, err := dagql.EngineCache(ctx)
	if err != nil {
		return nil, err
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return nil, err
	}
	attached, err := cache.AttachResult(ctx, md.SessionID, srv, detached)
	if err != nil {
		return nil, err
	}
	out, ok := attached.(dagql.AnyObjectResult)
	if !ok {
		return nil, fmt.Errorf("attach %s: unexpected %T", payload.Type, attached)
	}
	return out, nil
}
