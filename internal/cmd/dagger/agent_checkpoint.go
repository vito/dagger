package daggercmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dagger.io/dagger"
	"github.com/Khan/genqlient/graphql"
	"github.com/dagger/dagger/dagql/dagui"
	"github.com/dagger/dagger/dagql/idtui"
	"github.com/dagger/dagger/engine/archive"
	"github.com/dagger/dagger/engine/slog"
)

// These private operations use the registry in the connected session. Never
// send snapshot IDs from the old session, or reconstruct one from telemetry.
func missingCheckpointField(err error, field string) bool {
	var httpErr *graphql.HTTPError
	if !errors.As(err, &httpErr) || len(httpErr.Response.Errors) != 1 {
		return false
	}
	e := httpErr.Response.Errors[0]
	return e != nil && len(e.Path) == 0 && e.Extensions["code"] == "GRAPHQL_VALIDATION_FAILED" && strings.HasPrefix(e.Message, fmt.Sprintf(`Cannot query field %q on type "Query".`, field))
}

func startAgentCheckpoints(ctx context.Context, dag *dagger.Client) (bool, error) {
	var res struct{ Enabled bool }
	err := dag.Do(ctx, &dagger.Request{Query: `{enabled:__agentCheckpointStart(workspaceBaselines:true)}`}, &dagger.Response{Data: &res})
	if missingCheckpointField(err, "__agentCheckpointStart") {
		return false, nil
	}
	return res.Enabled, err
}

// Mark user work at admission, not when its goroutine eventually reaches
// the engine. Once the guard wins, a late keyboard action must not start.
func (h *shellCallHandler) admitUserWork() bool {
	release := h.holdUserWork()
	if release == nil {
		return false
	}
	release()
	return true
}

// For an async key, hold admission from scheduling until its callback returns.
func (h *shellCallHandler) holdUserWork() func() {
	if !h.inputMu.TryRLock() {
		return nil
	}
	if h.exitInProgress.Load() {
		h.inputMu.RUnlock()
		return nil
	}
	h.promptUsed.Store(true)
	return h.inputMu.RUnlock
}

// CheckpointExitGuard is shared by exit, /exit and Ctrl+D. The TUI calls
// the returned guard off its event loop, before canceling the run. Leave
// the session usable on failure so the user can retry or explicitly discard.
func (h *shellCallHandler) CheckpointExitGuard() func(context.Context) error {
	if h.flushBeforeExit == nil {
		return nil
	}
	return func(ctx context.Context) error {
		if !h.exitInProgress.CompareAndSwap(false, true) {
			return errors.New("the agent session is closing")
		}
		var err error
		if h.inputMu.TryLock() {
			defer h.inputMu.Unlock()
			h.queuedMsgMu.Lock()
			queued := len(h.queuedCommands) > 0 || !h.queuedMsg.Empty()
			h.queuedMsgMu.Unlock()
			if queued {
				err = errors.New("input is queued")
			} else {
				err = h.flushBeforeExit(ctx, !h.promptUsed.Load())
			}
		} else {
			err = errors.New("a prompt or command is in progress")
		}
		if err != nil {
			h.exitInProgress.Store(false)
			return fmt.Errorf("could not checkpoint; the session is still open: %w (retry, or use /exit --force to leave without saving the latest state)", err)
		}
		h.exitRequested.Store(true)
		return nil
	}
}

func flushAgentCheckpoint(ctx context.Context, dag *dagger.Client) (string, error) {
	return flushCheckpoint(ctx, dag, `{revision:__agentCheckpointFlush}`)
}

// A missing field falls back to the old strict flush. A missing verdict,
// transport failure or resolver error never authorizes leaving without a cut.
func checkpointForExit(ctx context.Context, dag *dagger.Client, allowUnused bool) (saved bool, err error) {
	if allowUnused {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		var res struct{ Saved *bool }
		err := dag.Do(ctx, &dagger.Request{Query: `{saved:__agentCheckpointExit}`}, &dagger.Response{Data: &res})
		if err == nil {
			if res.Saved == nil {
				return false, errors.New("missing checkpoint exit verdict")
			}
			return *res.Saved, nil
		}
		if !missingCheckpointField(err, "__agentCheckpointExit") {
			return false, err
		}
	}
	_, err = flushAgentCheckpoint(ctx, dag)
	return err == nil, err
}

func flushParkCheckpoint(ctx context.Context, dag *dagger.Client, rotation bool) (string, error) {
	return flushCheckpoint(ctx, dag, fmt.Sprintf(`{revision:__agentParkPrepare(rotation:%t)}`, rotation))
}

func finishParkCheckpoint(ctx context.Context, dag *dagger.Client, receipt string, seal bool) (bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	var res struct{ OK *bool }
	err := dag.Do(ctx, &dagger.Request{
		Query:     `query($revision:String!, $seal:Boolean!){ok:__agentParkFinish(revision:$revision, seal:$seal)}`,
		Variables: map[string]any{"revision": receipt, "seal": seal},
	}, &dagger.Response{Data: &res})
	if err != nil {
		return false, err
	}
	if res.OK == nil {
		return false, errors.New("missing checkpoint handoff acknowledgement")
	}
	return *res.OK, nil
}

func flushCheckpoint(ctx context.Context, dag *dagger.Client, query string) (string, error) {
	// An intentional exit may cancel the prompt before teardown. Give the
	// final cut a chance to finish while there is still a session to capture.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	var res struct{ Revision string }
	err := dag.Do(ctx, &dagger.Request{Query: query}, &dagger.Response{Data: &res})
	if err == nil && res.Revision == "" {
		err = errors.New("no checkpoint was published")
	}
	return res.Revision, err
}

func restoreAgentCheckpoint(ctx context.Context, dag *dagger.Client, traceID string) (string, error) {
	var res struct{ Revision string }
	err := dag.Do(ctx, &dagger.Request{Query: `query($trace:String!){revision:__agentCheckpointRestore(trace:$trace)}`, Variables: map[string]any{"trace": traceID}}, &dagger.Response{Data: &res})
	if missingCheckpointField(err, "__agentCheckpointRestore") {
		return "", nil // old engine: only trace-based restore is available
	}
	return res.Revision, err
}

// Unlike explicit resume, a parked session must not fall back to a newer
// head, an older engine's trace restore, or the frontend's telemetry.
func rejoinAgentCheckpoint(ctx context.Context, dag *dagger.Client, traceID, approved string) error {
	if approved == "" {
		return errors.New("no approved checkpoint for rejoin")
	}
	var res struct{ Revision string }
	err := dag.Do(ctx, &dagger.Request{
		Query:     `query($trace:String!, $revision:String!){revision:__agentCheckpointRejoin(trace:$trace, revision:$revision)}`,
		Variables: map[string]any{"trace": traceID, "revision": approved},
	}, &dagger.Response{Data: &res})
	if err != nil {
		return err
	}
	if res.Revision != approved {
		return fmt.Errorf("parked trace %s: expected checkpoint %s, got %q", traceID, approved, res.Revision)
	}
	return nil
}

// The registry and its mailbox/subscription graph have already been
// installed atomically. Only bind client-side conversations and select focus.
func attachCheckpointAgents(ctx context.Context, dag *dagger.Client, target restoreTarget, focus string) error {
	if live, ok := target.(*sessionRestore); ok {
		live.session.checkpointBaselines = true
	}
	var res struct {
		Agents []struct {
			ID, Handle, Name string
			Parent           *struct{ Handle string }
		}
	}
	if err := dag.Do(ctx, &dagger.Request{Query: `{agents:__agentCheckpointAgents {id handle name parent {handle}}}`}, &dagger.Response{Data: &res}); err != nil {
		return err
	}
	if len(res.Agents) == 0 {
		return errors.New("checkpoint restored no agents")
	}
	agents := make([]restoredAgent, len(res.Agents))
	for i, a := range res.Agents {
		entry := dagui.AgentRestore{ID: a.Handle, Name: a.Name}
		if a.Parent != nil {
			entry.ParentAgentID = a.Parent.Handle
		}
		agents[i] = restoredAgent{entry: entry, agentID: a.ID}
	}
	selected, notice, err := selectFocus(agents, focus)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if err := target.Adopt(ctx, a.entry, a.agentID); err != nil {
			return fmt.Errorf("attach to %s: %w", restoreLabel(a.entry), err)
		}
	}
	if notice != "" && len(agents) > 1 {
		restoreNotice(ctx, notice)
	}
	return target.Focus(ctx, selected.entry, selected.agentID)
}

// displayCheckpointHistory reads only the installed snapshots. A retained
// archive may include messages after the last durable cut; none belong in
// this conversation. An in-process rejoin already has its transcript.
func displayCheckpointHistory(ctx context.Context, dag *dagger.Client, fe archiveFrontend) error {
	display, ok := fe.(interface {
		ShowCheckpointHistory([]idtui.CheckpointTranscript)
	})
	if !ok {
		return nil
	}
	var res struct {
		Agents []struct {
			Handle, Name string
			Snapshot     struct {
				Messages []struct {
					Role    string
					Origin  *struct{ Kind, AgentName, Ref, ReplyTo string }
					Content []struct {
						Kind, Text, ToolName string
						Errored              bool
						Content              []struct{ Kind, Text, MIMEType string }
					}
				}
			}
		}
	}
	if err := dag.Do(ctx, &dagger.Request{Query: `{agents:__agentCheckpointAgents {handle name snapshot {messages {
		role origin {kind agentName ref replyTo} content {kind text toolName errored content {kind text mimeType}}
	}}}}`}, &dagger.Response{Data: &res}); err != nil {
		return err
	}
	var transcripts []idtui.CheckpointTranscript
	for _, a := range res.Agents {
		for _, m := range a.Snapshot.Messages {
			if m.Role != "USER" && m.Role != "ASSISTANT" {
				continue
			}
			for _, b := range m.Content {
				text := b.Text
				role := strings.ToLower(m.Role)
				switch b.Kind {
				case "TEXT":
				case "TOOL_CALL":
					text = "Tool call: " + b.ToolName
				case "TOOL_RESULT":
					var parts []string
					if text != "" {
						parts = append(parts, text)
					}
					// Structured tool results carry their content after any
					// top-level text. Never fetch the media payload itself.
					for _, child := range b.Content {
						switch child.Kind {
						case "TEXT":
							parts = append(parts, child.Text)
						case "IMAGE", "AUDIO", "DOCUMENT":
							parts = append(parts, fmt.Sprintf("[%s: %s]", strings.ToLower(child.Kind), child.MIMEType))
						}
					}
					prefix := "Tool result: "
					if b.Errored {
						prefix = "Tool error: "
					}
					text = prefix + strings.Join(parts, "\n")
					role = "tool"
				case "IMAGE", "AUDIO", "DOCUMENT":
					text = "[" + strings.ToLower(b.Kind) + "]"
				default:
					continue // omit private reasoning and opaque provider data
				}
				if text != "" {
					row := idtui.CheckpointTranscript{Agent: a.Handle, Name: a.Name, Role: role, Text: text}
					if o := m.Origin; o != nil {
						row.OriginKind, row.OriginAgentName, row.OriginRef, row.OriginReplyTo = o.Kind, o.AgentName, o.Ref, o.ReplyTo
					}
					transcripts = append(transcripts, row)
				}
			}
		}
	}
	display.ShowCheckpointHistory(transcripts)
	return nil
}

// checkpointSessions augments the archive picker. A checkpoint does not
// require a sealed archive, or any archive at all. Recover title/date when
// retained, but never mistake an archive's absence for a missing checkpoint.
type checkpointSessions struct {
	dag      *dagger.Client
	archives agentArchiveLister
}

const checkpointState archive.State = "checkpoint"

func (s checkpointSessions) ListAll(ctx context.Context, opts archive.ListOptions) ([]archive.Manifest, error) {
	var res struct{ Traces []string }
	err := s.dag.Do(ctx, &dagger.Request{Query: `{traces:__agentCheckpointTraces}`}, &dagger.Response{Data: &res})
	if err != nil && !missingCheckpointField(err, "__agentCheckpointTraces") {
		return nil, fmt.Errorf("list local checkpoints: %w", err)
	}
	archives, err := s.archives.ListAll(ctx, opts)
	if err != nil {
		if len(res.Traces) == 0 || ctx.Err() != nil {
			return nil, err
		}
		slog.Warn("could not list session archives; showing local checkpoints", "error", err)
	}
	known := make(map[string]int, len(archives))
	for i, m := range archives {
		known[m.TraceID] = i
	}
	for _, id := range res.Traces {
		if i, ok := known[id]; ok {
			// Don't offer to resume an active session.
			if archives[i].State == archive.StateClosed || archives[i].State.Unsealed() {
				archives[i].State = checkpointState
			}
		} else if id != opts.ExcludeTraceID {
			archives = append(archives, archive.Manifest{TraceID: id, State: checkpointState})
		}
	}
	return archives, nil
}
