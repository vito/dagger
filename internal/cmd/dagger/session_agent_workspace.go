package daggercmd

import (
	"context"
	"errors"

	"dagger.io/dagger"
	"dagger.io/dagger/core"
)

func (a *sessionAgent) spawnWithWorkspaceBaseline(ctx context.Context) (*core.Agent, error) {
	id, err := a.llm.ID(ctx)
	if err != nil {
		return nil, err
	}
	vars := map[string]any{"id": id, "name": a.name}
	if base := a.lastSynced(); base != nil {
		baseID, err := base.ID(ctx)
		if err != nil {
			return nil, err
		}
		vars["base"] = baseID
	}
	var res struct{ Node struct{ Agent core.ID } }
	err = a.session.dag.Do(ctx, &dagger.Request{Query: `query($id:ID!,$name:String!,$base:ID){node(id:$id){... on LLM {agent:__spawnWithWorkspaceBaseline(name:$name,baseline:$base)}}}`, Variables: vars}, &dagger.Response{Data: &res})
	if err != nil {
		return nil, err
	}
	if res.Node.Agent == "" {
		return nil, errors.New("spawn returned no agent")
	}
	return core.Ref[*core.Agent](core.NewQuery(a.session.dag), res.Node.Agent), nil
}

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
