package core

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/dagger/dagger/dagql"
	"go.opentelemetry.io/otel/trace"
)

// AgentCheckpointTraces lists the local discovery keys, newest head first.
// No graph, revision, control archive or telemetry is decoded by the picker.
func AgentCheckpointTraces(ctx context.Context, q *Query) ([]string, error) {
	store, err := agentCheckpointStore(ctx, q)
	if err != nil || store == nil {
		return []string{}, err
	}
	names, err := store.ListNames(ctx)
	if err != nil {
		return nil, err
	}
	traces := make([]string, 0, len(names))
	for _, name := range names {
		id, ok := strings.CutPrefix(name, "trace-")
		if !ok {
			continue
		}
		if _, err := trace.TraceIDFromHex(id); err == nil {
			traces = append(traces, id)
		}
	}
	return traces, nil
}

// AgentCheckpointAgents returns handles from the destination's registry, not
// recipes for the source agents. Do not select fields under the registry lock.
func AgentCheckpointAgents(ctx context.Context, q *Query) (dagql.ObjectResultArray[*Agent], error) {
	store, err := agentCheckpointStore(ctx, q)
	if err != nil || store == nil {
		return dagql.ObjectResultArray[*Agent]{}, err
	}
	ars, err := q.Agents(ctx)
	if err != nil {
		return nil, err
	}
	ars.mu.Lock()
	handles := slices.Sorted(maps.Keys(ars.entries))
	ars.mu.Unlock()
	refs := make(dagql.ObjectResultArray[*Agent], 0, len(handles))
	for _, handle := range handles {
		ref, err := AgentReference(ctx, handle)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, nil
}
