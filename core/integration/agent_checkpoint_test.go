package core

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dagger.io/dagger"
	"dagger.io/dagger/core"
	"dagger.io/dagger/engineconn"
	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
)

// These are the module versions locked by the engine under test, not the
// lookalike testdata/agents fixtures. Compose from upstream Git identities;
// no module source checkout or warmed volume is available to the destination.
const checkpointAgents = "28d2e2298269c69099c19bc53d106d93eb5f64e1"
const checkpointEditor = "9ced619d9f65ec73dbae0a8215bc1bf8fc4573d0"
const checkpointStaffRef = "github.com/vito/agents/staff@" + checkpointAgents
const checkpointFixtureBase = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"
const checkpointMail = "check the mailbox after restart"

func checkpointWorkspace(c *dagger.Client) *core.Workspace {
	q := core.NewQuery(c)
	const config = `[modules.editor]
source = %q
[modules.committer]
source = %q
[modules.staff]
source = %q
`
	dir := q.Directory().WithNewFile("shared", checkpointFixtureBase).WithNewFile("dagger.toml", fmt.Sprintf(config, "github.com/vito/editor@"+checkpointEditor, "github.com/vito/agents/committer@"+checkpointAgents, checkpointStaffRef))
	// Only the resulting repository is a checkpoint input, not the bootstrap image.
	return q.Container().From(alpineImage).WithExec([]string{"apk", "add", "--no-cache", "git"}).WithDirectory("/repo", dir).WithWorkdir("/repo").WithExec([]string{"sh", "-ec", `git init -b main; git add .; git -c user.name=Test -c user.email=test@example.org commit -m fixture`}).Directory("/repo").AsGit().Head().AsWorkspace()
}

func checkpointConnect(ctx context.Context, t *testctx.T, endpoint string, sink *agentTraceSink) *dagger.Client {
	t.Helper()
	return isolatedWorkspaceClient(ctx, t, endpoint, t.TempDir(), sink)
}

func isolatedWorkspaceClient(ctx context.Context, t *testctx.T, endpoint, workdir string, sink *agentTraceSink) *dagger.Client {
	t.Helper()
	// Use the from-source CLI in a new subprocess with no credentials or
	// inherited nested session. Only the explicit checkout is in scope.
	cfg := engineconn.Config{RunnerHost: endpoint, Workdir: workdir, SkipWorkspaceModules: true}
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if k != "PATH" && k != "_EXPERIMENTAL_DAGGER_CLI_BIN" && k != "TMPDIR" {
			cfg.UnsetEnv = append(cfg.UnsetEnv, k)
		}
	}
	cfg.ExtraEnv = []string{"HOME=" + t.TempDir(), "DAGGER_CLOUD_URL=http://127.0.0.1:1"}
	if sink != nil { // destination only: neither source workspace nor checkpoint contains this file
		require.NoError(t, os.WriteFile(filepath.Join(cfg.Workdir, ".env"), []byte("STAFF_CANARY=destination-only\n"), 0600))
		cfg.ExtraEnv = append(cfg.ExtraEnv, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT="+sink.base+"/v1/traces")
	}
	conn, found, err := engineconn.FromLocalCLI(ctx, &cfg)
	require.NoError(t, err)
	require.True(t, found)
	c, err := dagger.Connect(ctx, dagger.WithConn(conn))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func checkpointQuery(ctx context.Context, t *testctx.T, c *dagger.Client, query string, vars map[string]any, out any) {
	t.Helper()
	require.NoError(t, c.Do(ctx, &dagger.Request{Query: query, Variables: vars}, &dagger.Response{Data: out}))
}

type checkpointCall struct {
	name string
	args map[string]any
}

func checkpointTurn(t *testctx.T, l *core.LLM, prompt string, calls ...checkpointCall) *core.LLM {
	t.Helper()
	l = l.WithPrompt(prompt)
	for i, call := range calls {
		b, err := json.Marshal(call.args)
		require.NoError(t, err)
		id := fmt.Sprintf("%s-%d", prompt, i)
		l = l.WithResponse([]core.LLMContentBlockInput{{Kind: core.LLMContentBlockKindToolCall, CallID: id, ToolName: call.name, Arguments: core.JSON(b)}}).WithToolResult(id, "", false)
	}
	return l.WithResponse([]core.LLMContentBlockInput{{Kind: core.LLMContentBlockKindText, Text: prompt + " done"}})
}

// A collision namespaces every tool on a colliding server. Derive the
// spelling from the actual public toolset, not from the type's SDL fields.
func checkpointTool(t *testctx.T, tools, server, name string) string {
	t.Helper()
	for _, s := range []string{server + "_" + name, name} {
		if strings.Contains(tools, "## "+s+"\n") {
			return s
		}
	}
	t.Fatalf("%s.%s missing from toolset", server, name)
	return ""
}
func checkpointSend(ctx context.Context, t *testctx.T, a *core.Agent, msg string) {
	t.Helper()
	m, err := a.Send(ctx, msg)
	require.NoError(t, err)
	s, err := m.Response(ctx)
	require.NoError(t, err)
	require.Equal(t, msg+" done", s)
}
func checkpointPatch(ctx context.Context, t *testctx.T, a *core.Agent) string {
	t.Helper()
	v, err := a.Snapshot().Workspace().Git().Uncommitted().AsPatch().Contents(ctx)
	require.NoError(t, err)
	return v
}
func checkpointHead(ctx context.Context, t *testctx.T, a *core.Agent) string {
	t.Helper()
	v, err := a.Snapshot().Workspace().Git().Head().CommitSHA(ctx)
	require.NoError(t, err)
	return v
}
func checkpointLookup(ctx context.Context, t *testctx.T, c *dagger.Client, h string) *core.Agent {
	t.Helper()
	var r struct{ A struct{ ID core.ID } }
	checkpointQuery(ctx, t, c, `query($h:String!){a:__agentReference(handle:$h){id}}`, map[string]any{"h": h}, &r)
	return core.Ref[*core.Agent](core.NewQuery(c), r.A.ID)
}

// No egress from the destination engine or its workers. Replies to the
// incoming client tunnel and traffic inside the nested bridge still work.
// Fail closed if this image doesn't provide netfilter (do not substitute an
// unreachable proxy, which git or a runtime could ignore).
const checkpointOffline = `set -eu
iface=$(awk '$2=="00000000"{print $1;exit}' /proc/net/route)
test -n "$iface"
iptables -I OUTPUT 1 -o "$iface" -m conntrack ! --ctstate ESTABLISHED -j REJECT
iptables -I FORWARD 1 -o "$iface" -j REJECT
if [ -e /proc/net/if_inet6 ] && grep -qw "$iface" /proc/net/if_inet6; then
 echo 1 > "/proc/sys/net/ipv6/conf/$iface/disable_ipv6"
 ! grep -qw "$iface" /proc/net/if_inet6 || exit 1
fi
exec /usr/local/bin/dagger-entrypoint.sh "$@"`

// Run with engine-dev test --pkg ./core/integration --run
// TestAgentRestore/TestCheckpointColdGraph. Needs a from-source engine.tar/CLI.
func (AgentRestoreSuite) TestCheckpointColdGraph(ctx context.Context, t *testctx.T) {
	testCheckpointGraph(ctx, t, false)
}

func (AgentRestoreSuite) TestCheckpointRemoteGraph(ctx context.Context, t *testctx.T) {
	testCheckpointGraph(ctx, t, true)
}

func testCheckpointGraph(ctx context.Context, t *testctx.T, remote bool) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	outer := connect(ctx, t)
	var transfer *checkpointTransfer
	if remote {
		transfer = startCheckpointTransfer(ctx, t, outer)
	}
	checkpoint := core.NewQuery(outer).CacheVolume("checkpoint-only-" + rand.Text())
	engine := func() *core.Container {
		return devEngineContainer(outer).WithMountedCache("/checkpoint-store", checkpoint).WithEnvVariable("_DAGGER_RECORDING_CHECKPOINT_DIR", "/checkpoint-store")
	}
	first, tunnel, endpoint := startArchiveEngine(ctx, t, outer, engine())
	c := checkpointConnect(ctx, t, endpoint, nil)
	q := core.NewQuery(c)
	ws := checkpointWorkspace(c)
	base, err := ws.Git().Head().CommitSHA(ctx)
	require.NoError(t, err)
	spawn := func(name, parent, role string) *core.Agent {
		entries := []*core.Expertise{}
		for _, uri := range []string{"editor/agent", "committer/readonly", role} {
			ids, err := uriExpertiseIDs(ctx, c, ws, uri)
			require.NoError(t, err)
			require.Len(t, ids, 1)
			entries = append(entries, core.Ref[*core.Expertise](q, ids[0]))
		}
		a, err := q.LLM().WithModel(emptyReplayModel).WithWorkspace(ws).Spawn(ctx, core.LLMSpawnOpts{Handle: name, Name: name, ParentHandle: parent, Expertise: entries})
		require.NoError(t, err)
		return a
	}
	chief := spawn("chief", "", "staff/agent")
	worker := spawn("worker", "chief", "staff/worker")
	// Construct the same live roster binding Staff.spawn returns, without its
	// unsolicited lifecycle notifications racing the queued-message test.
	err = q.ModuleSource(checkpointStaffRef).AsModule().Serve(ctx)
	require.NoError(t, err)
	workerID, err := worker.ID(ctx)
	require.NoError(t, err)
	chiefSeed, err := chief.Snapshot().ID(ctx)
	require.NoError(t, err)
	var roster struct {
		Staff struct {
			WithWorker struct{ Agent struct{ ID core.ID } }
		}
	}
	checkpointQuery(ctx, t, c, `query($w:ID!,$s:ID!){staff{withWorker(name:"worker",worker:$w){agent(base:$s){id}}}}`, map[string]any{"w": workerID, "s": chiefSeed}, &roster)
	withRoster := core.Ref[*core.LLM](q, roster.Staff.WithWorker.Agent.ID)
	chiefTools, err := withRoster.Tools(ctx)
	require.NoError(t, err)
	workerTools, err := worker.Snapshot().Tools(ctx)
	require.NoError(t, err)
	for _, tools := range []string{chiefTools, workerTools} {
		checkpointTool(t, tools, "", "FindArtifacts")
		require.NotRegexp(t, `(?m)^## (?:committer_)?push$`, tools)
	}
	checkpointTool(t, chiefTools, "staff", "spawn")
	checkpointTool(t, workerTools, "staffPeers", "askChief")
	require.NotRegexp(t, `(?m)^## (?:staff_)?spawn$`, workerTools)
	write := func(tools, contents string) checkpointCall {
		return checkpointCall{checkpointTool(t, tools, "editor", "write"), map[string]any{"filePath": "shared", "contents": contents}}
	}
	workerText := strings.Replace(checkpointFixtureBase, "ten", "worker ten", 1)
	chiefText := strings.Replace(checkpointFixtureBase, "one", "chief one", 1)
	work := checkpointTurn(t, worker.Snapshot(), "implement", write(workerTools, workerText), checkpointCall{checkpointTool(t, workerTools, "committer", "commit"), map[string]any{"message": "work: change last line\n\nKeep the first line intact."}})
	work = checkpointTurn(t, work, checkpointMail)
	_, err = worker.Reseed(ctx, worker.Snapshot().WithModel(agentContentRecordingModel(ctx, t, c, work)))
	require.NoError(t, err)
	checkpointSend(ctx, t, worker, "implement")
	workerHead := checkpointHead(ctx, t, worker)
	require.NotEqual(t, base, workerHead)
	require.Empty(t, checkpointPatch(ctx, t, worker))
	lead := checkpointTurn(t, withRoster, "edit", write(chiefTools, chiefText))
	lead = checkpointTurn(t, lead, "inspect", checkpointCall{checkpointTool(t, chiefTools, "committer", "diff"), map[string]any{}})
	lead = checkpointTurn(t, lead, "harvest", checkpointCall{checkpointTool(t, chiefTools, "committer", "cherryPick"), map[string]any{"from": "dag://staff/members/head?staff-member=worker", "commits": []string{workerHead}}})
	_, err = chief.Reseed(ctx, withRoster.WithModel(agentContentRecordingModel(ctx, t, c, lead)))
	require.NoError(t, err)
	checkpointSend(ctx, t, chief, "edit")
	patch := checkpointPatch(ctx, t, chief)
	require.Contains(t, patch, "+chief one")
	require.Equal(t, base, checkpointHead(ctx, t, chief))
	_, err = worker.Pause(ctx)
	require.NoError(t, err)
	// Capture an actual subscription without waking either recorded loop.
	_, err = worker.Notify(ctx, chief, core.AgentNotifyOpts{On: []core.AgentState{core.AgentStateFailed}})
	require.NoError(t, err)
	mail, err := worker.Send(ctx, checkpointMail)
	require.NoError(t, err)
	ref, err := mail.Ref(ctx)
	require.NoError(t, err)
	require.Equal(t, "#2", ref)
	delivery, err := mail.Delivery(ctx)
	require.NoError(t, err)
	require.Equal(t, core.AgentMessageDeliveryQueued, delivery)
	t.Logf("source ready: base=%s worker=%s pending message=%s, chief patch=%d bytes", base, workerHead, ref, len(patch))
	saveStart := time.Now()
	var save struct{ Revision string }
	checkpointQuery(ctx, t, c, `{revision:__recordingCheckpointSave(name:"acceptance")}`, nil, &save)
	require.NotEmpty(t, save.Revision)
	t.Logf("checkpoint receipt: %s in %s", save.Revision, time.Since(saveStart))
	if remote {
		transfer.sync(ctx, t, "upload", save.Revision, checkpoint)
	}
	killStart := time.Now()
	_, err = first.Stop(ctx, core.ServiceStopOpts{Kill: true})
	require.NoError(t, err)
	_, _ = tunnel.Stop(ctx)
	_ = c.Close()
	// devEngineContainer picks a new state key on every invocation. DO NOT
	// reuse the first service container, even with a new service identity.
	if remote {
		checkpoint = core.NewQuery(outer).CacheVolume("checkpoint-destination-only-" + rand.Text())
		transfer.sync(ctx, t, "download", save.Revision, checkpoint)
	}
	dest := engine().WithEntrypoint([]string{"sh", "-ec", checkpointOffline, "checkpoint-offline"}, core.ContainerWithEntrypointOpts{KeepDefaultArgs: true})
	_, _, endpoint = startArchiveEngine(ctx, t, outer, dest)
	start := time.Now()
	sink := newAgentTraceSink(t) // destination timing only, never used to restore
	target := checkpointConnect(ctx, t, endpoint, sink)
	t.Logf("fresh client connected: %s", time.Since(start))
	const loadQuery = `{revision:__recordingCheckpointLoad(name:"acceptance")}`
	if !remote {
		// Leave the receipt and graph intact, but remove a required data blob.
		// Even a sibling whose own state is complete must not become visible.
		exe, err := os.Executable()
		require.NoError(t, err)
		probe := core.NewQuery(outer).Container().From(wolfiImage).WithMountedCache("/checkpoint-store", checkpoint).
			WithFile("/probe", core.NewQuery(outer).Host().File(exe)).WithEnvVariable("CHECKPOINT_RECEIPT", save.Revision).
			WithEnvVariable("CHECKPOINT_TEST_SIDECAR", "withhold").WithEnvVariable("CHECKPOINT_TEST_NONCE", rand.Text())
		out, err := probe.WithExec([]string{"/probe", "-test.v", "-test.run=^TestCheckpointSyncSidecar$"}).Stdout(ctx)
		require.NoError(t, err)
		t.Log(out)
		err = target.Do(ctx, &dagger.Request{Query: loadQuery}, &dagger.Response{})
		require.ErrorContains(t, err, "corrupt checkpoint")
		_, err = probe.WithExec([]string{"sh", "-ec", "mv /checkpoint-store/withheld/* /checkpoint-store/checkpoints/blobs/"}).Sync(ctx)
		require.NoError(t, err)
		// Every byte is now physically present, including the worker pack.
		// The foreign revision cannot borrow that pack from the valid sibling.
		err = target.Do(ctx, &dagger.Request{Query: `{__recordingCheckpointLoad(name:"incomplete")}`}, &dagger.Response{})
		require.ErrorContains(t, err, "corrupt checkpoint")
		for _, handle := range []string{"chief", "worker"} {
			err = target.Do(ctx, &dagger.Request{Query: `query($h:String!){__agentReference(handle:$h){id}}`, Variables: map[string]any{"h": handle}}, &dagger.Response{})
			require.ErrorContains(t, err, "has no runtime entry in this session")
		}
	}
	start = time.Now()
	var load struct{ Revision string }
	checkpointQuery(ctx, t, target, loadQuery, nil, &load)
	require.Equal(t, save.Revision, load.Revision)
	t.Logf("cold load: %s", time.Since(start))
	chief = checkpointLookup(ctx, t, target, "chief")
	worker = checkpointLookup(ctx, t, target, "worker")
	// Separate prompt dispatch from execution. Validate the *real tool result*,
	// not just the recorded final text (a recording also replies after errors).
	_, err = chief.Resume(ctx)
	require.NoError(t, err)
	start = time.Now()
	inspect, err := chief.Send(ctx, "inspect")
	require.NoError(t, err)
	sent := time.Now()
	reply, err := inspect.Response(ctx)
	require.NoError(t, err)
	require.Equal(t, "inspect done", reply)
	t.Logf("source kill request through inspected reply: %s", time.Since(killStart))
	elapsed := time.Since(sent)
	var result struct {
		Node struct {
			Snapshot struct {
				Messages []struct {
					Content []struct {
						CallID, Kind, Text string
						Errored            bool
					}
				}
			}
		}
	}
	chiefID, err := chief.ID(ctx)
	require.NoError(t, err)
	checkpointQuery(ctx, t, target, `query($id:ID!){node(id:$id){... on Agent{snapshot{messages{content{kind callId text errored}}}}}}`, map[string]any{"id": chiefID}, &result)
	var diff string
	for _, m := range result.Node.Snapshot.Messages {
		for _, b := range m.Content {
			if b.Kind == "TOOL_RESULT" && b.CallID == "inspect-0" {
				require.False(t, b.Errored)
				diff = b.Text
			}
		}
	}
	require.Contains(t, diff, "+chief one")
	t.Logf("inspect prompt dispatch=%s; recorded stateful diff through final reply=%s", sent.Sub(start), elapsed)
	var toolWall time.Duration
	toolName := checkpointTool(t, chiefTools, "committer", "diff")
	require.Eventually(t, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		for _, req := range sink.traces {
			for _, rs := range req.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					for _, s := range ss.Spans {
						if s.Name == toolName && s.EndTimeUnixNano > s.StartTimeUnixNano {
							toolWall = time.Duration(s.EndTimeUnixNano - s.StartTimeUnixNano)
							return true
						}
					}
				}
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond, "no completed post-restore diff tool span")
	t.Logf("first successful stateful tool (diff span): %s", toolWall)
	require.Equal(t, patch, checkpointPatch(ctx, t, chief))
	require.Equal(t, workerHead, checkpointHead(ctx, t, worker))
	parent, err := worker.Parent(ctx)
	require.NoError(t, err)
	ph, err := parent.Handle(ctx)
	require.NoError(t, err)
	require.Equal(t, "chief", ph)
	for _, p := range []struct {
		a     *core.Agent
		tools string
	}{{chief, chiefTools}, {worker, workerTools}} {
		got, err := p.a.Snapshot().Tools(ctx)
		require.NoError(t, err)
		require.Equal(t, p.tools, got)
	}
	state, err := worker.State(ctx)
	require.NoError(t, err)
	require.Equal(t, core.AgentStatePaused, state)
	require.Zero(t, checkpointCountMail(ctx, t, worker), "restored message consumed before resume")
	_, err = worker.Resume(ctx)
	require.NoError(t, err)
	reply, err = worker.Message(ref).Response(ctx)
	require.NoError(t, err)
	require.Equal(t, checkpointMail+" done", reply)
	require.Equal(t, 1, checkpointCountMail(ctx, t, worker))
	checkpointSend(ctx, t, chief, "harvest")
	require.Equal(t, workerHead, checkpointHead(ctx, t, chief))
	contents, err := chief.Snapshot().Workspace().File("shared").Contents(ctx)
	require.NoError(t, err)
	require.Equal(t, strings.Replace(workerText, "one", "chief one", 1), contents)
	require.Contains(t, checkpointPatch(ctx, t, chief), "+chief one")
	// The module writer refuses any effective UserDefaults.Environ, including
	// the destination's STAFF_CANARY. Exercise that check on the actual
	// restored tool objects rather than searching a transcript for a string.
	var resave struct{ Revision string }
	checkpointQuery(ctx, t, target, `{revision:__recordingCheckpointSave(name:"after-harvest")}`, nil, &resave)
	require.NotEmpty(t, resave.Revision)
}

func checkpointCountMail(ctx context.Context, t *testctx.T, worker *core.Agent) int {
	t.Helper()
	messages, err := worker.Snapshot().Messages(ctx)
	require.NoError(t, err)
	count := 0
	for _, m := range messages {
		role, err := m.Role(ctx)
		require.NoError(t, err)
		if role != core.LLMMessageRoleUser {
			continue
		}
		bs, err := m.Content(ctx)
		require.NoError(t, err)
		for _, b := range bs {
			text, err := b.Text(ctx)
			require.NoError(t, err)
			if text == checkpointMail {
				count++
			}
		}
	}
	return count
}
