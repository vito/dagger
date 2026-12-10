package daggercmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dagger.io/dagger"
	"github.com/dagger/dagger/dagql/idtui"
	"github.com/dagger/dagger/engine/archive"
	"github.com/stretchr/testify/require"
)

func checkpointTestClient(t *testing.T, reply func(dagger.Request) (int, string)) *dagger.Client {
	t.Helper()
	dag, err := dagger.Connect(t.Context(), dagger.WithConn(agentTestConn{do: func(r *http.Request) (*http.Response, error) {
		require.NoError(t, r.Context().Err())
		var req dagger.Request
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		status, body := reply(req)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = dag.Close() })
	return dag
}

type checkpointTestFrontend struct {
	*restoreTestFrontend
	messages []idtui.CheckpointTranscript
}

func (f *checkpointTestFrontend) ShowCheckpointHistory(messages []idtui.CheckpointTranscript) {
	f.messages = messages
}

func TestResumeAgentTracePrefersCheckpointWithoutReplay(t *testing.T) {
	req := restoreRequest()
	// No bootstrap, archive or Cloud source. Even if the archive has
	// expired, the registry and its graph are already installed.
	for _, focus := range []string{"", "assistant"} {
		dst := newFakeRestoreTarget()
		dag := checkpointTestClient(t, func(q dagger.Request) (int, string) {
			switch {
			case strings.Contains(q.Query, "__agentCheckpointRestore"):
				require.Equal(t, map[string]any{"trace": req.traceID}, q.Variables)
				return 200, `{"data":{"revision":"latest"}}`
			case strings.Contains(q.Query, "messages"):
				return 200, `{"data":{"agents":[{"handle":"c","name":"chief","snapshot":{"messages":[{"role":"USER","origin":{"kind":"AGENT","agentName":"worker","ref":"#2","replyTo":"#1"},"content":[{"kind":"TEXT","text":"remember"}]},{"role":"USER","content":[{"kind":"TOOL_RESULT","errored":true,"content":[{"kind":"TEXT","text":"missing"},{"kind":"IMAGE","mimeType":"image/png"}]}]},{"role":"ASSISTANT","content":[{"kind":"THINKING","text":"private"},{"kind":"TEXT","text":"done"}]}]}}]}}`
			case strings.Contains(q.Query, "__agentCheckpointAgents"):
				return 200, `{"data":{"agents":[{"handle":"w","name":"assistant","id":"new-worker","parent":{"handle":"c"}},{"handle":"c","name":"chief","id":"new-chief"}]}}`
			default:
				t.Fatalf("unexpected query %s", q.Query)
				return 500, ""
			}
		})
		req.agent = focus
		fe := &checkpointTestFrontend{restoreTestFrontend: newRestoreTestFrontend()}
		cleanup, err := resumeAgentTrace(t.Context(), dag, fe, dst, req)
		require.NoError(t, err)
		require.Equal(t, []idtui.CheckpointTranscript{
			{Agent: "c", Name: "chief", Role: "user", Text: "remember", OriginKind: "AGENT", OriginAgentName: "worker", OriginRef: "#2", OriginReplyTo: "#1"},
			{Agent: "c", Name: "chief", Role: "tool", Text: "Tool error: missing\n[image: image/png]"},
			{Agent: "c", Name: "chief", Role: "assistant", Text: "done"},
		}, fe.messages)
		cleanup()
		want := "c"
		if focus != "" {
			want = "w"
		}
		require.Equal(t, []string{"adopt:w", "adopt:c", "focus:" + want}, dst.calls)
		require.Equal(t, "new-worker", dst.adopted["w"])
	}
}

func TestResumeAgentTraceCheckpointFailureNeverReplays(t *testing.T) {
	dag := checkpointTestClient(t, func(req dagger.Request) (int, string) {
		require.Contains(t, req.Query, "__agentCheckpointRestore")
		return 200, `{"errors":[{"message":"bad checkpoint digest","path":["revision"]}]}`
	})
	req := restoreRequest() // no other restore source is safe to consult
	cleanup, err := resumeAgentTrace(t.Context(), dag, newRestoreTestFrontend(), newFakeRestoreTarget(), req)
	require.ErrorContains(t, err, "bad checkpoint digest")
	require.Nil(t, cleanup)
}

func TestCheckpointUnavailableOnOlderEngine(t *testing.T) {
	dag := checkpointTestClient(t, func(req dagger.Request) (int, string) {
		return 422, `{"errors":[{"message":"Cannot query field \"__agentCheckpointStart\" on type \"Query\".","extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}]}`
	})
	on, err := startAgentCheckpoints(t.Context(), dag)
	require.NoError(t, err)
	require.False(t, on)
}

func TestParkRejoinRequiresFlushReceipt(t *testing.T) {
	const traceID = "1234567890abcdef1234567890abcdef"
	for _, returned := range []string{"approved", "later", ""} {
		dag := checkpointTestClient(t, func(req dagger.Request) (int, string) {
			switch {
			case strings.Contains(req.Query, "__agentParkPrepare(rotation:true)"):
				return 200, `{"data":{"revision":"approved"}}`
			case strings.Contains(req.Query, "__agentCheckpointRejoin"):
				require.Equal(t, map[string]any{"trace": traceID, "revision": "approved"}, req.Variables)
				return 200, `{"data":{"revision":"` + returned + `"}}`
			default:
				t.Fatalf("unexpected query %s", req.Query)
				return 500, ""
			}
		})
		receipt, err := flushParkCheckpoint(t.Context(), dag, true)
		require.NoError(t, err)
		err = rejoinAgentCheckpoint(t.Context(), dag, traceID, receipt)
		if returned == receipt {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, "expected checkpoint")
		}
	}
}

func TestCheckpointExitFlushSurvivesPromptCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dag := checkpointTestClient(t, func(req dagger.Request) (int, string) {
		require.Contains(t, req.Query, "__agentCheckpointFlush")
		return 200, `{"data":{"revision":"final"}}`
	})
	rev, err := flushAgentCheckpoint(ctx, dag)
	require.NoError(t, err)
	require.Equal(t, "final", rev)
}

func TestCheckpointUnusedExit(t *testing.T) {
	for _, beforeExit := range []string{"fresh", "submitted turn", "scheduled edit", "old engine", "missing verdict"} {
		t.Run(beforeExit, func(t *testing.T) {
			h := &shellCallHandler{mode: modePrompt}
			dag := checkpointTestClient(t, func(req dagger.Request) (int, string) {
				if strings.Contains(req.Query, "__agentCheckpointExit") {
					switch beforeExit {
					case "fresh":
						return 200, `{"data":{"saved":false}}`
					case "old engine":
						return 422, `{"errors":[{"message":"Cannot query field \"__agentCheckpointExit\" on type \"Query\".","extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}]}`
					case "missing verdict":
						return 200, `{"data":{}}`
					default:
						t.Fatalf("attempted unused exit after %s", beforeExit)
					}
				}
				require.Contains(t, req.Query, "__agentCheckpointFlush")
				return 200, `{"errors":[{"message":"nonportable composition","path":["revision"]}]}`
			})
			h.flushBeforeExit = func(ctx context.Context, allowUnused bool) error {
				saved, err := checkpointForExit(ctx, dag, allowUnused)
				h.exitWithoutCheckpoint.Store(err == nil && !saved)
				return err
			}
			switch beforeExit {
			case "submitted turn":
				require.NoError(t, h.ValidatePrompt(idtui.PromptInput{Text: "hello"}))
			case "scheduled edit":
				_ = h.EditFromID(t.Context(), "id") // scheduled, not run yet
			}
			err := h.CheckpointExitGuard()(t.Context()) // empty Ctrl+D
			if beforeExit == "fresh" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "the session is still open")
			}
			require.Equal(t, beforeExit == "fresh", h.exitWithoutCheckpoint.Load())
		})
	}
}

func TestScheduledHotkeyHoldsExitAdmission(t *testing.T) {
	h := &shellCallHandler{flushBeforeExit: func(context.Context, bool) error { return nil }}
	work := h.withEngine(t.Context(), func() {})
	require.ErrorContains(t, h.CheckpointExitGuard()(t.Context()), "in progress")
	work()
	require.NoError(t, h.CheckpointExitGuard()(t.Context()))
}

func TestRejectedHotkeyDoesNotMarkPromptUsed(t *testing.T) {
	h := &shellCallHandler{}
	h.inputMu.Lock()
	require.False(t, h.admitUserWork())
	h.inputMu.Unlock()
	require.False(t, h.promptUsed.Load())
}

func TestCheckpointExitRefusalKeepsPromptOpen(t *testing.T) {
	for _, force := range []bool{true, false} {
		flushed, canceled := 0, false
		h := &shellCallHandler{mode: modePrompt, cancel: func() { canceled = true }}
		h.flushBeforeExit = func(context.Context, bool) error {
			flushed++
			if flushed == 1 {
				return errors.New("agent busy")
			}
			return nil
		}
		err := h.HandlePrompt(t.Context(), idtui.PromptInput{Text: "/exit"})
		require.ErrorContains(t, err, "/exit --force")
		require.False(t, canceled)
		require.False(t, h.exitRequested.Load())
		if force {
			require.NoError(t, h.HandlePrompt(t.Context(), idtui.PromptInput{Text: "/exit --force"}))
			require.Equal(t, 1, flushed)
			require.True(t, canceled)
			require.True(t, h.exitWithoutCheckpoint.Load(), "force exit must suppress the resume hint")
		} else {
			require.NoError(t, h.CheckpointExitGuard()(t.Context()), "Ctrl+D retries the same guard")
			require.Equal(t, 2, flushed)
		}
		require.True(t, h.exitRequested.Load())
	}
}

func TestCheckpointPickerMergesArchiveMetadata(t *testing.T) {
	dag := checkpointTestClient(t, func(req dagger.Request) (int, string) {
		require.Contains(t, req.Query, "__agentCheckpointTraces")
		return 200, `{"data":{"traces":["a0","standalone","a1"]}}`
	})
	all, err := (checkpointSessions{dag: dag, archives: archiveListFixture()}).ListAll(t.Context(), archive.ListOptions{})
	require.NoError(t, err)
	got := map[string]archive.Manifest{}
	for _, m := range resumableArchives(all) {
		require.NotContains(t, got, m.TraceID)
		got[m.TraceID] = m
	}
	require.NotContains(t, got, "a1", "don't offer a running session")
	require.Equal(t, checkpointState, got["a0"].State)
	require.Equal(t, "oldest", got["a0"].Title)
	require.Equal(t, checkpointState, got["standalone"].State)
	require.Equal(t, archive.StateInterrupted, got["a2"].State)
}
