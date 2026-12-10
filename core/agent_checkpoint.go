package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/opencontainers/go-digest"
	"go.opentelemetry.io/otel/trace"
)

// This branch assumes a dedicated engine: its main clients share a store.
// A trace ID is a locator, not an access-control credential. For a shared
// engine set the override to the empty string to disable the store.
func agentCheckpointStore(ctx context.Context, q *Query) (*agentcheckpoint.Store, error) {
	p, set := os.LookupEnv("_DAGGER_AGENT_CHECKPOINT_DIR")
	if !set {
		p = q.AgentCheckpointDir()
	}
	if p == "" {
		return nil, nil
	}
	if err := q.RequireMainClient(ctx); err != nil {
		return nil, err
	}
	md, err := engine.ClientMetadataFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if md.InertAttachables || !filepath.IsAbs(p) || filepath.Clean(p) == "/" {
		return nil, errors.New("agent checkpoint: requires a live main client and a private absolute directory")
	}
	return OpenCheckpointStore(p)
}

func agentCheckpointName(tid string) (string, error) {
	id, err := trace.TraceIDFromHex(tid)
	if err != nil || id.String() != tid {
		return "", fmt.Errorf("invalid agent checkpoint trace ID %q", tid)
	}
	return "trace-" + tid, nil
}

// A same-trace restore (e.g. unpark) may advance precisely the receipt it
// consumed. A different trace is a fork and must create its own head.
// Never read the current on-disk head to guess the CAS expectation.
type checkpointBase struct {
	name     string
	revision digest.Digest
}

func (b checkpointBase) expected(name string) digest.Digest {
	if b.name == name {
		return b.revision
	}
	return ""
}

func RestoreAgentCheckpoint(ctx context.Context, q *Query, tid string) (string, error) {
	return restoreAgentCheckpoint(ctx, q, tid, "")
}

// RejoinAgentCheckpoint restores the cut the retiring session approved, not
// the trace's latest head. An empty receipt is never a request for latest.
func RejoinAgentCheckpoint(ctx context.Context, q *Query, tid, revision string) (string, error) {
	if revision == "" {
		return "", errors.New("agent checkpoint rejoin requires a revision")
	}
	installed, err := restoreAgentCheckpoint(ctx, q, tid, digest.Digest(revision))
	if err == nil && installed != "" {
		checkpointLogger(ctx, tid).Info("agent checkpoint rejoin installed", "revision", installed)
	}
	return installed, err
}

func restoreAgentCheckpoint(ctx context.Context, q *Query, tid string, revision digest.Digest) (string, error) {
	name, err := agentCheckpointName(tid)
	if err != nil {
		return "", err
	}
	store, err := agentCheckpointStore(ctx, q)
	if err != nil || store == nil {
		return "", err
	}
	if _, bound := ctx.Value(checkpointModelKey{}).(checkpointModel); !bound {
		ctx = WithCheckpointModel(ctx, "", "")
	}
	return loadCheckpointSnapshot(withInstalledCheckpointModules(ctx), q, store, name, revision, true)
}

func StartAgentCheckpoint(ctx context.Context, q *Query) (bool, error) {
	store, err := agentCheckpointStore(ctx, q)
	if err != nil || store == nil {
		return false, err
	}
	name, err := agentCheckpointName(trace.SpanContextFromContext(ctx).TraceID().String())
	if err != nil {
		return false, err
	}
	ars, err := q.Agents(ctx)
	if err != nil {
		return false, err
	}
	base, lease, err := engine.DetachClientScope(ctx, engine.ClientLeaseAgent, name)
	if err != nil {
		return false, err
	}
	ars.mu.Lock()
	if ars.closing || ars.checkpoint.Load() != nil {
		already := !ars.closing && ars.checkpoint.Load().name == name
		ars.mu.Unlock()
		lease.Release()
		if already {
			return true, nil
		}
		return false, errors.New("agent checkpoint: registry closed or writer already active for another trace")
	}
	var lastReleaseWarning time.Time // only the writer releases capture leases
	writer := ars.newAgentCheckpointWriter(base, name, ars.restoredCheckpoint.expected(name), func(ctx context.Context, prev digest.Digest) (string, error) {
		ctx, release, err := dagql.WithFreshOperationLease(ctx)
		if err != nil {
			return "", err
		}
		defer func() {
			if err := release(context.WithoutCancel(ctx)); err != nil && time.Since(lastReleaseWarning) >= time.Minute {
				lastReleaseWarning = time.Now()
				checkpointLogger(ctx, strings.TrimPrefix(name, "trace-")).Warn("agent checkpoint lease release failed")
			}
		}()
		ctx = WithCheckpointModel(ctx, "", "")
		ctx = withInstalledCheckpointModules(ctx)
		rev, err := saveCheckpointSnapshot(ctx, q, store, name, prev)
		if errors.Is(err, agentcheckpoint.ErrCorrupt) && !errors.Is(err, agentcheckpoint.ErrCorruptHead) {
			// Deduplication can hit a damaged input before Commit checks the
			// head. Fence only if that head itself is now provably corrupt.
			if _, _, headErr := store.Load(ctx, name); errors.Is(headErr, agentcheckpoint.ErrCorrupt) {
				err = errors.Join(err, agentcheckpoint.ErrCorruptHead, headErr)
			}
		}
		return rev, err
	}, lease.Release)
	ars.checkpoint.Store(writer)
	if len(ars.entries) != 0 {
		ars.notifyCheckpoint()
	}
	ars.mu.Unlock()
	return true, nil
}

type rotationCutKey struct{}

func FlushAgentCheckpoint(ctx context.Context, q *Query) (string, error) {
	return requestAgentCheckpoint(ctx, q, checkpointRequest{})
}

// ExitAgentCheckpoint returns false, nil only for a deliberate exit from an
// unused prompt. An empty revision (disabled writer) is not such a verdict.
// Ordinary flush, park and rotation never consult this exception.
func ExitAgentCheckpoint(ctx context.Context, q *Query) (bool, error) {
	rev, err := FlushAgentCheckpoint(ctx, q)
	if err == nil {
		if rev == "" {
			return false, errors.New("no checkpoint was published")
		}
		return true, nil
	}
	if !errors.Is(err, errCheckpointSessionResource) {
		return false, err
	}
	ars, checkErr := q.Agents(ctx)
	if checkErr != nil {
		return false, errors.Join(err, checkErr)
	}
	md, checkErr := engine.ClientMetadataFromContext(ctx)
	if checkErr != nil || md == nil || md.ClientID == "" {
		return false, errors.Join(err, checkErr)
	}
	unused, checkErr := withIdleCheckpointServices(ctx, q, func() bool { return ars.unusedPrompt(md.ClientID) })
	if checkErr != nil || !unused {
		return false, errors.Join(err, checkErr)
	}
	return false, nil
}

// Recheck the live registry after projection failed. A failure describes the
// cut the writer attempted, not necessarily what is in the session now.
func (ars *AgentRuntimes) unusedPrompt(client string) bool {
	ars.mu.Lock()
	defer ars.mu.Unlock()
	if ars.closing || ars.restoredCheckpoint.name != "" || ars.checkpointMemo.revision != "" || len(ars.entries) != 1 {
		return false
	}
	for _, rt := range ars.entries {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		ars.waitsMu.Lock()
		defer ars.waitsMu.Unlock()
		if len(ars.waits) != 0 || !rt.unusedComposition || rt.controlOrigin != client || rt.parentHandle != "" || rt.started || rt.activated || rt.msgSeq != 0 || len(rt.subs) != 0 {
			return false
		}
		a, err := rt.checkpointAgentLocked()
		if err != nil || a.State != AgentStateIdle || a.Held || rt.last.Self() != rt.seed.Self() {
			return false
		}
		// A composition that edited the checkout already has unsaved work,
		// even if no one has sent a message. Compare the immutable values,
		// not their paths or the current contents of the host checkout.
		return rt.syncedWorkspace.Self() != nil && rt.seed.Self().mcp != nil && rt.seed.Self().Workspace().Self() == rt.syncedWorkspace.Self()
	}
	return false
}

// PrepareAgentPark takes a fresh cut but leaves the writer running until the
// main client commits to disconnecting from that exact receipt.
func PrepareAgentPark(ctx context.Context, q *Query, rotation bool) (string, error) {
	return requestAgentCheckpoint(ctx, q, checkpointRequest{prepare: true, rotation: rotation})
}

func FinishAgentPark(ctx context.Context, q *Query, revision string, seal bool) (bool, error) {
	if revision == "" {
		return false, errors.New("park handoff requires a receipt")
	}
	got, err := requestAgentCheckpoint(ctx, q, checkpointRequest{finish: revision, seal: seal})
	return got == revision, err
}

func requestAgentCheckpoint(ctx context.Context, q *Query, req checkpointRequest) (string, error) {
	if err := q.RequireMainClient(ctx); err != nil {
		return "", err
	}
	ars, err := q.Agents(ctx)
	if err != nil {
		return "", err
	}
	if w := ars.checkpoint.Load(); w != nil {
		return w.request(ctx, req)
	}
	return "", nil
}

// notifyCheckpoint is only a hint; the worker takes an atomic registry cut
// and checks every member, wait and mailbox before touching the store. A
// single buffered wake guarantees that a change during a save gets another
// attempt, without keeping a queue of old LLM tips or blocking any entry.
func (ars *AgentRuntimes) notifyCheckpoint() {
	if ars != nil {
		if w := ars.checkpoint.Load(); w != nil {
			w.notify()
		}
	}
}

var errCheckpointBusy = errors.New("busy; retry at quiescence")
var errCheckpointCutUnavailable = errors.New("checkpoint cut unavailable")

// Never inherit request logger fields or log the client-supplied session ID
// verbatim. The trace is validated by agentCheckpointName and revisions come
// only from the store (never from a finish/rejoin request).
func checkpointLogger(ctx context.Context, tid string) *slog.Logger {
	log := slog.With("trace", tid)
	if md, err := engine.ClientMetadataFromContext(ctx); err == nil {
		sum := sha256.Sum256([]byte(md.SessionID))
		log = log.With("session_hash", fmt.Sprintf("%x", sum[:16]))
	}
	return log
}

// LogCheckpointRetirement is called only after the server releases this
// session ID. Preparation or even a seal alone does not prove retirement.
func (ars *AgentRuntimes) LogCheckpointRetirement() {
	if log := ars.sealedCheckpoint.Swap(nil); log != nil {
		log.Info("agent checkpoint approved session retired")
	}
}

type agentCheckpointWriter struct {
	name     string
	wake     chan struct{}
	requests chan checkpointRequest
	cancel   context.CancelFunc
	closing  <-chan struct{} // no new flushes, even if a save is stuck in IO
	done     chan struct{}
}

type checkpointRequest struct {
	reply    chan checkpointResult
	rotation bool
	prepare  bool
	finish   string // nonempty for seal/abandon; identifies the prepare
	seal     bool
}

func (req checkpointRequest) cutKind() string {
	switch {
	case req.rotation:
		return "rotation"
	case req.prepare:
		return "park"
	case req.reply != nil:
		return "flush"
	default:
		return "automatic"
	}
}

// Key the per-writer throttle only by a fixed set of reasons. In particular,
// frequent busy wakes must not hide the first warning about a lost head.
func logCheckpointError(log *slog.Logger, last map[string]time.Time, kind string, err error) {
	msg, level, reason := "agent checkpoint cut failed", slog.LevelWarn, "save_failed"
	switch {
	case errors.Is(err, errCheckpointBusy):
		msg, level, reason = "agent checkpoint cut skipped", slog.LevelInfo, "busy"
	case errors.Is(err, errCheckpointCutUnavailable):
		msg, level, reason = "agent checkpoint cut skipped", slog.LevelInfo, "no_safe_cut"
	case errors.Is(err, agentcheckpoint.ErrConflict):
		reason = "head_changed"
	case errors.Is(err, agentcheckpoint.ErrIndeterminate):
		reason = "publication_indeterminate"
	case errors.Is(err, agentcheckpoint.ErrCorruptHead):
		reason = "corrupt_head"
	case errors.Is(err, agentcheckpoint.ErrCorrupt):
		reason = "corrupt_data"
	}
	now := time.Now()
	if now.Sub(last[reason]) >= time.Minute {
		last[reason] = now
		log.Log(context.Background(), level, msg, "kind", kind, "reason", reason)
	}
}

type checkpointResult struct {
	revision string
	err      error
}

// Exactly one writer owns the session's initial CAS expectation and advances
// it only on a verified receipt. Thus a failed capture, stale
// concurrent session, or lost publication acknowledgment cannot rebase a
// stale cut onto a newer durable head. Resume reads the store, not this hint.
func (ars *AgentRuntimes) newAgentCheckpointWriter(base context.Context, name string, prev digest.Digest, save func(context.Context, digest.Digest) (string, error), release func()) *agentCheckpointWriter {
	ctx, cancel := context.WithCancel(base)
	w := &agentCheckpointWriter{name: name, cancel: cancel, closing: ctx.Done(), wake: make(chan struct{}, 1), requests: make(chan checkpointRequest), done: make(chan struct{})}
	log := checkpointLogger(base, strings.TrimPrefix(name, "trace-"))
	log.Info("agent checkpoint writer enabled")
	go func() {
		defer close(w.done)
		defer release()
		var fenced error
		var prepared string
		var sealed bool
		var preparedKind string
		last := map[string]time.Time{}
		for ctx.Err() == nil {
			wake := w.wake
			if sealed {
				wake = nil // keep later changes queued until abandon or teardown
			}
			var req checkpointRequest // zero for an automatic cut
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case req = <-w.requests:
			}
			if req.finish != "" {
				var result checkpointResult
				switch {
				case !req.seal:
					// Idempotent even when cancellation overtakes a delayed seal.
					if prepared == req.finish {
						if approved := ars.sealedCheckpoint.Swap(nil); approved != nil {
							approved.Info("agent checkpoint handoff abandoned")
						}
						prepared, sealed = "", false
					}
					result.revision = req.finish
				case prepared == req.finish && (sealed || len(w.wake) == 0):
					if !sealed {
						approved := log.With("revision", prepared, "kind", preparedKind)
						ars.sealedCheckpoint.Store(approved)
						approved.Info("agent checkpoint handoff sealed")
					}
					sealed = true
					result.revision = prepared
				}
				req.reply <- result
				continue
			}
			if sealed {
				req.reply <- checkpointResult{err: errors.New("checkpoint writer sealed for disconnect")}
				continue
			}
			// Even a rejected intervening cut invalidates the prepare: its
			// wake could represent state missing from the prepared revision.
			prepared = ""
			if fenced != nil {
				if req.reply != nil {
					req.reply <- checkpointResult{err: fenced}
				}
				continue
			}
			kind := req.cutKind()
			result := w.takeCut(ctx, req, prev, func(ctx context.Context, prev digest.Digest) (string, error) {
				rev, err := save(ctx, prev)
				if err != nil && ctx.Err() == nil {
					logCheckpointError(log, last, kind, err)
				}
				return rev, err
			})
			if result.err == nil {
				prev = digest.Digest(result.revision)
				log.Info("agent checkpoint receipt committed", "revision", result.revision, "kind", kind)
				if req.prepare {
					prepared, preparedKind = result.revision, kind
				}
			} else if errors.Is(result.err, agentcheckpoint.ErrConflict) || errors.Is(result.err, agentcheckpoint.ErrIndeterminate) || errors.Is(result.err, agentcheckpoint.ErrCorruptHead) {
				// We no longer know the head. Don't keep generating orphaned
				// inputs for writes that cannot safely advance it.
				fenced = result.err
			}
			if req.reply != nil {
				req.reply <- result
			}
		}
	}()
	return w
}

func (w *agentCheckpointWriter) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *agentCheckpointWriter) takeCut(ctx context.Context, req checkpointRequest, prev digest.Digest, save func(context.Context, digest.Digest) (string, error)) checkpointResult {
	if req.rotation {
		ctx = context.WithValue(ctx, rotationCutKey{}, true)
	}
	// Coalesce notifications queued before the flush, never ones arriving
	// during it. A rejected strict cut does not cover an ordinary wake.
	var pending bool
	if req.reply != nil {
		select {
		case <-w.wake:
			pending = true
		default:
		}
	}
	for {
		rev, err := save(ctx, prev)
		if !errors.Is(err, errCheckpointBusy) {
			if pending && req.prepare && err != nil {
				w.notify()
			}
			return checkpointResult{revision: rev, err: err}
		}
		// Merely observing a dormant agent can briefly hold its mutex;
		// that reader won't send a transition when it unlocks.
		select {
		case <-ctx.Done():
			return checkpointResult{err: ctx.Err()}
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Flush takes a fresh cut after any save already in flight. A prior receipt
// is not evidence of success for an unsafe or unsupported current roster.
func (w *agentCheckpointWriter) flush(ctx context.Context) (string, error) {
	return w.request(ctx, checkpointRequest{})
}

func (w *agentCheckpointWriter) request(ctx context.Context, req checkpointRequest) (string, error) {
	reply := make(chan checkpointResult, 1)
	req.reply = reply
	select {
	case w.requests <- req:
	case <-ctx.Done():
		return "", ctx.Err()
	case <-w.closing:
		return "", errors.New("agent checkpoint writer closed")
	}
	select {
	case r := <-reply:
		return r.revision, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	case <-w.closing:
		return "", errors.New("agent checkpoint writer closed")
	}
}

func (w *agentCheckpointWriter) stop(ctx context.Context) error {
	w.cancel()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		// The save may be stuck in filesystem IO. The worker still owns
		// its lease until it exits, but cannot block unrelated teardown.
		select {
		case <-w.done:
			return nil
		default:
			return ctx.Err()
		}
	}
}
