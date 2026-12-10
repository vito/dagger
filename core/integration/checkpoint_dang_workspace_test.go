package core

import (
	"context"
	"crypto/rand"

	"dagger.io/dagger/core"
	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
)

func (AgentRestoreSuite) TestCheckpointDangDevFixture(ctx context.Context, t *testctx.T) {
	outer := connect(ctx, t)
	volume := core.NewQuery(outer).CacheVolume("dang-receipt-" + rand.Text())
	engine := func() *core.Container {
		return devEngineContainer(outer).WithMountedCache("/receipts", volume).WithEnvVariable("_DAGGER_AGENT_CHECKPOINT_DIR", "/receipts/checkpoints").WithEnvVariable("_DAGGER_RECORDING_CHECKPOINT_DIR", "/recordings")
	}
	first, tunnel, ep := startArchiveEngine(ctx, t, outer, engine())
	src := checkpointConnect(ctx, t, ep, nil)
	q := core.NewQuery(src)
	ws := q.Git("https://github.com/vito/dang").Ref("93ab1e4eea380f7f4a35d0c651d1abff50879daa").Tree(core.GitRefTreeOpts{DiscardGitDir: true}).Filter(core.DirectoryFilterOpts{Exclude: []string{".git", "**/.git"}}).AsWorkspace()
	var entries []*core.Expertise
	for _, role := range []string{"dang-dev/agent", "editor/agent", "committer/agent", "staff/agent", "reviewer/agent", "context/agent", "contributor/agent"} {
		ids, err := uriExpertiseIDs(ctx, src, ws, role)
		require.NoError(t, err)
		require.Len(t, ids, 1, role)
		entries = append(entries, core.Ref[*core.Expertise](q, ids[0]))
	}
	agent, err := q.LLM().WithWorkspace(ws).WithModel(emptyReplayModel).Spawn(ctx, core.LLMSpawnOpts{Handle: "chief", Name: "chief", Expertise: entries})
	require.NoError(t, err)
	tools, err := agent.Snapshot().Tools(ctx)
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
	dst := checkpointConnect(ctx, t, ep, nil)
	var load struct{ Revision string }
	checkpointQuery(ctx, t, dst, `query($t:String!){revision:__agentCheckpointRestore(trace:$t)}`, map[string]any{"t": heads.Traces[0]}, &load)
	require.Equal(t, save.Revision, load.Revision)
	got, err := checkpointLookup(ctx, t, dst, "chief").Snapshot().Tools(ctx)
	require.NoError(t, err)
	require.Equal(t, tools, got)
}
