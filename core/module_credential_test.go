package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

type credentialOwnerServer struct {
	argTypeServerBase
	served *SchemaBuilder
	ws     *Workspace
}

func (s *credentialOwnerServer) DefaultDeps(context.Context) (*SchemaBuilder, error) {
	return s.served, nil
}
func (s *credentialOwnerServer) CurrentWorkspace(context.Context) (*Workspace, error) {
	return s.ws, nil
}
func (s *credentialOwnerServer) CurrentServedDeps(context.Context) (*SchemaBuilder, error) {
	return s.served, nil
}
func (s *credentialOwnerServer) NonModuleParentClientMetadata(ctx context.Context) (*engine.ClientMetadata, error) {
	return engine.ClientMetadataFromContext(ctx)
}
func (s *credentialOwnerServer) WithHostlessClient(ctx context.Context, f func(context.Context) error) error {
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return err
	}
	return f(engine.ContextWithClientMetadata(ctx, &engine.ClientMetadata{SessionID: md.SessionID, ClientID: "hostless"}))
}

// Exercise the constructor's real dynamic-input path. The address and secret
// fields stand in for the provider, and assert which client each route uses.
func TestConfiguredConstructorSecret(t *testing.T) {
	f := newModuleOwnershipTest(t)
	owner := &credentialOwnerServer{argTypeServerBase: f.root.Server, ws: &Workspace{userConfigKey: "example.org/project"}}
	f.root.Server = owner
	for _, class := range []dagql.ObjectType{dagql.NewClass[*Directory](f.dag), dagql.NewClass[*Secret](f.dag), dagql.NewClass[*Address](f.dag), dagql.NewClass[*Agent](f.dag)} {
		f.dag.InstallObject(class)
	}
	dagql.Fields[*Query]{dagql.Func("address", func(_ context.Context, _ *Query, a struct{ Value string }) (*Address, error) {
		return &Address{Value: a.Value}, nil
	})}.Install(f.dag)
	sourceReads := 0
	dagql.Fields[*Address]{dagql.Func("secret", func(ctx context.Context, a *Address, _ struct{}) (*Secret, error) {
		sourceReads++
		require.Equal(t, "env://A", a.Value)
		require.False(t, IsRestoredBindingLoad(ctx))
		return &Secret{Handle: "fixture"}, nil
	})}.Install(f.dag)
	allowed := true
	attempts := 0
	dagql.Fields[*Query]{dagql.Func("secret", func(ctx context.Context, _ *Query, a struct{ URI string }) (*Secret, error) {
		attempts++
		md, err := engine.ClientMetadataFromContext(ctx)
		require.NoError(t, err)
		require.Equal(t, "hostless", md.ClientID)
		require.True(t, IsRestoredBindingLoad(ctx))
		require.Equal(t, "env://B", a.URI)
		if !allowed {
			return nil, errors.New("approval denied")
		}
		require.NoError(t, f.cache.BindSessionResource(ctx, md.SessionID, md.ClientID, "approved-B", &Secret{PlaintextHeld: true, URIVal: a.URI, PlaintextVal: []byte("fixture B")}))
		return &Secret{Handle: "approved-B"}, nil
	}).WithInput(dagql.PerCallInput)}.Install(f.dag)
	ctx := dagql.ContextWithServer(f.session("A"), f.dag)
	module := f.module(ctx, "Fixture", moduleOwnershipModuleOpts{explicitConstructor: true})
	m := module.Self()
	src := m.GetSource()
	src.Kind = ModuleSourceKindGit
	src.SDK = &SDKConfig{Source: "dang"}
	src.Git = &GitModuleSource{Commit: strings.Repeat("1", 40), CloneRef: "https://example.org/module"}
	src.ContextDirectory = newTypeDefDetachedResult(t, f.dag, "fixture-source-tree", &Directory{})
	m.ContextSource = m.Source
	m.Definition = dagql.NonNull(newTypeDefDetachedResult(t, f.dag, "fixture-definition", &Module{}))
	m.WorkspaceConfig = map[string]any{"token": "env://A"}
	obj, ok := m.MainObject()
	require.True(t, ok)
	typ := newTypeDefDetachedResult(t, f.dag, "secret-arg-type", (&TypeDef{}).WithObjectTypeDef(newTypeDefDetachedResult(t, f.dag, "secret-type", NewObjectTypeDef("Secret", "", nil))))
	arg := NewFunctionArg("token", typ, "", nil, "", "", nil, nil)
	ctor := obj.Constructor.Value.Self()
	ctor.Args = dagql.ObjectResultArray[*FunctionArg]{newTypeDefDetachedResult(t, f.dag, "token-arg", arg)}
	owner.served = NewSchemaBuilder(f.root, []Mod{NewUserMod(module)}).ClientOwned()
	owner.served.lazilyLoadedServer = f.dag
	fn := &ModuleFunction{mod: module, metadata: ctor, objDef: obj}
	req := &dagql.CallRequest{ResultCall: &dagql.ResultCall{}}
	args := map[string]dagql.Input{}
	require.NoError(t, fn.DynamicInputsForCall(ctx, nil, args, "", req))
	require.Equal(t, 1, sourceReads)
	var proof digest.Digest
	for _, a := range req.ImplicitInputs {
		if a.Name == configuredSecretInput+"token" {
			proof = digest.Digest(a.Value.StringValue)
		}
	}
	require.NoError(t, proof.Validate())
	require.NotNil(t, args["token"])
	explicit := &dagql.CallRequest{ResultCall: &dagql.ResultCall{Args: req.Args}}
	require.NoError(t, fn.DynamicInputsForCall(ctx, nil, args, "", explicit))
	require.Equal(t, 1, sourceReads)
	for _, a := range explicit.ImplicitInputs {
		require.NotEqual(t, configuredSecretInput+"token", a.Name)
	}

	ctx = AgentToContext(dagql.ContextWithServer(f.session("B"), f.dag), newTypeDefDetachedResult(t, f.dag, "caller-agent", &Agent{Handle: "fixture-agent"}))
	// Runtime selection supplies the destination installation. Only the
	// stamp crosses the boundary in this experiment, never A's locator.
	m.WorkspaceConfig = map[string]any{"token": "env://B"}
	got, err := resolveRestoredConstructorSecret(ctx, module, "token", proof)
	require.NoError(t, err)
	require.Equal(t, dagql.SessionResourceHandle("approved-B"), got.Self().Handle)
	val, err := got.Self().Plaintext(ctx)
	require.NoError(t, err)
	require.Equal(t, []byte("fixture B"), val)
	allowed = false
	_, err = resolveRestoredConstructorSecret(ctx, module, "token", proof)
	require.ErrorContains(t, err, "approval denied")
	owner.ws.userConfigKey = "example.org/unrelated"
	_, err = resolveRestoredConstructorSecret(ctx, module, "token", proof)
	require.ErrorContains(t, err, "no matching")
	owner.ws.userConfigKey = "example.org/project"
	src.Git.CloneRef = "https://example.org/other"
	_, err = resolveRestoredConstructorSecret(ctx, module, "token", proof)
	require.ErrorContains(t, err, "no matching")
	src.Git.CloneRef = "https://example.org/module"
	delete(m.WorkspaceConfig, "token")
	_, err = resolveRestoredConstructorSecret(ctx, module, "token", proof)
	require.ErrorContains(t, err, "no matching")
	require.Equal(t, 2, attempts, "no provider calls on missing/wrong installation")
}
