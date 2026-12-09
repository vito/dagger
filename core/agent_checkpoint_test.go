package core

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestCheckpointFenceAfterLostHead(t *testing.T) {
	for _, reason := range []error{agentcheckpoint.ErrConflict, agentcheckpoint.ErrIndeterminate, agentcheckpoint.ErrCorruptHead} {
		t.Run(reason.Error(), func(t *testing.T) {
			var attempts atomic.Int32
			w := newAgentCheckpointWriter(t.Context(), "test", "", func(context.Context, digest.Digest) (string, error) {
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
	w := &BatteryWriter{visiting: map[uint64]bool{42: true}}
	_, err := w.edge(ctx, dagql.ObjectResult[*LLM]{})
	require.ErrorContains(t, err, "bound conversation route")
}

func TestRotationCutIsPerRequest(t *testing.T) {
	var cuts []bool
	w := newAgentCheckpointWriter(t.Context(), "test", "", func(ctx context.Context, _ digest.Digest) (string, error) {
		strict, _ := ctx.Value(rotationCutKey{}).(bool)
		cuts = append(cuts, strict)
		return "cut", nil
	}, func() {})
	defer w.stop(context.Background())
	_, err := w.flushFor(t.Context(), true)
	require.NoError(t, err)
	_, err = w.flush(t.Context())
	require.NoError(t, err)
	require.Equal(t, []bool{true, false}, cuts)
}

func TestCheckpointTeardownDeadline(t *testing.T) {
	entered, resume, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := newAgentCheckpointWriter(t.Context(), "test", "", func(ctx context.Context, _ digest.Digest) (string, error) {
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
