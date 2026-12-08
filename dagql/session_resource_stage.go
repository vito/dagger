package dagql

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// RequiredSessionResources returns the attached result's effective requirements
// (including transitive dependencies) as of this read. It reads cache metadata
// only; it never loads a payload, resolves a resource, or runs an initializer.
func (c *Cache) RequiredSessionResources(ctx context.Context, res AnyResult) ([]SessionResourceHandle, error) {
	if c == nil || res == nil {
		return nil, errors.New("session resource requirements: missing cache or result")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lock := c.readGraphAs(workDependency)
	defer lock.Unlock()
	row := res.cacheSharedResult()
	if row == nil || row.id == 0 || c.resultsByID[row.id] != row {
		return nil, errors.New("session resource requirements: result is not attached to this cache")
	}
	if err := c.checkRequirementClosureLocked(row); err != nil {
		return nil, err
	}
	if row.requiredSessionResources == nil {
		return nil, nil
	}
	return row.requiredSessionResources.Slice(), nil
}

func (c *Cache) checkRequirementClosureLocked(row *sharedResult) error {
	// The effective set on a settled parent is not final if an explicit
	// dependency is still installing its own children. Fail closed rather
	// than waiting or evaluating that child. This inspection deliberately
	// visits only cache dependency metadata, once per reachable row.
	seen := map[sharedResultID]bool{row.id: true}
	pending := []*sharedResult{row}
	for len(pending) > 0 {
		n := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch n.attachmentState() {
		case resultAttachmentOpen, resultAttachmentFailed:
			return fmt.Errorf("session resource requirements: result %d dependencies not successfully attached", n.id)
		}
		for _, id := range n.deps {
			if seen[id] {
				continue
			}
			seen[id] = true
			d := c.resultsByID[id]
			if d == nil {
				return fmt.Errorf("session resource requirements: missing dependency %d", id)
			}
			pending = append(pending, d)
		}
	}
	return nil
}

// SessionResourceStage is an all-or-nothing group of fresh resource bindings
// for an initializer. While open, its session can resolve those resources but
// ordinary binds may not replace them. Commit makes them ordinary bindings;
// Abort removes them, not any other bindings made while initialization ran.
// Neither method holds a lock across work done by the initializer.
//
// This is for *private construction*, not general revocation. Use fresh,
// attempt-unique handles, never publish the objects being initialized before
// Commit succeeds, and join all users of the stage before Abort. Aborting a
// stage cannot withdraw concrete values already read or undo their effects.
// Do not open another stage with a discarded handle: that would explicitly
// grant access to old values still carrying that requirement.
//
// Use the returned pointer directly; its state is shared by all holders.
// Once committed or aborted its references to the bound payloads are dropped.
type SessionResourceStage struct {
	state *sessionResourceStage
}
type sessionResourceStage struct {
	cache   *Cache
	session string
	// Guarded by cache.sessionMu. nil once settled.
	bindings  map[SessionResourceHandle]*sessionResourceBindings
	committed bool
}

// StageSessionResources atomically installs a nonempty group. The whole group
// is rejected if any handle already exists (including eligibility-only ones).
func (c *Cache) StageSessionResources(ctx context.Context, sessionID, clientID string, values map[SessionResourceHandle]any) (*SessionResourceStage, error) {
	if c == nil || sessionID == "" || clientID == "" || len(values) == 0 {
		return nil, errors.New("stage session resources: need cache, session, client and nonempty bindings")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	op, err := c.beginCacheOperation()
	if err != nil {
		return nil, err
	}
	defer op.finish(false)
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	if c.sessionLifecycle(sessionID).lifecycle.Load()&cacheSessionReleasedBit != 0 {
		return nil, fmt.Errorf("stage session resources: %w", ErrCacheSessionReleased)
	}
	existing := c.sessionHandlesBySession[sessionID]
	for h, v := range values {
		// BindToSession owns this namespace, including bindings not yet made.
		if strings.HasPrefix(string(h), "dagql.session:") {
			return nil, fmt.Errorf("cache-reserved resource handle %q", h)
		}
		if h == "" || v == nil {
			return nil, errors.New("stage session resources: empty key or nil value")
		}
		if c.sessionResourcesBySession[sessionID][h] != nil || (existing != nil && existing.Contains(h)) {
			return nil, fmt.Errorf("session resource %q already bound", h)
		}
	}
	stage := &sessionResourceStage{cache: c, session: sessionID, bindings: make(map[SessionResourceHandle]*sessionResourceBindings, len(values))}
	var additions []SessionResourceHandle
	for h, v := range values {
		additions = append(additions, h)
		b := c.bindSessionResourceLocked(sessionID, clientID, h, v)
		b.staged = true
		stage.bindings[h] = b
	}
	c.addSessionHandlesLocked(sessionID, additions...)
	return &SessionResourceStage{state: stage}, nil
}

// Commit must succeed before the initializer publishes its result. A release
// or abort before commit leaves nothing publishable. A second Commit after
// success is a no-op.
func (s *SessionResourceStage) Commit() error {
	if s == nil || s.state == nil {
		return errors.New("no session resource stage")
	}
	st := s.state
	c := st.cache
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	if st.bindings == nil {
		if st.committed {
			return nil
		}
		return errors.New("session resource stage aborted")
	}
	op, err := c.beginCacheOperation()
	if err != nil {
		return err
	}
	defer op.finish(false)
	if c.sessionLifecycle(st.session).lifecycle.Load()&cacheSessionReleasedBit != 0 {
		return ErrCacheSessionReleased
	}
	for _, b := range st.bindings {
		b.staged = false
	}
	st.bindings = nil
	st.committed = true
	return nil
}

// Abort is safe to defer immediately; it does nothing after Commit or Abort.
func (s *SessionResourceStage) Abort() {
	if s == nil || s.state == nil {
		return
	}
	st := s.state
	c := st.cache
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	if st.bindings == nil {
		return
	}
	if current := c.sessionHandlesBySession[st.session]; current != nil {
		next := current.Copy()
		for h, b := range st.bindings {
			if c.sessionResourcesBySession[st.session][h] == b {
				delete(c.sessionResourcesBySession[st.session], h)
				next.Remove(h)
			}
		}
		c.sessionHandlesBySession[st.session] = next
	}
	st.bindings = nil
}
