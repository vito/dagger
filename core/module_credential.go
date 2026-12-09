package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/opencontainers/go-digest"
)

// A comparison on a constructor call, not a property of a content-addressed
// Secret. An explicitly supplied Secret can have exactly the same handle.
// This evidence is NOT a portability exemption for any result of the call.
const configuredSecretInput = "configuredSecretSlot:"

// A proof contains neither the address nor its hash. Neither selects the
// destination module, argument or provider. This key identifies code and the
// owner workspace, not mutable module state: checkpoint matching still needs
// its own full module/configuration verification.
func configuredSecretProof(origin, config, cwd, env, module, slot string, src *ModuleSource, implementation, definition digest.Digest) digest.Digest {
	g := src.Git
	data, _ := json.Marshal([]any{"constructor-secret/v1", origin, config, cwd, env, module, slot, src.ModuleOriginalName, src.SourceRootSubpath, src.SourceSubpath, src.EngineVersion, src.DangVersion, g.CloneRef, g.Symbolic, g.Commit, g.Ref, g.Version, g.Selector, implementation, definition})
	return digest.FromBytes(data)
}

// Select only an unambiguous direct provider setting. In particular, do not
// follow an artifact recipe, expand .env, or reinterpret a cacheKey query as
// authority. Unsupported settings keep their ordinary constructor behavior.
func configuredSecretAddress(mod *Module, arg *FunctionArg) (string, bool) {
	if mod == nil || arg == nil || arg.TypeDef.Self() == nil || arg.TypeDef.Self().Kind != TypeDefKindObject || !arg.TypeDef.Self().AsObject.Valid || arg.TypeDef.Self().AsObject.Value.Self().Name != "Secret" {
		return "", false
	}
	var addr string
	for key, val := range mod.WorkspaceConfig {
		if !strings.EqualFold(key, arg.Name) && !strings.EqualFold(key, arg.OriginalName) {
			continue
		}
		s, ok := val.(string)
		scheme, path, found := strings.Cut(s, "://")
		if addr != "" || !ok || !found || path == "" || strings.Contains(s, "?") || (scheme != "env" && scheme != "file" && scheme != "cmd") {
			return "", false
		}
		addr = s
	}
	return addr, addr != ""
}

// mod is independently selected by engine code, never from a proof. Require
// the owner's actual served installation, not an agent-selected workspace or
// a module of the same name constructed from other source or settings.
func installedSecretSlot(ctx context.Context, mod dagql.ObjectResult[*Module], slot string) (digest.Digest, string, bool) {
	m := mod.Self()
	if m == nil || !m.Definition.Valid || !m.Source.Valid || !m.ContextSource.Valid || m.ContextSource.Value.Self() != m.GetSource() {
		return "", "", false
	}
	src := m.GetSource()
	if src == nil || src.Kind != ModuleSourceKindGit || src.Git == nil || !IsFullGitSHA(src.Git.Commit) || src.SDK == nil || src.SDK.Source != "dang" || src.SDK.Debug || src.Entrypoint != nil {
		return "", "", false
	}
	obj, ok := m.MainObject()
	if !ok || !obj.Constructor.Valid {
		return "", "", false
	}
	arg, ok := obj.Constructor.Value.Self().LookupArg(slot)
	if !ok || arg.Self().Name != slot {
		return "", "", false
	}
	addr, ok := configuredSecretAddress(m, arg.Self())
	if !ok {
		return "", "", false
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return "", "", false
	}
	owner, err := q.NonModuleParentClientMetadata(ctx)
	if err != nil {
		return "", "", false
	}
	ownerCtx := engine.ContextWithClientMetadata(ctx, owner)
	deps, err := q.Server.CurrentServedDeps(ownerCtx)
	if err != nil || deps == nil {
		return "", "", false
	}
	installed, ok := deps.Lookup(m.Name())
	if !ok || installed.ModuleResult().Self() != m {
		return "", "", false
	}
	ws, err := q.Server.CurrentWorkspace(ownerCtx)
	if err != nil || WorkspaceOrigin(ws) == "" {
		return "", "", false
	}
	// Use the attached source context identity, not a new filesystem digest
	// or .env expansion: observing provenance must not force another read.
	if src.ContextDirectory.Self() == nil || len(src.Dependencies) != 0 || src.Blueprint.Self() != nil || len(src.Toolchains) != 0 || (src.UserDefaults != nil && len(src.UserDefaults.Environ) != 0) {
		return "", "", false
	}
	implementation, err := src.ContextDirectory.ContentPreferredDigest(ctx)
	if err != nil {
		return "", "", false
	}
	definition, err := m.Definition.Value.ContentPreferredDigest(ctx)
	if err != nil {
		return "", "", false
	}
	return configuredSecretProof(WorkspaceOrigin(ws), ws.ConfigFile, ws.Cwd, ws.SelectedEnv(), m.Name(), slot, src, implementation, definition), addr, true
}

// resolveRestoredConstructorSecret is engine-only. A future consumer must
// supply a trusted installed module and declared slot independently of the
// proof. No source address/handle, cached approval, or secret recipe is used.
// It is intentionally NOT wired into generic receipt decoding or checkpoint
// projection: proof of an input says nothing about what consumed it.
func resolveRestoredConstructorSecret(ctx context.Context, mod dagql.ObjectResult[*Module], slot string, proof digest.Digest) (secret dagql.ObjectResult[*Secret], err error) {
	got, addr, ok := installedSecretSlot(ctx, mod, slot)
	if !ok || got != proof {
		return secret, errors.New("no matching installed constructor credential")
	}
	return mintRestoredConstructorSecret(ctx, addr)
}

func mintRestoredConstructorSecret(ctx context.Context, addr string) (secret dagql.ObjectResult[*Secret], err error) {
	agent, ok := CallerAgent(ctx)
	if !ok {
		return secret, errors.New("restored constructor credential requires an agent")
	}
	q, err := CurrentQuery(ctx)
	if err != nil {
		return secret, err
	}
	err = q.WithHostlessClient(ctx, func(child context.Context) error {
		// A nested module may carry its caller through the function-call
		// record rather than an ambient loop. Preserve that trusted agent
		// across the new hostless child scope, which has no function call.
		child = ContextWithRestoredBindingLoad(AgentToContext(child, agent))
		// Select only the engine's Query.secret, never a main module's
		// method of the same name in a caller-provided schema.
		deps, err := q.DefaultDeps(child)
		if err != nil {
			return err
		}
		srv, err := deps.Schema(child)
		if err != nil {
			return err
		}
		if err := srv.Select(child, srv.Root(), &secret, dagql.Selector{Field: "secret", Args: []dagql.NamedInput{{Name: "uri", Value: dagql.String(addr)}}}); err != nil {
			return err
		}
		// Query.secret can also produce ordinary, unapproved URI-backed
		// Secrets. Never return one of those on this path, even if the
		// context was unable to identify an approval owner.
		resolved, err := resolveSessionSecret(child, secret.Self())
		if err != nil || resolved == nil || !resolved.PlaintextHeld || resolved.URIVal != addr {
			return errors.New("restored constructor credential was not approved")
		}
		return nil
	})
	if err != nil {
		return dagql.ObjectResult[*Secret]{}, err
	}
	return secret, nil
}
