package dagql

import (
	"context"
	"fmt"
)

// PROTOTYPE (proto-journal): an owner edge that is neither a session's nor a
// dependency, so a journaled conversation stays alive with no session holding
// it. It reuses the persisted-edge table (a pruneable edge with no expiry):
// a prune may cut it, and it is only as durable as the in-memory cache — a
// real design needs an edge kind of its own.

// ProtoAnchor gives res an owner edge independent of any session.
func (c *Cache) ProtoAnchor(ctx context.Context, res AnyResult) error {
	shared := res.cacheSharedResult()
	if shared == nil || shared.id == 0 {
		return fmt.Errorf("proto anchor: result is not cache-backed")
	}
	c.lockGraphFor(ctx, workDependency)
	defer c.egraphMu.Unlock()
	if _, found := c.resultsByID[shared.id]; !found {
		return fmt.Errorf("proto anchor: result %d was already collected", shared.id)
	}
	c.upsertPersistedEdgeLocked(ctx, shared, 0, false)
	return nil
}

// ProtoUnanchor drops the edge ProtoAnchor added, collecting what that
// leaves unowned. resultID is the numeric ID of a handle (call.ID.EngineResultID).
func (c *Cache) ProtoUnanchor(ctx context.Context, resultID uint64) error {
	_, _, err := c.removePersistedEdge(ctx, sharedResultID(resultID))
	return err
}
