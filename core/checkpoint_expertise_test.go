package core

import (
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/stretchr/testify/require"
)

// A worker role is not @agent; restoring the module's default instead would
// promote the worker to a chief. Resolve just this field's real signature and
// module, without a workspace, module constructor or running a function.
func TestCheckpointExpertiseExactRole(t *testing.T) {
	srv := newCoreDagqlServerForTest(t, &Query{})
	installTypeDefTestClasses(srv)
	installModuleObjectTestModuleClass(srv)
	objectType := func(obj *ObjectTypeDef) dagql.ObjectResult[*TypeDef] {
		o := newTypeDefDetachedResult(t, srv, obj.Name, obj)
		return newTypeDefDetachedResult(t, srv, obj.Name+"-type", (&TypeDef{}).WithObject(o))
	}
	llm, agent := objectType(&ObjectTypeDef{Name: "LLM"}), objectType(&ObjectTypeDef{Name: "Agent"})
	baseArg := newTypeDefDetachedResult(t, srv, "base", &FunctionArg{Name: "base", TypeDef: llm})
	meArg := newTypeDefDetachedResult(t, srv, "me", &FunctionArg{Name: "me", TypeDef: agent})
	worker := newTypeDefDetachedResult(t, srv, "worker", &Function{Name: "worker", ReturnType: llm, Args: dagql.ObjectResultArray[*FunctionArg]{baseArg, meArg}})
	staff := objectType(&ObjectTypeDef{Name: "Staff", OriginalName: "Staff", SourceModuleName: "staff", Functions: dagql.ObjectResultArray[*Function]{worker}})
	mod := newTypeDefDetachedResult(t, srv, "staff", &Module{NameField: "staff", OriginalName: "staff", ObjectDefs: dagql.ObjectResultArray[*TypeDef]{staff}})
	root := &ModTreeNode{Parent: &ModTreeNode{}, Module: mod, OriginalModule: mod, DagqlServer: srv, Name: "staff", Type: staff}
	want, err := (&Artifact{Path: []string{"staff", "worker"}, TypeName: "LLM"}).URI(ArtifactURIOpts{DimensionKeys: true})
	require.NoError(t, err)
	e, err := checkpointExpertiseFromRoot(t.Context(), root, "worker", want, "")
	require.NoError(t, err)
	require.True(t, e.requiresAgent())
	require.Same(t, mod.Self(), e.OriginalModule())
	require.Equal(t, "staff", e.ModuleName())
	require.Equal(t, "base", ConversationArgument(e.Artifact))
	p, err := describeCheckpointExpertise(e)
	require.NoError(t, err)
	require.Equal(t, "dag://staff/worker", p.URI)
	require.Equal(t, want, p.Identity)
	// A collision with an unrelated workspace collection changes only the
	// display name; reading the unrelated module to rediscover it is unsafe.
	e.Artifact.DimensionNames = map[string]string{"type:LLM": "artifact-llm"}
	desc, err := describeCheckpointExpertise(e)
	require.NoError(t, err)
	require.NotEqual(t, want, desc.Identity)
	_, err = checkpointExpertiseFromRoot(t.Context(), root, "worker", desc.Identity, desc.TypeDimension)
	require.NoError(t, err)
	_, err = checkpointExpertiseFromRoot(t.Context(), root, "worker", "dag://staff/agent", "")
	require.ErrorContains(t, err, "identity changed")
	_, err = checkpointExpertiseFromRoot(t.Context(), root, "agent", want, "")
	require.ErrorContains(t, err, "not found")
	e.Artifact.View = &ArtifactView{}
	_, err = describeCheckpointExpertise(e)
	require.ErrorContains(t, err, "scope")
	e.Artifact.View = nil
	e.Artifact.Node.Parent.Module = dagql.ObjectResult[*Module]{}
	_, err = describeCheckpointExpertise(e)
	require.ErrorContains(t, err, "provenance")
}

func TestCheckpointExpertiseProjectedDependencies(t *testing.T) {
	p := checkpointExpertise{Module: &checkpointDangModule{Manifest: snapshotEdge{Row: 3}, Program: snapshotEdge{Row: 7}}, URI: "dag://staff/worker", ContextWorkspace: snapshotEdge{Row: 5}, Receiver: snapshotEdge{Row: 11}}
	var visited []uint64
	err := p.snapshotEdges(func(e *snapshotEdge, _ string) error {
		visited = append(visited, e.Row)
		e.Row += 100
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, []uint64{3, 7, 5, 11}, visited)
	require.True(t, p.Workspace.Empty())
	require.Equal(t, uint64(105), p.ContextWorkspace.Row)
	require.Equal(t, uint64(111), p.Receiver.Row)
	require.Equal(t, "dag://staff/worker", p.URI)
}

func TestCheckpointExpertiseRejectBeforeModuleLoad(t *testing.T) {
	r := new(CheckpointSnapshotReader) // no server or slot reader: must not attempt a load
	for _, desc := range []checkpointExpertise{
		{Module: &checkpointDangModule{Name: "staff"}, URI: "dag://staff/*", Identity: "anything"},
		{Module: &checkpointDangModule{Name: "staff"}, URI: "dag://editor/agent", Identity: "anything"},
		{Module: &checkpointDangModule{Name: "staff"}, URI: "dag://staff/worker?tool=*", Identity: "anything"},
		{Module: &checkpointDangModule{Name: "editor"}, URI: "dag://editor/worker", Identity: "anything"},
		{Module: &checkpointDangModule{Name: "staff"}, URI: "dag://staff/agent", Identity: "anything", Workspace: snapshotEdge{Row: 1}, ContextWorkspace: snapshotEdge{Row: 2}},
		{},
	} {
		_, err := r.expertise(t.Context(), &desc)
		require.Error(t, err)
	}
}
