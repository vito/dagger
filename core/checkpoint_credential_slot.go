package core

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/dagger/dagger/core/workspace"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/util/hashutil"
	"github.com/opencontainers/go-digest"
)

// A direct optional constructor input, not a URI or a resource handle.
// The receipt only names the setting and its position in the receiver.
type checkpointCredentialSlot struct {
	Setting string                     `json:"setting"`
	Field   string                     `json:"field"`
	Scope   *checkpointCredentialScope `json:"scope,omitempty"`
}

// Comparisons against keys in the new owner's config. Neither a path to
// read, a secret locator, nor a selector for loading the owner's module.
// The conversation may have changed workspaces since it acquired this tool.
type checkpointCredentialScope struct {
	Origin digest.Digest `json:"origin"`
	Env    digest.Digest `json:"env,omitempty"`
}

func checkpointOwnerScope(ws *Workspace) *checkpointCredentialScope {
	origin := ws.UserConfigKey()
	if origin == "" {
		origin = WorkspaceOrigin(ws)
	}
	if origin == "" {
		return nil
	}
	s := &checkpointCredentialScope{Origin: digest.FromString(origin)}
	if env := ws.SelectedEnv(); env != "" {
		s.Env = digest.FromString(env)
	}
	return s
}

// An opening Git snapshot can carry the live checkout's user overlay even
// when its immutable fetch URL is a different (upstream) repository. Match
// the actual address against the owning client's config, never accepting a
// replayable overlay alone as proof of who configured a setting. When two
// possible origins both match there is no unambiguous binding to carry.
func checkpointConfiguredOwnerScope(ws *Workspace, cfg *workspace.UserConfig, addr string) *checkpointCredentialScope {
	candidate := checkpointOwnerScope(ws)
	if candidate == nil {
		return nil
	}
	value, err := candidate.overlayAddress(ws.UserConfigOverlay())
	if err != nil || value == "" || value != addr {
		return nil
	}
	origins := []digest.Digest{candidate.Origin}
	if git, ok := ws.SourceGitRef(); ok && git.Self() != nil && git.Self().Repo.Self() != nil {
		for _, remote := range git.Self().Repo.Self().Remotes {
			if remote.Name == "origin" {
				if key := workspace.NormalizeGitRemote(remote.URL); key != "" && digest.FromString(key) != candidate.Origin {
					origins = append(origins, digest.FromString(key))
				}
				break
			}
		}
	}
	var match *checkpointCredentialScope
	for _, origin := range origins {
		scope := &checkpointCredentialScope{Origin: origin, Env: candidate.Env}
		value, err := scope.address(cfg)
		if err != nil {
			return nil
		}
		if value == addr {
			if match != nil {
				return nil
			}
			match = scope
		}
	}
	return match
}

func (s *checkpointCredentialScope) valid() bool {
	return s != nil && s.Origin.Validate() == nil && s.Origin.Algorithm() == digest.SHA256 && (s.Env == "" || s.Env.Validate() == nil && s.Env.Algorithm() == digest.SHA256)
}

func (s *checkpointCredentialScope) address(cfg *workspace.UserConfig) (string, error) {
	if cfg == nil {
		return "", nil
	}
	var match *workspace.UserWorkspaceOverlay
	for key, overlay := range cfg.Workspaces {
		origin := workspace.NormalizeGitRemote(key)
		if origin != "" && digest.FromString(origin) == s.Origin {
			if match != nil {
				return "", errors.New("ambiguous workspace credential scope")
			}
			match = &overlay
		}
	}
	return s.overlayAddress(match)
}

func (s *checkpointCredentialScope) overlayAddress(overlay *workspace.UserWorkspaceOverlay) (string, error) {
	if overlay == nil {
		return "", nil
	}
	settings := maps.Clone(overlay.Modules["contributor"].Settings)
	for env, e := range overlay.Env {
		if digest.FromString(env) == s.Env {
			if settings == nil {
				settings = map[string]any{}
			}
			maps.Copy(settings, e.Modules["contributor"].Settings)
			break
		}
	}
	addr, ok := directCheckpointSecret(settings, "githubToken")
	if !ok {
		return "", errors.New("invalid owner credential setting")
	}
	return addr, nil
}

// Dang's private field layout is not part of GraphQL's type information.
// Recognize the installed constructor we know rather than letting the
// receipt choose a destination for an approved Secret.
func checkpointContributorLayout(m *Module) bool {
	s := m.GetSource()
	return m.Name() == "contributor" && s != nil && s.Kind == ModuleSourceKindGit && s.Git != nil && strings.TrimSuffix(strings.TrimPrefix(s.Git.CloneRef, "https://"), ".git") == "github.com/vito/agents" && s.Git.Commit == "bdd7239241c9a9e3864f5dca970e67548ee2950c" && s.SourceRootSubpath == "contributor" && s.SourceSubpath == "contributor" && s.SDK != nil && s.SDK.Source == "dang" && !s.SDK.Debug && len(s.SDK.Config) == 0 && len(s.SDK.Experimental) == 0 && s.Entrypoint == nil && len(s.Dependencies) == 0 && len(s.Toolchains) == 0 && s.Blueprint.Self() == nil
}

// Verify the effective executable inventory before instantiating this known
// pure constructor. An explicit inert argument prevents constructor default
// resolution from ever invoking the destination's provider during restore.
func verifyCheckpointContributor(ctx context.Context, srv *dagql.Server, mod dagql.ObjectResult[*Module], fields map[string]any, restoring bool) error {
	m := mod.Self()
	if !checkpointContributorLayout(m) {
		return errors.New("unsupported contributor credential layout")
	}
	src := m.GetSource()
	if err := src.ContextDirectory.Self().Mount(ctx, src.ContextDirectory, func(root string) error {
		if err := checkpointCheckDangInventory(root, "contributor"); err != nil {
			return err
		}
		for name, hash := range map[string]string{"main.dang": "5bc029b99ebdde5731fc83c37144261622c2b9a45b7340f54aae38aad063028b", "dagger-module.toml": "62d7f75e419ef7fd4c736e4a3e5cd4e755972f99a2fdc11a2e0597a43f032263"} {
			b, err := os.ReadFile(filepath.Join(root, "contributor", name))
			if err != nil {
				return err
			}
			if err = checkpointCheckDangFile(b, hash); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	inert, err := checkpointAttach(ctx, srv, &Secret{})
	if err != nil {
		return err
	}
	id, err := inert.ID()
	if err != nil {
		return err
	}
	var neutral dagql.AnyObjectResult
	if err = srv.Select(ctx, srv.Root(), &neutral, dagql.Selector{Field: "contributor", Args: []dagql.NamedInput{{Name: "githubToken", Value: dagql.Opt(dagql.NewID[*Secret](id))}}}); err != nil {
		return err
	}
	v, ok := dagql.UnwrapAs[*ModuleObject](neutral)
	if !ok {
		return errors.New("missing destination contributor receiver")
	}
	expected := maps.Clone(v.Fields)
	actual := maps.Clone(fields)
	if _, ok := expected["token"].(dagql.ObjectResult[*Secret]); !ok {
		return errors.New("unexpected contributor receiver credential field")
	}
	readonly, ok := fields["readOnlyMode"].(bool)
	if !ok || fields["remote"] != expected["remote"] {
		return errors.New("invalid contributor receiver state or credential target")
	}
	expected["readOnlyMode"] = readonly
	if restoring {
		if len(fields) != 3 || fields["token"] != nil {
			return errors.New("unexpected fields in credentialed tool state")
		}
		expected["token"] = nil
		maps.Copy(fields, expected)
		return nil
	}
	delete(expected, "token")
	delete(actual, "token")
	if !reflect.DeepEqual(expected, actual) {
		return errors.New("stored contributor receiver differs from verified constructor state")
	}
	return nil
}

func checkpointSecretSetting(m *Module) (slot, addr string, ok bool) {
	if m == nil || !m.ContextSource.Valid || m.GetSource() == nil || m.ContextSource.Value.Self() != m.GetSource() || len(m.LegacyArgCustomizations) != 0 {
		return
	}
	obj, yes := m.MainObject()
	if !yes || !obj.Constructor.Valid {
		return
	}
	for _, p := range obj.Constructor.Value.Self().Args {
		a := p.Self()
		if a.TypeDef.Self().ToType().Name() != "Secret" || a.TypeDef.Self().Kind != TypeDefKindObject {
			continue
		}
		if slot != "" || !a.TypeDef.Self().Optional {
			return "", "", false
		}
		slot = a.Name
	}
	if slot != "githubToken" || !checkpointContributorLayout(m) {
		return "", "", false
	}
	addr, ok = directCheckpointSecret(m.WorkspaceConfig, slot)
	return slot, addr, ok
}

func directCheckpointSecret(settings map[string]any, slot string) (addr string, ok bool) {
	for k, v := range settings {
		if !strings.EqualFold(k, slot) {
			continue
		}
		s, yes := v.(string)
		scheme, path, _ := strings.Cut(s, "://")
		if !yes || addr != "" || path == "" || strings.Contains(s, "?") || (scheme != "cmd" && scheme != "file" && scheme != "env") {
			return "", false
		}
		addr = s
	}
	return addr, true
}

// Recognize exactly the normal workspace asModule options. If a new option
// influenced this module the full variant won't match; use the ordinary
// exact descriptor instead. Replace only the single Secret setting.
func checkpointCredentialVariant(m *Module, slot string) (string, bool) {
	cfg := maps.Clone(m.WorkspaceConfig)
	var full, neutral string
	if len(cfg) > 0 {
		b, err := json.Marshal(cfg)
		if err != nil {
			return "", false
		}
		full = string(b)
		for k := range cfg {
			if strings.EqualFold(slot, k) {
				delete(cfg, k)
			}
		}
		if len(cfg) > 0 {
			b, _ = json.Marshal(cfg)
			neutral = string(b)
		}
	}
	for _, name := range []string{"", m.Name()} {
		key := func(config string) string {
			return hashutil.HashStrings("asModuleVariant", "", "false", name, strconv.FormatBool(m.LegacyDefaultPath), config, strconv.FormatBool(m.DefaultsFromDotEnv), "").String()
		}
		if key(full) == m.AsModuleVariantDigest {
			return hashutil.HashStrings("checkpoint-configured-secret", slot, key(neutral)).String(), true
		}
	}
	return "", false
}

// Match a typed, attached field against the configured input of this actual
// constructor. A different Secret, a raw ID string, or an explicit argument
// (even the same Secret as the setting) does not establish a binding.
func sourceCheckpointSlot(ctx context.Context, obj dagql.AnyObjectResult) (*checkpointCredentialSlot, *Secret) {
	if !acceptsInstalledModules(ctx) || obj == nil {
		return nil, nil
	}
	m, ok := dagql.UnwrapAs[*ModuleObject](obj)
	if !ok || m == nil || m.Module.Self() == nil || m.ArtifactView != nil || m.CollectionBase != nil {
		return nil, nil
	}
	if r := m.restoredSlot; r != nil {
		return &r.slot, r.current()
	}
	mod := m.Module.Self()
	setting, addr, ok := checkpointSecretSetting(mod)
	if !ok || addr == "" {
		return nil, nil
	}
	f, err := obj.ResultCall()
	if err != nil || f == nil || f.Kind != dagql.ResultCallKindField || f.Field != mod.Namer().FieldName(mod.Name()) || f.Module == nil {
		return nil, nil
	}
	var proof string
	for _, a := range f.ImplicitInputs {
		if a.Name == configuredSecretInput+setting && a.Value != nil {
			proof = a.Value.StringValue
		}
	}
	main, _ := mod.MainObject()
	ctor := main.Constructor.Value.Self()
	arg, ok := ctor.LookupArg(setting)
	if !ok || m.TypeDef == nil || main.Name != m.TypeDef.Name || proof == "" {
		return nil, nil
	}
	fn := &ModuleFunction{mod: m.Module, objDef: main, metadata: ctor}
	var stamp constructorCredentialStamp
	if json.Unmarshal([]byte(proof), &stamp) != nil || stamp.Proof == "" || !stamp.Scope.valid() || stamp.Paths.Validate() != nil || stamp.Proof != fn.newUserDefault(arg.Self(), addr).constructorSecretSlot(ctx, stamp) {
		return nil, nil
	}
	scope := stamp.Scope
	var row uint64
	for _, a := range f.Args {
		if a.Name == setting && a.Value != nil && a.Value.Kind == dagql.ResultCallLiteralKindResultRef && a.Value.ResultRef != nil {
			row = a.Value.ResultRef.ResultID
		}
	}
	if row == 0 {
		return nil, nil
	}
	for name, v := range m.Fields {
		if name != "token" {
			continue
		}
		s, ok := v.(dagql.ObjectResult[*Secret])
		if !ok || s.Self() == nil || s.Self().Handle == "" {
			continue
		}
		id, err := s.ID()
		if err == nil && id != nil && id.EngineResultID() == row {
			return &checkpointCredentialSlot{Setting: setting, Field: name, Scope: scope}, s.Self()
		}
	}
	return nil, nil
}

func mappedCheckpointResource(ctx context.Context, obj dagql.AnyObjectResult, reqs []dagql.SessionResourceHandle) bool {
	if len(reqs) != 1 || !acceptsInstalledModules(ctx) {
		return false
	}
	match := func(o dagql.AnyObjectResult) bool {
		slot, s := sourceCheckpointSlot(ctx, o)
		return slot != nil && s != nil && s.Handle == reqs[0]
	}
	if tip, ok := obj.(dagql.ObjectResult[*LLM]); ok {
		if tip.Self() == nil || tip.Self().mcp == nil {
			return false
		}
		m := tip.Self().mcp
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, b := range m.boundTools {
			if match(b.object) {
				return true
			}
		}
		return false
	}
	return match(obj)
}

// Determine which owner setting may vary before comparing the opening
// workspace. On read, verify the actual module independently first, without
// evaluating its constructor. All other user config remains part of the match.
func (r *CheckpointSnapshotReader) prepareCredentialSlots(ctx context.Context, roster *checkpointRoster) error {
	slots := map[string]string{}
	r.installed.credentialSettings = slots
	for _, agent := range roster.Agents {
		c, ok := dagql.UnwrapAs[*frozen[*checkpointConversation]](agent.Conversation.value)
		if !ok {
			continue
		}
		for _, t := range c.State.Tools {
			o, ok := dagql.UnwrapAs[*frozen[*checkpointDangObject]](t.Value.value)
			if !ok || o.State.Credential == nil {
				continue
			}
			p := o.State
			if p.Module == nil || p.Module.Installed == "" {
				return errors.New("credential requires an installed module")
			}
			if p.Credential.Field != "token" || p.Credential.Setting != "githubToken" || p.Module.Name != "contributor" {
				return errors.New("unsupported configured credential layout")
			}
			if p.Module.Captured != nil {
				// moduleObject checks the actual captured implementation, layout
				// and empty field; no destination discovery or host reads here.
				if !p.Credential.Scope.valid() {
					return errors.New("invalid captured credential scope")
				}
				continue
			}
			if p.Credential.Scope != nil {
				return errors.New("unexpected scope on legacy credential slot")
			}
			slots[p.Module.Name] = p.Credential.Setting
			r.opening.slots = slots
			ws, ok := dagql.UnwrapAs[*frozen[*checkpointWorkspace]](c.State.Workspace.value)
			if !ok || ws.State.Opening == nil {
				return errors.New("credential binding requires an opening checkout")
			}
			probe := context.WithValue(ctx, openingBaseKey{}, *ws.State.Opening)
			if _, err := r.opening.snapshot(probe, r.srv); err != nil {
				return err
			}
			if r.opening.match != *ws.State.Opening {
				return errors.New("credentialed opening checkout mismatch")
			}
			mod, err := r.installed.resolve(ctx, r.srv, r.opening, p.Module)
			if err != nil {
				return err
			}
			setting, _, ok := checkpointSecretSetting(mod.Self())
			if !ok || setting != p.Credential.Setting {
				return errors.New("invalid installed credential setting")
			}
			slots[mod.Self().Name()] = setting
		}
	}
	if len(slots) > 0 {
		r.opening.slots = slots
		var err error
		r.opening.match, err = checkoutMatchWithSlots(ctx, r.opening.value.Self(), slots)
		return err
	}
	return nil
}

// Both call preparation and SDK conversion must check the actual function
// being dispatched. The class name of a rewrapped receiver is not authority.
func (fn *ModuleFunction) checkpointCredentialFor(obj *ModuleObject) (*restoredCheckpointSlot, error) {
	if obj == nil || obj.restoredSlot == nil {
		return nil, nil
	}
	if fn == nil || fn.metadata == nil || fn.mod.Self() == nil || fn.mod.Self() != obj.Module.Self() || fn.objDef == nil || fn.objDef.Name != "Contributor" {
		return nil, errors.New("restored credential receiver requires its verified module implementation")
	}
	switch fn.metadata.OriginalName {
	case "gh", "reviewComments":
		return obj.restoredSlot, nil
	case "comment", "updateComment", "gistSync":
		if readonly, ok := obj.Fields["readOnlyMode"].(bool); ok && !readonly {
			return obj.restoredSlot, nil
		}
	}
	return nil, nil
}

func (fn *ModuleFunction) checkpointCredential(ctx context.Context, obj *ModuleObject) (s dagql.ObjectResult[*Secret], err error) {
	slot, err := fn.checkpointCredentialFor(obj)
	if err != nil || slot == nil {
		return s, err
	}
	return slot.resolve(ctx, fn)
}

type checkpointDispatchKey struct{}

// RestoredCredentialRequester identifies the verified function actually
// receiving the held Secret. Ordinary binding/recipe loads have no such
// requester: the module driving the agent loop is not its tool module.
func RestoredCredentialRequester(ctx context.Context) (dagql.ObjectResult[*Module], string) {
	if fn, ok := ctx.Value(checkpointDispatchKey{}).(*ModuleFunction); ok {
		return fn.mod, fn.objDef.Name + "." + fn.metadata.OriginalName
	}
	return dagql.ObjectResult[*Module]{}, ""
}

// Only this incarnation of a restored receiver holds a grant. A new restore
// always starts empty, including after a missing setting or a denial.
type restoredCheckpointSlot struct {
	slot                  checkpointCredentialSlot
	legacy                bool
	addr                  string // only legacy exact-installation receipts
	missing               bool   // freeze absence too: call key and SDK conversion must agree
	mu                    sync.Mutex
	session, owner, agent string
	secret                dagql.ObjectResult[*Secret]
}

func (s *restoredCheckpointSlot) current() *Secret {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secret.Self()
}
func (s *restoredCheckpointSlot) resolve(ctx context.Context, fn *ModuleFunction) (out dagql.ObjectResult[*Secret], err error) {
	if s.legacy && s.addr == "" {
		return out, nil
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return out, err
	}
	agent, ok := CallerAgent(ctx)
	if !ok || agent.Self() == nil {
		return out, errors.New("restored credential requires an agent")
	}
	md, err := q.SecretOwnerMetadata(ctx)
	if err != nil {
		return out, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.secret.Self() != nil || s.missing {
		if md.SessionID != s.session || md.ClientID != s.owner || !s.missing && agent.Self().Handle != s.agent {
			return out, errors.New("restored credential belongs to another caller")
		}
		return s.secret, nil
	}
	addr := s.addr
	if !s.legacy {
		cfg, err := ReadClientUserConfig(ctx, q, md)
		if err != nil {
			return out, errors.New("restored credential owner config unavailable")
		}
		addr, err = s.slot.Scope.address(cfg)
		if err != nil {
			return out, err
		}
		if addr == "" {
			s.missing, s.session, s.owner, s.agent = true, md.SessionID, md.ClientID, agent.Self().Handle
			return out, nil
		}
	}
	err = q.WithHostlessClient(ctx, func(child context.Context) error {
		child = ContextWithRestoredBindingLoad(AgentToContext(child, agent))
		child = context.WithValue(child, checkpointDispatchKey{}, fn)
		deps, err := q.DefaultDeps(child)
		if err != nil {
			return err
		}
		srv, err := deps.Schema(child)
		if err != nil {
			return err
		}
		if err = srv.Select(child, srv.Root(), &out, dagql.Selector{Field: "secret", Args: []dagql.NamedInput{{Name: "uri", Value: dagql.String(addr)}}}); err != nil {
			return err
		}
		held, err := resolveSessionSecret(child, out.Self())
		if err != nil || held == nil || !held.PlaintextHeld || held.URIVal != addr {
			return errors.New("restored credential not approved")
		}
		return nil
	})
	if err != nil {
		return dagql.ObjectResult[*Secret]{}, errors.New("restored credential denied or unavailable")
	}
	s.secret, s.agent, s.owner, s.session = out, agent.Self().Handle, md.ClientID, md.SessionID
	return out, nil
}
