package core

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"dagger.io/dagger/core"
	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
)

// Same tool and schema name in A and B; only actually dispatching the
// restored receiver distinguishes the implementations. A fresh engine has no
// source rows. The only input shared with it is the private checkpoint store.
func (AgentRestoreSuite) TestCheckpointCapturedTool(ctx context.Context, t *testctx.T) {
	outer := connect(ctx, t)
	volume := core.NewQuery(outer).CacheVolume("tool-receipt-" + rand.Text())
	engine := func() *core.Container {
		return devEngineContainer(outer).WithMountedCache("/receipts", volume).WithEnvVariable("_DAGGER_AGENT_CHECKPOINT_DIR", "/receipts/checkpoints").WithEnvVariable("_DAGGER_RECORDING_CHECKPOINT_DIR", "/recordings")
	}
	first, tunnel, ep := startArchiveEngine(ctx, t, outer, engine())
	writeModule := func(root, version string) {
		require.NoError(t, os.WriteFile(filepath.Join(root, "outside.txt"), []byte("asset-"+version), 0644))
		dir := filepath.Join(root, "tools", "witness")
		require.NoError(t, os.MkdirAll(dir, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "dagger.toml"), []byte("[modules.witness]\nsource='tools/witness'\n[modules.witness.settings]\nregion='custom-region'\n"), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "dagger.json"), []byte(`{"name":"witness","sdk":"dang","engineVersion":"v1.0.0-beta.20","dependencies":[{"name":"helper","source":"../helper"}]}`), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "main.dang"), []byte(`type Witness {
  let region: String! = "code-default"
  new(region: String! = "code-default") { self.region = region; self }
  agent(base: LLM!): LLM! @agent { base.withTools(currentNode) }
  identify(input: File! @defaultPath(path: "/outside.txt")): String! {
    Dagger.witness.configured + ":" + helper.identify + ":" + input.contents
  }
  configured: String! { region }
}`), 0644))
		helper := filepath.Join(root, "tools", "helper")
		require.NoError(t, os.MkdirAll(helper, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(helper, "dagger.json"), []byte(`{"name":"helper","sdk":"dang","engineVersion":"v1.0.0-beta.20"}`), 0644))
		require.NoError(t, os.WriteFile(filepath.Join(helper, "main.dang"), []byte(fmt.Sprintf(`type Helper { identify: String! { %q } }`, version)), 0644))
	}
	a := t.TempDir()
	writeModule(a, "SAVED-CODE-A")
	src := isolatedWorkspaceClient(ctx, t, ep, a, nil)
	q := core.NewQuery(src)
	ws := q.Host().Directory(a).AsWorkspace()
	entries, err := uriExpertiseIDs(ctx, src, ws, "witness/agent")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	agent, err := q.LLM().WithWorkspace(ws).WithModel(emptyReplayModel).Spawn(ctx, core.LLMSpawnOpts{Handle: "chief", Name: "chief", Expertise: []*core.Expertise{core.Ref[*core.Expertise](q, entries[0])}})
	require.NoError(t, err)
	seed := agent.Snapshot()
	tools, err := seed.Tools(ctx)
	require.NoError(t, err)
	tool := checkpointTool(t, tools, "witness", "identify")
	expected := checkpointTurn(t, seed, "which implementation", checkpointCall{tool, map[string]any{}})
	_, err = agent.Reseed(ctx, seed.WithModel(agentContentRecordingModel(ctx, t, src, expected)))
	require.NoError(t, err)
	var start struct{ Started bool }
	checkpointQuery(ctx, t, src, `{started:__agentCheckpointStart(workspaceBaselines:true)}`, nil, &start)
	require.True(t, start.Started)
	var save struct{ Revision string }
	checkpointQuery(ctx, t, src, `{revision:__agentCheckpointFlush}`, nil, &save)
	require.NotEmpty(t, save.Revision)
	var heads struct{ Traces []string }
	checkpointQuery(ctx, t, src, `{traces:__agentCheckpointTraces}`, nil, &heads)
	require.Len(t, heads.Traces, 1)
	require.NoError(t, src.Close())
	_, err = first.Stop(ctx, core.ServiceStopOpts{Kill: true})
	require.NoError(t, err)
	_, _ = tunnel.Stop(ctx)
	_, _, ep = startArchiveEngine(ctx, t, outer, engine())
	for _, variant := range []string{"drift", "empty", "unrelated"} {
		root := t.TempDir()
		switch variant {
		case "drift":
			writeModule(root, "DRIFTED-CODE-B")
		case "unrelated":
			require.NoError(t, os.WriteFile(filepath.Join(root, "dagger.toml"), []byte("[modules.unrelated]\nsource='unrelated'\n"), 0644))
		}
		c := isolatedWorkspaceClient(ctx, t, ep, root, nil)
		var loaded struct{ Revision string }
		checkpointQuery(ctx, t, c, `query($t:String!){revision:__agentCheckpointRestore(trace:$t)}`, map[string]any{"t": heads.Traces[0]}, &loaded)
		require.Equal(t, save.Revision, loaded.Revision)
		agent := checkpointLookup(ctx, t, c, "chief")
		checkpointSend(ctx, t, agent, "which implementation")
		var result strings.Builder
		msgs, err := agent.Snapshot().Messages(ctx)
		require.NoError(t, err)
		for _, m := range msgs {
			blocks, err := m.Content(ctx)
			require.NoError(t, err)
			for _, b := range blocks {
				text, err := b.Text(ctx)
				require.NoError(t, err)
				fmt.Fprint(&result, text)
			}
		}
		require.Contains(t, result.String(), "custom-region:SAVED-CODE-A:asset-SAVED-CODE-A")
		require.NotContains(t, result.String(), "DRIFTED-CODE-B")
		require.NoError(t, c.Close())
	}
}
