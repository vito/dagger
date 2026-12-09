package core

import (
	"context"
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

func (s *credentialOwnerServer) CurrentWorkspace(context.Context) (*Workspace, error) {
	return s.ws, nil
}
func (s *credentialOwnerServer) CurrentServedDeps(context.Context) (*SchemaBuilder, error) {
	return s.served, nil
}
func (s *credentialOwnerServer) NonModuleParentClientMetadata(ctx context.Context) (*engine.ClientMetadata, error) {
	return engine.ClientMetadataFromContext(ctx)
}

// Exercise call construction with an inert provider. Stamping never reads
// plaintext, changes the SDK argument, or completes a second provider call.
func TestConfiguredConstructorSecret(t *testing.T) {
	f := newModuleOwnershipTest(t)
	owner := &credentialOwnerServer{argTypeServerBase: f.root.Server, ws: &Workspace{userConfigKey: "example.org/project"}}
	f.root.Server = owner
	for _, class := range []dagql.ObjectType{dagql.NewClass[*Directory](f.dag), dagql.NewClass[*Secret](f.dag), dagql.NewClass[*Address](f.dag)} {
		f.dag.InstallObject(class)
	}
	dagql.Fields[*Query]{dagql.Func("address", func(_ context.Context, _ *Query, a struct{ Value string }) (*Address, error) {
		return &Address{Value: a.Value}, nil
	})}.Install(f.dag)
	sourceReads := 0
	dagql.Fields[*Query]{dagql.Func("secret", func(ctx context.Context, _ *Query, a struct{ URI string }) (*Secret, error) {
		sourceReads++
		md, err := engine.ClientMetadataFromContext(ctx)
		require.NoError(t, err)
		require.NoError(t, f.cache.BindSessionResource(ctx, md.SessionID, md.ClientID, "fixture", &Secret{SourceClientID: md.ClientID, URIVal: a.URI}))
		return &Secret{Handle: "fixture"}, nil
	})}.Install(f.dag)
	dagql.Fields[*Address]{dagql.NodeFunc("secret", func(ctx context.Context, a dagql.ObjectResult[*Address], _ struct{}) (s dagql.ObjectResult[*Secret], err error) {
		err = f.dag.Select(ctx, f.dag.Root(), &s, dagql.Selector{Field: "secret", Args: []dagql.NamedInput{{Name: "uri", Value: dagql.String(a.Self().Value)}}})
		return
	})}.Install(f.dag)
	ctx := dagql.ContextWithServer(f.session("A"), f.dag)
	withScope := func(ctx context.Context, id string) context.Context {
		var newLease func(engine.ClientLeaseKind, string) (*engine.ClientLifecycleLease, error)
		newLease = func(kind engine.ClientLeaseKind, owner string) (*engine.ClientLifecycleLease, error) {
			return engine.NewClientLifecycleLease(kind, owner, nil, newLease), nil
		}
		lease, _ := newLease(engine.ClientLeaseRequest, "test")
		t.Cleanup(lease.Release)
		scope, err := engine.NewClientScope(&engine.ClientMetadata{ClientID: id, SessionID: "A"}, lease)
		require.NoError(t, err)
		ctx, err = engine.ContextWithClientScope(ctx, scope)
		require.NoError(t, err)
		return ctx
	}
	ctx = withScope(ctx, "A")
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
	call := func(ctx context.Context, args map[string]dagql.Input, explicit []*dagql.ResultCallArg) ([]*dagql.ResultCallArg, digest.Digest) {
		req := &dagql.CallRequest{ResultCall: &dagql.ResultCall{Args: explicit}}
		require.NoError(t, fn.DynamicInputsForCall(ctx, nil, args, "", req))
		for _, a := range req.ImplicitInputs {
			if a.Name == configuredSecretInput+"token" {
				return req.Args, digest.Digest(a.Value.StringValue)
			}
		}
		return req.Args, ""
	}
	args := map[string]dagql.Input{}
	provided, proof := call(ctx, args, nil)
	require.NoError(t, proof.Validate())
	require.Equal(t, 1, sourceReads)
	_, stamp := call(ctx, args, provided)
	require.Empty(t, stamp)
	require.Equal(t, 1, sourceReads)
	routed := withScope(ctx, "unrelated")
	_, stamp = call(routed, map[string]dagql.Input{}, nil)
	require.Empty(t, stamp)
	// An effective schema with module provenance cannot attest to the builtin.
	shadow := newCoreDagqlServerForTest(t, f.root)
	field := dagql.Func("secret", func(context.Context, *Query, struct{}) (dagql.String, error) { return "", nil })
	field.Spec.Module = &dagql.ResultCallModule{Name: "main"}
	dagql.Fields[*Query]{field}.Install(shadow)
	require.False(t, coreField(shadow, "Query", "secret"))
}
