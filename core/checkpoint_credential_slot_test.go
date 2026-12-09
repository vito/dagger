package core

import (
	"encoding/json"
	"testing"

	"github.com/dagger/dagger/core/workspace"
	"github.com/dagger/dagger/util/hashutil"
	"github.com/stretchr/testify/require"
)

func TestRestoredCredentialDispatch(t *testing.T) {
	f := newModuleOwnershipTest(t)
	m := newTypeDefDetachedResult(t, f.dag, "verified-contributor", &Module{NameField: "contributor"})
	other := newTypeDefDetachedResult(t, f.dag, "other-contributor", &Module{NameField: "contributor"})
	o := &ModuleObject{Module: m, restoredSlot: &restoredCheckpointSlot{}, Fields: map[string]any{"readOnlyMode": false}}
	fn := &ModuleFunction{mod: m, objDef: &ObjectTypeDef{Name: "Contributor"}, metadata: &Function{}}
	for _, name := range []string{"gh", "comment", "updateComment", "gistSync", "reviewComments"} {
		fn.metadata.OriginalName = name
		slot, err := fn.checkpointCredentialFor(o)
		require.NoError(t, err)
		require.Same(t, o.restoredSlot, slot)
	}
	for _, name := range []string{"pushBranch", "unmount", "mount", "checkout", "agent", "readonly", "asReadOnly"} {
		fn.metadata.OriginalName = name
		slot, err := fn.checkpointCredentialFor(o)
		require.NoError(t, err)
		require.Nil(t, slot)
	}
	o.Fields["readOnlyMode"] = true
	fn.metadata.OriginalName = "comment"
	slot, err := fn.checkpointCredentialFor(o)
	require.NoError(t, err)
	require.Nil(t, slot)
	fn.mod = other
	fn.metadata.OriginalName = "gh"
	slot, err = fn.checkpointCredentialFor(o)
	require.Error(t, err)
	require.Nil(t, slot)
}

func TestCheckpointSavedCredentialScope(t *testing.T) {
	// The captured workspace is not the one selected by the restoring CLI.
	ws := &Workspace{userConfigKey: "example.org/original", selectedEnv: "work"}
	scope := checkpointOwnerScope(ws)
	require.True(t, scope.valid())
	cfg, err := workspace.ParseUserConfig([]byte(`
[workspaces."example.org/new-checkout".modules.contributor.settings]
githubToken = "env://WRONG_WORKSPACE"
[workspaces."https://example.org/original.git".modules.contributor]
source = "./unrelated-new-module"
pin = "different-version"
[workspaces."https://example.org/original.git".modules.contributor.settings]
githubToken = "env://OWNER_DEFAULT"
[workspaces."https://example.org/original.git".env.work.modules.contributor.settings]
githubToken = "cmd://owner-work-provider"
`))
	require.NoError(t, err)
	overlay := cfg.Workspaces["https://example.org/original.git"]
	ws.SetUserConfigOverlay(&overlay)
	require.Equal(t, scope, checkpointConfiguredOwnerScope(ws, cfg, "cmd://owner-work-provider"))
	require.Nil(t, checkpointConfiguredOwnerScope(ws, nil, "cmd://owner-work-provider"), "a replayed overlay isn't an owner setting")
	require.Nil(t, checkpointConfiguredOwnerScope(ws, cfg, "env://WRONG_WORKSPACE"))
	addr, err := scope.address(cfg)
	require.NoError(t, err)
	require.Equal(t, "cmd://owner-work-provider", addr)
	ws.selectedEnv = "other"
	addr, err = checkpointOwnerScope(ws).address(cfg)
	require.NoError(t, err)
	require.Equal(t, "env://OWNER_DEFAULT", addr)

	wire, err := json.Marshal(checkpointCredentialSlot{Setting: "githubToken", Field: "token", Scope: scope})
	require.NoError(t, err)
	require.NotContains(t, string(wire), "provider")
	require.NotContains(t, string(wire), "example.org")
	require.NotContains(t, string(wire), "work")
	var next checkpointCredentialSlot
	require.NoError(t, json.Unmarshal(wire, &next))
	require.Equal(t, scope, next.Scope)
	// Missing settings remain optional; malformed/ambiguous owner settings
	// do not fall through to a default provider or another workspace.
	addr, err = scope.address(nil)
	require.NoError(t, err)
	require.Empty(t, addr)
	cfg.Workspaces["example.org/original"] = workspace.UserWorkspaceOverlay{}
	_, err = scope.address(cfg)
	require.ErrorContains(t, err, "ambiguous")
	delete(cfg.Workspaces, "https://example.org/original.git")
	addr, err = scope.address(cfg)
	require.NoError(t, err)
	require.Empty(t, addr)
	cfg.Workspaces["example.org/original"] = workspace.UserWorkspaceOverlay{Modules: map[string]workspace.EnvModuleOverlay{"contributor": {Settings: map[string]any{"githubToken": "https://not-a-secret"}}}}
	_, err = scope.address(cfg)
	require.ErrorContains(t, err, "invalid owner credential")
}

func TestCheckpointConfiguredSecretVariant(t *testing.T) {
	variant := func(token, remote string) string {
		cfg := map[string]any{"remote": remote}
		if token != "" {
			cfg["token"] = token
		}
		raw, err := json.Marshal(cfg)
		require.NoError(t, err)
		m := &Module{NameField: "x", WorkspaceConfig: cfg, AsModuleVariantDigest: hashutil.HashStrings("asModuleVariant", "", "false", "x", "false", string(raw), "false", "").String()}
		v, ok := checkpointCredentialVariant(m, "token")
		require.True(t, ok)
		m.AsModuleVariantDigest = "unrecognized"
		_, ok = checkpointCredentialVariant(m, "token")
		require.False(t, ok)
		return v
	}
	source := variant("env://A", "repo")
	require.Equal(t, source, variant("cmd://B", "repo"))
	require.Equal(t, source, variant("", "repo"))
	require.NotEqual(t, source, variant("env://A", "another"))
}

func TestCheckpointOpeningCredentialOverlay(t *testing.T) {
	o := &workspace.UserWorkspaceOverlay{Modules: map[string]workspace.EnvModuleOverlay{"tool": {Pin: "pinned", Source: "code", Settings: map[string]any{"token": "env://A", "other": "env://other"}}}}
	slots := map[string]string{"tool": "token"}
	clean, err := checkpointOpeningOverlay(o, slots)
	require.NoError(t, err)
	require.NotContains(t, clean, "env://A")
	require.Contains(t, clean, "env://other")
	require.Contains(t, clean, "pinned")
	require.Contains(t, clean, "code")
	require.Equal(t, "env://A", o.Modules["tool"].Settings["token"])
	unchanged, err := checkpointOpeningOverlay(o, map[string]string{"another": "token"})
	require.NoError(t, err)
	require.Contains(t, unchanged, "env://A")
	o.Modules["tool"] = workspace.EnvModuleOverlay{Settings: map[string]any{"token": "cmd://B"}}
	clean, err = checkpointOpeningOverlay(o, slots)
	require.NoError(t, err)
	require.Empty(t, clean)
}
