package core

import (
	"errors"

	"github.com/dagger/dagger/dagql"
)

// SyncedWorkspace is the last baseline imported or successfully exported by the
// client. An old checkpoint may not have one; its edited tip is not evidence.
func (rt *AgentRuntime) SyncedWorkspace() dagql.ObjectResult[*Workspace] {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.syncedWorkspace
}

// ExportWorkspace pins a committed tip and its synchronization boundary as a
// pair. Host IO runs outside the agent lock. A checkpoint cannot cut between
// applying the export and recording the new boundary.
func (rt *AgentRuntime) ExportWorkspace(export func(source, from dagql.ObjectResult[*Workspace]) error) (dagql.ObjectResult[*Workspace], error) {
	var none dagql.ObjectResult[*Workspace]
	rt.mu.Lock()
	if rt.exporting || rt.closing || rt.composing || rt.edit != nil || rt.draining || rt.stepping || (rt.turnOpen && !rt.paused) {
		rt.mu.Unlock()
		return none, errors.New("agent is not at a synchronization boundary")
	}
	from := rt.syncedWorkspace
	if from.Self() == nil {
		rt.mu.Unlock()
		return none, errors.New("no recorded workspace synchronization baseline; cannot save this checkpoint to a checkout")
	}
	if rt.last.Self() == nil || rt.last.Self().Workspace().Self() == nil {
		rt.mu.Unlock()
		return none, errors.New("agent has no workspace to export")
	}
	source := rt.last.Self().Workspace()
	rt.unusedComposition = false
	rt.exporting = true
	rt.mu.Unlock()
	defer func() {
		rt.mu.Lock()
		rt.exporting = false
		rt.mu.Unlock()
		rt.ars.notifyCheckpoint()
	}()
	if err := export(source, from); err != nil {
		return none, err
	}
	rt.mu.Lock()
	rt.syncedWorkspace = source
	rt.mu.Unlock()
	return source, nil
}
