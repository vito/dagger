package daggercmd

import (
	"context"
	"errors"

	"dagger.io/dagger"
	"dagger.io/dagger/core"
)

func (l liveAgent) workspaceBoundary(ctx context.Context) (*core.Workspace, error) {
	id, err := l.agent.ID(ctx)
	if err != nil {
		return nil, err
	}
	var response struct {
		Node struct{ Baseline *struct{ ID core.ID } }
	}
	err = l.dag.Do(ctx, &dagger.Request{Query: `query($id:ID!){node(id:$id){... on Agent {baseline:__agentWorkspaceBaseline{id}}}}`, Variables: map[string]any{"id": id}}, &dagger.Response{Data: &response})
	if err != nil || response.Node.Baseline == nil {
		return nil, err
	}
	return core.Ref[*core.Workspace](core.NewQuery(l.dag), response.Node.Baseline.ID), nil
}

func (l liveAgent) exportWorkspace(ctx context.Context, path string) (*core.Workspace, error) {
	id, err := l.agent.ID(ctx)
	if err != nil {
		return nil, err
	}
	var response struct{ Node struct{ Saved core.ID } }
	err = l.dag.Do(ctx, &dagger.Request{Query: `query($id:ID!,$path:String!){node(id:$id){... on Agent {saved:__exportWorkspace(path:$path)}}}`, Variables: map[string]any{"id": id, "path": path}}, &dagger.Response{Data: &response})
	if err != nil {
		return nil, err
	}
	if response.Node.Saved == "" {
		return nil, errors.New("workspace export returned no saved boundary")
	}
	return core.Ref[*core.Workspace](core.NewQuery(l.dag), response.Node.Saved), nil
}

func (l liveAgent) reloadWorkspace(ctx context.Context, llm *core.LLM) error {
	id, err := l.agent.ID(ctx)
	if err != nil {
		return err
	}
	conversation, err := llm.ID(ctx)
	if err != nil {
		return err
	}
	var response struct{ Node struct{ Reloaded core.ID } }
	err = l.dag.Do(ctx, &dagger.Request{Query: `query($id:ID!,$conversation:ID!){node(id:$id){... on Agent {reloaded:__reloadWorkspace(conversation:$conversation)}}}`, Variables: map[string]any{"id": id, "conversation": conversation}}, &dagger.Response{Data: &response})
	if err == nil && response.Node.Reloaded == "" {
		return errors.New("workspace reload returned no agent")
	}
	return err
}
