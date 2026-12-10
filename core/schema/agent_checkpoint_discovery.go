package schema

import (
	"context"

	"github.com/dagger/dagger/core"
	"github.com/dagger/dagger/dagql"
)

func installAgentCheckpointDiscovery(srv *dagql.Server) {
	dagql.Fields[*core.Query]{
		dagql.Func("__agentCheckpointServicesIdle", func(ctx context.Context, q *core.Query, _ struct{}) (bool, error) {
			return core.AgentCheckpointServicesIdle(ctx, q)
		}).DoNotCache("checks the live session service registry").Reevaluate(),
		dagql.Func("__agentCheckpointTraces", func(ctx context.Context, q *core.Query, _ struct{}) ([]string, error) {
			return core.AgentCheckpointTraces(ctx, q)
		}).DoNotCache("lists current local checkpoint heads").Reevaluate(),
		dagql.Func("__agentCheckpointAgents", func(ctx context.Context, q *core.Query, _ struct{}) (dagql.ObjectResultArray[*core.Agent], error) {
			return core.AgentCheckpointAgents(ctx, q)
		}).View(AfterVersion("v1.0.0-0")).DoNotCache("reads the destination session registry").Reevaluate(),
	}.Install(srv)
}
