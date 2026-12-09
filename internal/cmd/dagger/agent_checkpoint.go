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
	err := dag.Do(ctx, &dagger.Request{Query: `{enabled:__agentCheckpointStart}`}, &dagger.Response{Data: &res})
	if missingCheckpointField(err, "__agentCheckpointStart") {
		return false, nil
	}
	return res.Enabled, err
}

func flushAgentCheckpoint(ctx context.Context, dag *dagger.Client) (string, error) {
	// An intentional exit may cancel the prompt before teardown. Give the
	// final cut a chance to finish while there is still a session to capture.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	var res struct{ Revision string }
	err := dag.Do(ctx, &dagger.Request{Query: `{revision:__agentCheckpointFlush}`}, &dagger.Response{Data: &res})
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

// The registry and its mailbox/subscription graph have already been
// installed atomically. Only bind client-side conversations and select focus.
func attachCheckpointAgents(ctx context.Context, dag *dagger.Client, target restoreTarget, focus string) error {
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
