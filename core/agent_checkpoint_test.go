package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestCheckpointFenceAfterLostHead(t *testing.T) {
	for _, reason := range []error{agentcheckpoint.ErrConflict, agentcheckpoint.ErrIndeterminate, agentcheckpoint.ErrCorruptHead} {
		t.Run(reason.Error(), func(t *testing.T) {
			var attempts atomic.Int32
			w := NewAgentRuntimes().newAgentCheckpointWriter(t.Context(), "test", "", func(context.Context, digest.Digest) (string, error) {
				attempts.Add(1)
				return "", reason
			}, func() {})
			defer w.stop(context.Background())
			_, err := w.flush(t.Context())
			require.ErrorIs(t, err, reason)
			w.wake <- struct{}{}
			_, err = w.flush(t.Context())
			require.ErrorIs(t, err, reason)
			require.EqualValues(t, 1, attempts.Load())
		})
	}
}

func TestRotationRejectsNestedLLM(t *testing.T) {
	ctx := context.WithValue(t.Context(), rotationCutKey{}, true)
	w := &CheckpointSnapshotWriter{visiting: map[uint64]bool{42: true}}
	_, err := w.edge(ctx, dagql.ObjectResult[*LLM]{})
	require.ErrorContains(t, err, "bound conversation route")
}

func TestRotationCutIsPerRequest(t *testing.T) {
	var cuts []bool
	w := NewAgentRuntimes().newAgentCheckpointWriter(t.Context(), "test", "", func(ctx context.Context, _ digest.Digest) (string, error) {
		strict, _ := ctx.Value(rotationCutKey{}).(bool)
		cuts = append(cuts, strict)
		return "cut", nil
	}, func() {})
	defer w.stop(context.Background())
	_, err := w.request(t.Context(), checkpointRequest{prepare: true, rotation: true})
	require.NoError(t, err)
	_, err = w.flush(t.Context())
	require.NoError(t, err)
	require.Equal(t, []bool{true, false}, cuts)
}

// Model the worker selecting the flush request while an ordinary wake is
// ready. Driving that choice directly avoids racing a goroutine's select.
func TestRotationCutPendingWake(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		before, during, reject, wantWake bool
	}{
		{"rejected with pending change", true, false, true, true},
		{"accepted covers pending change", true, false, false, false},
		{"accepted with later change", true, true, false, true},
		{"rejected with both changes", true, true, true, true},
		{"rejected without change", false, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &agentCheckpointWriter{wake: make(chan struct{}, 1)}
			if tc.before {
				w.notify()
			}
			save := func(ctx context.Context, _ digest.Digest) (string, error) {
				if strict, _ := ctx.Value(rotationCutKey{}).(bool); strict {
					if tc.during {
						w.notify()
					}
					if tc.reject {
						return "", errors.New("unsafe to rotate")
					}
					return "approved", nil
				}
				return "ordinary", nil
			}
			req := checkpointRequest{reply: make(chan checkpointResult, 1), prepare: true, rotation: true}
			cut := w.takeCut(t.Context(), req, "", save)
			require.Equal(t, tc.reject, cut.err != nil)
			select {
			case <-w.wake:
				require.True(t, tc.wantWake)
				ordinary := w.takeCut(t.Context(), checkpointRequest{}, digest.Digest(cut.revision), save)
				require.Equal(t, checkpointResult{revision: "ordinary"}, ordinary)
			default:
				require.False(t, tc.wantWake, "ordinary checkpoint notification lost")
			}
		})
	}
}

func TestParkHandoffWakeDuringPrepare(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ordinary := make(chan digest.Digest, 1)
	var w *agentCheckpointWriter
	w = NewAgentRuntimes().newAgentCheckpointWriter(ctx, "test", "", func(ctx context.Context, prev digest.Digest) (string, error) {
		if ctx.Value(rotationCutKey{}) == true {
			w.notify() // after the cut starts, before the CLI gets its receipt
			return "prepared", nil
		}
		ordinary <- prev
		return "new head", nil
	}, func() {})
	defer w.stop(context.Background())
	rev, err := w.request(ctx, checkpointRequest{prepare: true, rotation: true})
	require.NoError(t, err)
	sealed, err := w.request(ctx, checkpointRequest{finish: rev, seal: true})
	require.NoError(t, err)
	require.Empty(t, sealed, "a pending or already serviced wake invalidates the handoff")
	select {
	case prev := <-ordinary:
		require.Equal(t, rev, prev.String())
	case <-ctx.Done():
		t.Fatal("ordinary wake lost")
	}
}

func TestParkHandoffSealedUntilAbandon(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	saves := make(chan digest.Digest, 4)
	w := NewAgentRuntimes().newAgentCheckpointWriter(ctx, "test", "base", func(ctx context.Context, prev digest.Digest) (string, error) {
		saves <- prev
		return prev.String() + "+", nil
	}, func() {})
	defer w.stop(context.Background())
	rev, err := w.request(ctx, checkpointRequest{prepare: true})
	require.NoError(t, err)
	require.Equal(t, "base", (<-saves).String())
	finish := func(seal bool) string {
		got, err := w.request(ctx, checkpointRequest{finish: rev, seal: seal})
		require.NoError(t, err)
		return got
	}
	require.Equal(t, rev, finish(true))
	w.notify()
	_, err = w.flush(ctx)
	require.ErrorContains(t, err, "sealed")
	require.Equal(t, rev, finish(true), "retry a lost seal acknowledgement")
	require.Empty(t, saves, "sealed writer must never advance the retiring receipt")
	require.Equal(t, rev, finish(false), "new activity abandons the park")
	require.Empty(t, finish(true), "a delayed seal cannot undo abandonment")
	select {
	case prev := <-saves:
		require.Equal(t, rev, prev.String(), "queued wake resumed from the prepared cut")
	case <-ctx.Done():
		t.Fatal("abandon lost the wake")
	}
}

func TestCheckpointEngineSignals(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	const tid = "1234567890abcdef1234567890abcdef"
	const secret = "fake-sensitive-value"
	ctx := engine.ContextWithClientMetadata(t.Context(), &engine.ClientMetadata{SessionID: secret})
	ars := NewAgentRuntimes()
	rev := digest.FromString("committed manifest").String()
	var saveErr error
	w := ars.newAgentCheckpointWriter(ctx, "trace-"+tid, "", func(context.Context, digest.Digest) (string, error) {
		if saveErr != nil {
			return "", saveErr
		}
		return rev, nil
	}, func() {})
	defer w.stop(context.Background())
	for _, reason := range []error{errCheckpointCutUnavailable, errors.New("projection failed")} {
		saveErr = fmt.Errorf("%s: %w", secret, reason)
		for range 3 {
			_, err := w.flush(ctx)
			require.ErrorIs(t, err, reason)
		}
	}
	saveErr = nil
	prepare := func() {
		got, err := w.request(ctx, checkpointRequest{prepare: true, rotation: true})
		require.NoError(t, err)
		require.Equal(t, rev, got)
	}
	finish := func(receipt string, seal bool) string {
		got, err := w.request(ctx, checkpointRequest{finish: receipt, seal: seal})
		require.NoError(t, err)
		return got
	}
	prepare()
	require.Empty(t, finish(secret, true)) // rejected; no event, no caller input logged
	require.Equal(t, rev, finish(rev, true))
	require.Equal(t, rev, finish(rev, true)) // idempotent retry
	require.Equal(t, rev, finish(rev, false))
	ars.LogCheckpointRetirement() // abandoned seal is not a retirement
	require.NotContains(t, logs.String(), "session retired")
	prepare()
	require.Equal(t, rev, finish(rev, true))
	require.NoError(t, w.stop(ctx))
	ars.LogCheckpointRetirement()
	ars.LogCheckpointRetirement()
	got := logs.String()
	require.NotContains(t, got, secret)
	for msg, n := range map[string]int{
		"writer enabled": 1, "cut failed": 1, "cut skipped": 1, "receipt committed": 2,
		"handoff sealed": 2, "handoff abandoned": 1, "approved session retired": 1,
	} {
		require.Equal(t, n, strings.Count(got, "agent checkpoint "+msg), msg)
	}
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		require.Contains(t, line, "trace="+tid)
		require.Contains(t, line, "session_hash=")
		if strings.Contains(line, "retired") || strings.Contains(line, "committed") || strings.Contains(line, "handoff") {
			require.Contains(t, line, "revision="+rev)
			require.Contains(t, line, "kind=rotation")
		}
	}
}

func TestCheckpointTeardownDeadline(t *testing.T) {
	entered, resume, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := NewAgentRuntimes().newAgentCheckpointWriter(t.Context(), "test", "", func(ctx context.Context, _ digest.Digest) (string, error) {
		close(entered)
		<-resume // model an uninterruptible filesystem call
		return "", ctx.Err()
	}, func() { close(released) })
	unblock := sync.OnceFunc(func() { close(resume); <-w.done })
	t.Cleanup(unblock)
	ars := NewAgentRuntimes()
	ars.checkpoint.Store(w)
	ars.notifyCheckpoint()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	witness, err := ars.CloseControl(ctx)
	require.NoError(t, err)
	require.NotNil(t, witness, "checkpoint IO cannot invalidate control revisions")
	_, err = w.flush(ctx)
	require.ErrorContains(t, err, "writer closed")
	err = ars.KillAll(ctx, context.Canceled)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	select {
	case <-released:
		t.Fatal("worker released its lease while save is still in flight")
	default:
	}
}
