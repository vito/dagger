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

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/util/hashutil"
)

// A direct optional constructor input, not a URI or a resource handle.
// The receipt only names the setting and its position in the receiver.
type checkpointCredentialSlot struct {
	Setting string `json:"setting"`
	Field   string `json:"field"`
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
	for k, v := range m.WorkspaceConfig {
		if !strings.EqualFold(k, slot) {
			continue
		}
		s, yes := v.(string)
		scheme, path, _ := strings.Cut(s, "://")
		if !yes || addr != "" || path == "" || strings.Contains(s, "?") || (scheme != "cmd" && scheme != "file" && scheme != "env") {
			return "", "", false
		}
		addr = s
	}
	return slot, addr, true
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
	if proof != fn.newUserDefault(arg.Self(), addr).constructorSecretSlot(ctx) {
		return nil, nil
	}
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
			return &checkpointCredentialSlot{setting, name}, s.Self()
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
	return slot.resolve(ctx)
}

// Only this incarnation of a restored receiver holds a grant. A new restore
// always starts empty, including after a missing setting or a denial.
type restoredCheckpointSlot struct {
	slot                  checkpointCredentialSlot
	addr                  string
	mu                    sync.Mutex
	session, owner, agent string
	secret                dagql.ObjectResult[*Secret]
}

func (s *restoredCheckpointSlot) current() *Secret {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secret.Self()
}
func (s *restoredCheckpointSlot) resolve(ctx context.Context) (out dagql.ObjectResult[*Secret], err error) {
	if s.addr == "" {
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
	md, err := q.NonModuleParentClientMetadata(ctx)
	if err != nil {
		return out, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.secret.Self() != nil {
		if md.SessionID != s.session || md.ClientID != s.owner || agent.Self().Handle != s.agent {
			return out, errors.New("restored credential belongs to another caller")
		}
		return s.secret, nil
	}
	err = q.WithHostlessClient(ctx, func(child context.Context) error {
		child = ContextWithRestoredBindingLoad(AgentToContext(child, agent))
		deps, err := q.DefaultDeps(child)
		if err != nil {
			return err
		}
		srv, err := deps.Schema(child)
		if err != nil {
			return err
		}
		if err = srv.Select(child, srv.Root(), &out, dagql.Selector{Field: "secret", Args: []dagql.NamedInput{{Name: "uri", Value: dagql.String(s.addr)}}}); err != nil {
			return err
		}
		held, err := resolveSessionSecret(child, out.Self())
		if err != nil || held == nil || !held.PlaintextHeld || held.URIVal != s.addr {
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
