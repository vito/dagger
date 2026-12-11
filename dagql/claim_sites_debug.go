package dagql

// EXPERIMENT (tmp/check-release-study only, not for the deploy branch): count
// where results are claimed under a session's own owner scope, to find the
// claims that leave a session holding results until it ends.

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

var sessionClaimSites struct {
	on     atomic.Bool
	mu     sync.Mutex
	counts map[string]int
}

// SetSessionClaimSites turns the counting on or off, and clears the counts.
func SetSessionClaimSites(on bool) {
	sessionClaimSites.mu.Lock()
	sessionClaimSites.counts = map[string]int{}
	sessionClaimSites.mu.Unlock()
	sessionClaimSites.on.Store(on)
}

// SessionClaimSites returns the counts: for each new edge a claim made under
// a session's own scope, "<Type>.<field> <- <caller> <- ..." with the first
// callers outside this package.
func SessionClaimSites() map[string]int {
	sessionClaimSites.mu.Lock()
	defer sessionClaimSites.mu.Unlock()
	return maps.Clone(sessionClaimSites.counts)
}

// DebugOwnerScopes lists every session's owner scopes other than its own:
// "<scope> edges=<n> pins=<n> releasePending=<bool>".
func (c *Cache) DebugOwnerScopes() []string {
	if c == nil {
		return nil
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	var out []string
	for sessionID, scopes := range c.sessionScopedResultIDs {
		for scope, edges := range scopes {
			pins, pending := 0, false
			if pin := c.sessionScopePins[sessionID][scope]; pin != nil {
				pins, pending = pin.count, pin.releasePending
			}
			out = append(out, fmt.Sprintf("%s edges=%d pins=%d releasePending=%t", scope, len(edges), pins, pending))
		}
	}
	return out
}

func recordSessionClaimSite(ctx context.Context, shared *sharedResult) {
	if !sessionClaimSites.on.Load() || ownerScope(ctx) != "" {
		return
	}
	var typeName, field string
	if frame := shared.loadResultCall(); frame != nil {
		field = frame.Field
		if frame.Type != nil {
			typeName = frame.Type.NamedType
		}
	}
	var pcs [64]uintptr
	n := runtime.Callers(3, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var path []string
	for {
		f, more := frames.Next()
		name := f.Function
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if !strings.HasPrefix(name, "dagql.") && !strings.HasPrefix(name, "sync.") && !strings.HasPrefix(name, "runtime.") {
			path = append(path, name)
			if len(path) == 4 {
				break
			}
		}
		if !more {
			break
		}
	}
	key := typeName + "." + field + " <- " + strings.Join(path, " <- ")
	sessionClaimSites.mu.Lock()
	if sessionClaimSites.counts == nil {
		sessionClaimSites.counts = map[string]int{}
	}
	sessionClaimSites.counts[key]++
	sessionClaimSites.mu.Unlock()
}
