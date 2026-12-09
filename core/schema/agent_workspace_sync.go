package schema

import (
	"context"

	"github.com/dagger/dagger/core"
	"github.com/dagger/dagger/dagql"
)

// Only the main client's UI synchronizes these boundaries with its checkout.
func workspaceSyncRuntime(ctx context.Context, parent dagql.ObjectResult[*core.Agent]) (*core.AgentRuntime, error) {
	q, err := core.CurrentQuery(ctx)
	if err != nil {
		return nil, err
	}
	if err := q.RequireMainClient(ctx); err != nil {
		return nil, err
	}
	agents, err := q.Agents(ctx)
	if err != nil {
		return nil, err
	}
	return agents.Require(ctx, parent)
}

func (agentSchema) workspaceBaseline(ctx context.Context, parent dagql.ObjectResult[*core.Agent], _ struct{}) (res dagql.Nullable[dagql.ObjectResult[*core.Workspace]], _ error) {
	rt, err := workspaceSyncRuntime(ctx, parent)
	if err != nil {
		return res, err
	}
	if ws := rt.SyncedWorkspace(); ws.Self() != nil {
		return dagql.NonNull(ws), nil
	}
	return res, nil
}

func (agentSchema) exportWorkspace(ctx context.Context, parent dagql.ObjectResult[*core.Agent], args struct{ Path string }) (res dagql.Result[dagql.ID[*core.Workspace]], _ error) {
	rt, err := workspaceSyncRuntime(ctx, parent)
	if err != nil {
		return res, err
	}
	ws, err := rt.ExportWorkspace(func(source, from dagql.ObjectResult[*core.Workspace]) error {
		id, err := from.ID()
		if err != nil {
			return err
		}
		_, err = (&workspaceSchema{}).export(ctx, source, workspaceExportArgs{Path: args.Path, From: dagql.Opt(dagql.NewID[*core.Workspace](id))})
		return err
	})
	if err != nil {
		return res, err
	}
	id, err := ws.ID()
	if err != nil {
		return res, err
	}
	return dagql.NewResultForCurrentCall(ctx, dagql.NewID[*core.Workspace](id))
}

func (agentSchema) reloadWorkspace(ctx context.Context, parent dagql.ObjectResult[*core.Agent], args struct{ Conversation core.LLMID }) (res dagql.Result[core.AgentID], _ error) {
	rt, err := workspaceSyncRuntime(ctx, parent)
	if err != nil {
		return res, err
	}
	srv, err := core.CurrentDagqlServer(ctx)
	if err != nil {
		return res, err
	}
	llm, err := args.Conversation.Load(ctx, srv)
	if err != nil {
		return res, err
	}
	llm, err = core.WithLLMOwnerAgent(ctx, llm, parent.Self().Handle)
	if err != nil {
		return res, err
	}
	if err := rt.ReloadWorkspace(ctx, llm); err != nil {
		return res, err
	}
	return agentSelfID(ctx, parent)
}
