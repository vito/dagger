package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
	"github.com/stretchr/testify/require"
)

func TestCheckpointDangStringIsNeverAnObjectReference(t *testing.T) {
	// This description is *literally* a decodable old engine handle. Neither
	// the transport nor legacy private-field attachment may interpret it.
	id := call.NewEngineResultID(123, call.NewType((&Agent{}).Type()))
	s, err := id.Encode()
	require.NoError(t, err)
	fields := map[string]any{"todos": []any{map[string]any{"status": "DONE", "description": s}}}
	got, err := checkpointDangFields(t.Context(), "editor", "Editor", fields, nil)
	require.NoError(t, err)
	attached, deps, err := attachModuleObjectValue(t.Context(), nil, got)
	require.NoError(t, err)
	require.Empty(t, deps)
	want, err := json.Marshal(fields)
	require.NoError(t, err)
	actual, err := json.Marshal(attached)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(actual))
}

func TestCheckpointDangSourceIdentity(t *testing.T) {
	p := checkpointDangPins["staff"]
	for _, clone := range []string{p.repo, "https://" + p.repo} {
		m := checkpointDangModule{Name: "staff", Commit: p.commit, Clone: clone, Version: p.commit, Ref: p.commit}
		require.True(t, m.validOrigin(p))
		require.Equal(t, clone+"/staff", m.symbolic(p))
	}
	for _, clone := range []string{"editor/", "file:///tmp/staff", "https://evil.example/vito/agents", "https://github.com/vito/agents#other", ""} {
		require.False(t, (&checkpointDangModule{Clone: clone}).validOrigin(p))
	}
	require.False(t, (&checkpointDangModule{Clone: p.repo, Version: "main:extra"}).validOrigin(p))
}

func TestCheckpointDangReferencePositions(t *testing.T) {
	fields := map[string]any{"agents": map[string]any{"worker": "peer-id"}, "plumbing": []any{"peer-id"}, "workerPrompt": "peer-id", "chiefPrompt": "peer-id"}
	var refs []any
	ref := func(_ context.Context, kind string, v any) (any, error) {
		refs = append(refs, []any{kind, v})
		return "new-handle", nil
	}
	out, err := checkpointDangFields(t.Context(), "staff", "Staff", fields, ref)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"worker": "new-handle"}, out["agents"])
	require.Equal(t, checkpointDangString("peer-id"), out["workerPrompt"])
	out, err = checkpointDangFields(t.Context(), "staff", "StaffPeers", map[string]any{"me": "self-id"}, ref)
	require.NoError(t, err)
	require.Equal(t, "new-handle", out["me"])
	require.Equal(t, []any{[]any{"Agent", "peer-id"}, []any{"Agent", "self-id"}}, refs)
}

func TestCheckpointDangPeerRequirements(t *testing.T) {
	p := checkpointDangObject{Module: &checkpointDangModule{Name: "staff"}, Type: "Staff", Fields: map[string]any{
		"agents": map[string]any{"chief": "aa", "worker": "zz", "same": "aa"}, "workerPrompt": "not-a-capability",
	}}
	require.Equal(t, []string{"aa", "zz"}, p.snapshotPeerHandles())
	require.ErrorContains(t, checkSnapshotPeers(&p, []string{"aa"}), "undeclared peer")
	require.NoError(t, checkSnapshotPeers(&p, []string{"aa", "zz"}))
	p.Type = "StaffPeers"
	p.Fields = map[string]any{"me": "aa"}
	require.Equal(t, []string{"aa"}, p.snapshotPeerHandles())
	p.Module.Name = "editor"
	require.Empty(t, p.snapshotPeerHandles())
}

func TestCheckpointDangProjectWorkspaceEdges(t *testing.T) {
	// saved map keys and scalar SDK fields may themselves look like wire refs.
	// They remain unchanged even while every declared child is relocated.
	p := checkpointDangObject{Module: &checkpointDangModule{Name: "committer", Manifest: snapshotEdge{Row: 2}, Program: snapshotEdge{Row: 9}}, Type: "Committer"}
	const literal = `{"row":3}`
	err := p.storeState(map[string]any{
		"savedWorkspaces": map[string]any{literal: snapshotEdge{Row: 5}, "a": snapshotEdge{Row: 3}},
		"rebaseOrigin":    snapshotEdge{Row: 3}, "systemPrompt": literal,
	})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"systemPrompt": literal}, p.Fields)
	// Use the actual JSON relocation boundary: decoding ordinary JSON here
	// would coerce settings such as maxFiles to float64, losing precision.
	const maxFiles = int64(1<<53 + 1)
	p.Fields["maxFiles"] = maxFiles
	family := frozen[*checkpointDangObject]{State: &p}
	wire, err := json.Marshal(family)
	require.NoError(t, err)
	var visited []uint64
	relocated, err := family.VisitPersistedReferences(dagql.PersistedPayloadVisit{Payload: wire}, func(r *dagql.PersistedRef) error {
		require.Equal(t, dagql.PersistedRefChild, r.Kind)
		visited = append(visited, r.ResultID)
		r.ResultID += 100
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, []uint64{2, 9, 3, 5, 3}, visited) // sorted map keys
	var decoded frozen[*checkpointDangObject]
	require.NoError(t, decodeSnapshotJSON(relocated, &decoded))
	p = *decoded.State
	fields, err := p.loadState()
	require.NoError(t, err)
	require.Equal(t, map[string]any{literal: snapshotEdge{Row: 105}, "a": snapshotEdge{Row: 103}}, fields["savedWorkspaces"])
	require.Equal(t, snapshotEdge{Row: 103}, fields["rebaseOrigin"])
	require.Equal(t, literal, fields["systemPrompt"])
	setting, err := checkpointDangValue(t.Context(), "Int", fields["maxFiles"], nil)
	require.NoError(t, err)
	require.Equal(t, maxFiles, setting)
	p.Fields["rebaseOrigin"] = "s0"
	_, err = p.loadState()
	require.ErrorContains(t, err, "unexpected workspace field")
	p.Type = "Staff"
	_, err = p.loadState()
	require.ErrorContains(t, err, "wrong workspace state")
}

func TestCheckpointExpertiseReceiverOrigin(t *testing.T) {
	p := checkpointDangModule{Name: "staff", Commit: checkpointDangPins["staff"].commit, Clone: "https://github.com/vito/agents", Version: "main", Ref: "refs/heads/main"}
	g := GitModuleSource{Commit: p.Commit, CloneRef: p.Clone, Version: p.Version, Ref: p.Ref}
	require.True(t, p.matchesOrigin(&g))
	g.Version = "other" // pinned code alone doesn't bind the receiver's origin
	require.False(t, p.matchesOrigin(&g))
}

func TestCheckpointDangExecutableInventory(t *testing.T) {
	root := t.TempDir()
	write := func(name string) {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("harmless"), 0644))
	}
	write("dagger-module.toml")
	write("main.dang")
	require.NoError(t, checkpointCheckDangInventory(root, "."))
	for _, other := range []string{"extra.dang", "dang.toml"} {
		write(other)
		require.ErrorContains(t, checkpointCheckDangInventory(root, "."), "unexpected")
		require.NoError(t, os.Remove(filepath.Join(root, other)))
	}
	require.NoError(t, os.Remove(filepath.Join(root, "main.dang")))
	require.NoError(t, os.Symlink("dagger-module.toml", filepath.Join(root, "main.dang")))
	require.ErrorContains(t, checkpointCheckDangInventory(root, "."), "mode")
}

func TestCheckpointDangSourceDoesNotLoadHostDefaults(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile(".env", []byte("STAFF_CANARY=unrelated\n"), 0600))
	p := checkpointDangPins["staff"]
	m := &checkpointDangModule{Name: "staff", Commit: p.commit, Clone: "https://" + p.repo}
	src, err := checkpointInertDangSource(p, m, dagql.ObjectResult[*Directory]{})
	require.NoError(t, err)
	require.Empty(t, src.UserDefaults.Environ)
	require.Empty(t, src.UserDefaults.Context)
	require.Nil(t, src.Local)
	require.Nil(t, src.DirSrc)
	require.Nil(t, src.Workspace.Self())
	require.Equal(t, "dang", src.SDK.Source)
}

func TestCheckpointDangRefusesUnknownState(t *testing.T) {
	for _, input := range []map[string]any{nil, {}, {"todos": []any{}, "extension": true}, {"todos": map[string]any{}}, {"todos": []any{map[string]any{"status": "TODO", "description": "x"}}}, {"todos": []any{map[string]any{"status": "DONE"}}}} {
		_, err := checkpointDangFields(t.Context(), "editor", "Editor", input, nil)
		require.Error(t, err)
	}
	_, err := checkpointDangFields(t.Context(), "unknown", "Editor", map[string]any{}, nil)
	require.Error(t, err)
	_, err = (&CheckpointSnapshotReader{}).decodeDangRef(t.Context(), "Agent", "unstaged")
	require.Error(t, err)
	_, err = (&CheckpointSnapshotReader{}).pinnedDangModule(t.Context(), &checkpointDangModule{Name: "editor", Commit: "unknown"})
	require.Error(t, err)
	require.Error(t, checkpointCheckDangFile([]byte("something else"), checkpointDangPins["editor"].programHash))
}
