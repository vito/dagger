package core

import (
	"encoding/json"
	"testing"

	"github.com/dagger/dagger/dagql/call"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestInstalledCheckpointBoundToLocalWorkspace(t *testing.T) {
	ctx := withInstalledCheckpointModules(t.Context())
	d := &checkpointDangModule{Name: "dang-dev", Installed: digest.FromString("module").String()}
	require.NoError(t, d.validate(ctx))
	require.ErrorContains(t, d.validate(t.Context()), "local destination")
	d.Manifest.Row = 3
	require.ErrorContains(t, d.validate(ctx), "invalid installed")
	d.Manifest.Row = 0
	d.Name = "https://example.org/another-module"
	require.Error(t, d.validate(ctx))
	d.Name = "dang-dev"
	s := &checkpointModuleSet{modules: &InstalledWorkspaceModules{}}
	_, err := s.resolve(ctx, nil, nil, d)
	require.ErrorContains(t, err, "not installed")
	p := &checkpointExpertise{Module: d, Identity: "role", URI: "dag://dang-dev/agent"}
	field, err := p.checkedField()
	require.NoError(t, err)
	require.Equal(t, "agent", field)
	for _, uri := range []string{"dag://other/agent", "dag://dang-dev/agent?role=chief", "dag://dang-dev/*", "dag://dang-dev/dependency/agent"} {
		p.URI = uri
		_, err = p.checkedField()
		require.Error(t, err)
	}
}

func TestInstalledCheckpointPrivateState(t *testing.T) {
	d := &checkpointDangModule{Name: "context", Installed: digest.FromString("code").String()}
	p := &checkpointDangObject{Module: d, Type: "Context"}
	input := map[string]any{"questionCount": json.Number("9007199254740993"), "blocks": map[string]any{"facts/test": map[string]any{"kind": "FACT", "text": "pending change", "summary": "", "tags": []any{"rotation"}, "pin": true, "answer": nil}}}
	projected, err := d.fields(t.Context(), p.Type, input, nil)
	require.NoError(t, err)
	require.NoError(t, p.storeState(projected))
	wire, err := json.Marshal(p)
	require.NoError(t, err)
	var decoded checkpointDangObject
	require.NoError(t, decodeSnapshotJSON(wire, &decoded))
	state, err := decoded.loadState()
	require.NoError(t, err)
	got, err := decoded.Module.fields(t.Context(), decoded.Type, state, nil)
	require.NoError(t, err)
	require.Equal(t, input, got)
	id, err := call.NewEngineResultID(42, call.NewType((&Agent{}).Type())).Encode()
	require.NoError(t, err)
	for _, bad := range []any{map[string]any{"nested": []any{id}}, &Secret{}, map[string]any{collectionBaseField: nil}, map[string]any{id: true}} {
		_, err := checkpointPlainValue(bad)
		require.Error(t, err)
	}
}
