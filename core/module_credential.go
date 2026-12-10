package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/dagger/dagger/core/workspace"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/opencontainers/go-digest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ReadClientUserConfig reads only the config file declared by the given
// host client. The caller must resolve that client's metadata independently
// of any settings, paths or other inputs provided by a module or checkpoint.
func ReadClientUserConfig(ctx context.Context, query *Query, hostMD *engine.ClientMetadata) (*workspace.UserConfig, error) {
	if hostMD.UserConfigPath == "" {
		return nil, nil
	}
	hostCtx := engine.ContextWithClientMetadata(ctx, hostMD)
	bk, err := query.Engine(hostCtx)
	if err != nil {
		return nil, fmt.Errorf("engine client: %w", err)
	}
	data, err := bk.ReadCallerHostFile(hostCtx, hostMD.UserConfigPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || status.Code(err) == codes.NotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("reading user config %s: %w", hostMD.UserConfigPath, err)
	}
	cfg, err := workspace.ParseUserConfig(data)
	if err != nil {
		return nil, fmt.Errorf("parsing user config %s: %w", hostMD.UserConfigPath, err)
	}
	return cfg, nil
}

// A comparison on a constructor call, not a property of a content-addressed
// Secret. An explicitly supplied Secret can have exactly the same handle.
// This evidence is NOT a portability exemption for any result of the call.
const configuredSecretInput = "configuredSecretSlot:"

func coreField(srv *dagql.Server, typ, field string) bool {
	class, ok := srv.ObjectType(typ)
	if !ok {
		return false
	}
	spec, ok := class.FieldSpec(field, srv.View)
	return ok && spec.Module == nil && spec.ModuleProvider == nil
}

// Observe the exact schema, address and result used by the default resolver,
// not a second resolution after the module or workspace may have changed.
// A main module can shadow Query.secret. Don't inspect the handle's current
// resource binding to reconstruct its origin: two independent input slots
// may legitimately resolve to the same Secret ID.
func (ud *UserDefault) configuredSecretProof(ctx context.Context, srv *dagql.Server, addr *Address, result dagql.AnyObjectResult) string {
	if !coreField(srv, "Address", "secret") || !coreField(srv, "Query", "secret") || addr == nil || addr.Value != ud.UserInput {
		return ""
	}
	secret, ok := result.(dagql.ObjectResult[*Secret])
	if !ok || secret.Self() == nil || secret.Self().Handle == "" {
		return ""
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return ""
	}
	// Settings resolve with owner metadata. CurrentWorkspace follows the
	// executable scope, whereas CurrentServedDeps follows routed metadata.
	// They must both be the same live host client, not just share a session.
	scope, ok := engine.ClientScopeFromContext(ctx)
	if !ok || scope.ClientID() != md.ClientID || scope.SessionID() != md.SessionID || !scope.Lease().Held() {
		return ""
	}
	sealed, err := scope.Metadata()
	if err != nil || sealed.InertAttachables {
		return ""
	}
	bound, _ := WorkspaceFromContext(ctx)
	ws := bound.Self()
	if ws == nil {
		q, err := CurrentQuery(ctx)
		if err != nil {
			return ""
		}
		ws, err = q.Server.CurrentWorkspace(ctx)
		if err != nil {
			return ""
		}
	}
	origin := checkpointOwnerScope(ws)
	if origin == nil {
		return ""
	}
	if checkpointContributorLayout(ud.Function.mod.Self()) {
		// A workspace can replay or construct its own overlay. Attest only
		// to a direct setting that the actual host owner configured for
		// this workspace. This reads config, not the provider again.
		q, err := CurrentQuery(ctx)
		if err != nil {
			return ""
		}
		owner, err := q.SecretOwnerMetadata(ctx)
		if err != nil || owner.SessionID != sealed.SessionID || owner.ClientID != sealed.ClientID {
			return ""
		}
		// Local checkout metadata contains Git's effective (possibly
		// insteadOf-rewritten) remote URLs; it doesn't attest to the
		// original user-config key. For such a snapshot also require the
		// independently selected key of the host that supplied the overlay.
		if ref, ok := ws.SourceGitRef(); ok && ref.Self() != nil && ref.Self().Repo.Self() != nil && ref.Self().Repo.Self().UpstreamRemote != nil {
			live, err := q.Server.CurrentWorkspace(ctx)
			if err != nil || live.UserConfigKey() == "" || digest.FromString(live.UserConfigKey()) != origin.Origin {
				return ""
			}
		}
		cfg, err := ReadClientUserConfig(ctx, q, owner)
		if err != nil {
			return ""
		}
		origin = checkpointConfiguredOwnerScope(ws, cfg, ud.UserInput)
		if origin == nil {
			return ""
		}
	}
	paths, _ := json.Marshal([]string{ws.ConfigFile, ws.Cwd})
	stamp := constructorCredentialStamp{Scope: origin, Paths: digest.FromBytes(paths)}
	stamp.Proof = ud.constructorSecretSlot(ctx, stamp)
	if stamp.Proof == "" {
		return ""
	}
	b, _ := json.Marshal(stamp)
	return string(b)
}

// Engine-only implicit input. All comparisons are made without decoding a
// call recipe or consulting the workspace the checkpointing CLI is now in.
type constructorCredentialStamp struct {
	Scope *checkpointCredentialScope `json:"scope"`
	Paths digest.Digest              `json:"paths"`
	Proof string                     `json:"proof"`
}

// The address must be the single direct workspace setting, not an artifact
// recipe, .env expansion, fallback or cacheKey alias. No locator, locator
// hash, token, resource handle or approval contributes to the stamp.
func (ud *UserDefault) constructorSecretSlot(ctx context.Context, stamp constructorCredentialStamp) string {
	m := ud.Function.mod.Self()
	src := m.GetSource()
	if src == nil || src.Kind != ModuleSourceKindGit || src.Git == nil || !IsFullGitSHA(src.Git.Commit) || src.SDK == nil || src.SDK.Source != "dang" || src.SDK.Debug || src.Entrypoint != nil || !m.Definition.Valid || !m.ContextSource.Valid || m.ContextSource.Value.Self() != src {
		return ""
	}
	if src.ContextDirectory.Self() == nil || len(src.Dependencies) != 0 || src.Blueprint.Self() != nil || len(src.Toolchains) != 0 || (src.UserDefaults != nil && len(src.UserDefaults.Environ) != 0) {
		return ""
	}
	arg := ud.Arg
	obj, ok := m.MainObject()
	if !ok || ud.Function.objDef == nil || ud.Function.metadata.Name != "" || obj.Name != ud.Function.objDef.Name || !obj.Constructor.Valid {
		return ""
	}
	matches := 0
	for k, v := range m.WorkspaceConfig {
		if strings.EqualFold(k, arg.Name) || strings.EqualFold(k, arg.OriginalName) {
			s, ok := v.(string)
			if !ok || s != ud.UserInput {
				return ""
			}
			matches++
		}
	}
	scheme, path, _ := strings.Cut(ud.UserInput, "://")
	if matches != 1 || path == "" || strings.Contains(ud.UserInput, "?") || (scheme != "env" && scheme != "file" && scheme != "cmd") {
		return ""
	}
	// Observe only attached identities; never force another filesystem read.
	implementation, err := src.ContextDirectory.ContentPreferredDigest(ctx)
	if err != nil {
		return ""
	}
	definition, err := m.Definition.Value.ContentPreferredDigest(ctx)
	if err != nil {
		return ""
	}
	g := src.Git
	data, _ := json.Marshal([]any{"constructor-secret/v3", stamp.Scope, stamp.Paths, m.Name(), arg.Name, src.ModuleOriginalName, src.SourceRootSubpath, src.SourceSubpath, src.EngineVersion, src.DangVersion, g.CloneRef, g.Symbolic, g.Commit, g.Ref, g.Version, g.Selector, implementation, definition})
	return digest.FromBytes(data).String()
}
