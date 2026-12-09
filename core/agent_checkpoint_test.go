package core

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestCheckpointFenceAfterLostHead(t *testing.T) {
	for _, reason := range []error{agentcheckpoint.ErrConflict, agentcheckpoint.ErrIndeterminate} {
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

func TestCheckpointTeardownDeadline(t *testing.T) {
	entered, resume, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := newAgentCheckpointWriter(t.Context(), "test", "", func(ctx context.Context, _ digest.Digest) (string, error) {
		close(entered)
		<-resume // model an uninterruptible filesystem call
		return "", ctx.Err()
	}, func() { close(released) })
	t.Cleanup(func() { close(resume); <-w.done })
	ars := NewAgentRuntimes()
	ars.checkpoint.Store(w)
	ars.notifyCheckpoint()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := ars.CloseControl(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	select {
	case <-released:
		t.Fatal("worker released its lease while save is still in flight")
	default:
	}
}
