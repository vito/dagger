package dagql

import (
	"fmt"
	"strings"

	set "github.com/hashicorp/go-set/v3"
)

// StageBatteryPeers binds only freshly minted, restore-attempt-private agent
// references. The decoder needs them to load typed module state before the
// roster is published. The caller aborts the grants if publication fails; no
// ordinary bindings are removed. This is not general-purpose revocation:
// staging must finish all decoder operations before aborting, and must never
// expose a partially constructed object outside the private restore call.
func (c *Cache) StageBatteryPeers(sessionID, clientID, incarnation string, peers []string) (abort func(), err error) {
	if sessionID == "" || clientID == "" || incarnation == "" || len(peers) == 0 {
		return nil, fmt.Errorf("invalid battery staging scope")
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	if c.sessionLifecycle(sessionID).lifecycle.Load()&cacheSessionReleasedBit != 0 {
		return nil, ErrCacheSessionReleased
	}
	grants := make(map[SessionResourceHandle]bool, len(peers))
	for _, peer := range peers {
		if peer == "" || strings.Contains(peer, ":") {
			return nil, fmt.Errorf("invalid battery peer %q", peer)
		}
		h := SessionResourceHandle("agent-reference:" + incarnation + ":" + peer)
		grants[h] = true
		if c.sessionResourcesBySession[sessionID][h] != nil {
			return nil, fmt.Errorf("battery peer already bound: %s", h)
		}
	}
	if c.sessionResourcesBySession == nil {
		c.sessionResourcesBySession = map[string]map[SessionResourceHandle]*sessionResourceBindings{}
	}
	if c.sessionResourcesBySession[sessionID] == nil {
		c.sessionResourcesBySession[sessionID] = map[SessionResourceHandle]*sessionResourceBindings{}
	}
	if c.sessionHandlesBySession == nil {
		c.sessionHandlesBySession = map[string]*set.TreeSet[SessionResourceHandle]{}
	}
	available := set.NewTreeSet(compareSessionResourceHandles)
	if prior := c.sessionHandlesBySession[sessionID]; prior != nil {
		available = prior.Copy()
	}
	for h := range grants {
		c.sessionResourcesBySession[sessionID][h] = &sessionResourceBindings{byClientID: map[string]any{clientID: true}, latestClientID: clientID}
		available.Insert(h)
	}
	c.sessionHandlesBySession[sessionID] = available
	return func() {
		c.sessionMu.Lock()
		defer c.sessionMu.Unlock()
		if prior := c.sessionHandlesBySession[sessionID]; prior != nil {
			next := prior.Copy()
			for h := range grants {
				delete(c.sessionResourcesBySession[sessionID], h)
				next.Remove(h)
			}
			c.sessionHandlesBySession[sessionID] = next
		}
	}, nil
}
