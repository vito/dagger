package dagql

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStageSessionResourcesClose(t *testing.T) {
	ctx := t.Context()
	c, err := NewCache(ctx, "", nil, nil)
	require.NoError(t, err)
	group := map[SessionResourceHandle]any{"a": 1}
	stage, err := c.StageSessionResources(ctx, "s", "c", group)
	require.NoError(t, err)
	require.NoError(t, c.Close(ctx))
	require.ErrorIs(t, stage.Commit(), ErrCacheClosed)
	stage.Abort()
	_, err = c.StageSessionResources(ctx, "s", "c", group)
	require.ErrorIs(t, err, ErrCacheClosed)
}

func TestStageSessionResources(t *testing.T) {
	ctx := t.Context()
	c, err := NewCache(ctx, "", nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close(ctx)) })
	const session, client = "consumer", "decoder"
	lookup := func(session string, h SessionResourceHandle) (any, error) {
		return c.ResolveSessionResource(ctx, session, client, h)
	}
	require.NoError(t, c.BindSessionResource(ctx, session, client, "base", "base value"))
	for _, group := range []map[SessionResourceHandle]any{nil, {"data": "provisional", "base": "conflict"}, {"data": nil}, {"": "invalid"}} {
		_, err := c.StageSessionResources(ctx, session, client, group)
		require.Error(t, err)
		_, err = lookup(session, "data")
		require.Error(t, err)
	}
	group := map[SessionResourceHandle]any{"part-A": "reader", "part-B": 17}
	stage, err := c.StageSessionResources(ctx, session, client, group)
	require.NoError(t, err)
	for h, v := range group {
		got, err := lookup(session, h)
		require.NoError(t, err)
		require.Equal(t, v, got)
		_, err = lookup("unrelated-session", h)
		require.Error(t, err)
	}
	_, err = c.StageSessionResources(ctx, session, client, map[SessionResourceHandle]any{"part-A": "other"})
	require.Error(t, err)
	require.Error(t, c.BindSessionResource(ctx, session, "other", "part-B", 42))
	require.NoError(t, c.BindSessionResource(ctx, session, "other", "ordinary", "other"))
	stage.Abort()
	stage.Abort()
	require.Error(t, stage.Commit())
	for h := range group {
		_, err := lookup(session, h)
		require.Error(t, err)
	}
	for _, h := range []SessionResourceHandle{"ordinary", "base"} {
		_, err := lookup(session, h)
		require.NoError(t, err)
	}
	group = map[SessionResourceHandle]any{"new-reader": 19}
	stage, err = c.StageSessionResources(ctx, session, client, group)
	require.NoError(t, err)
	defer stage.Abort()
	require.NoError(t, stage.Commit())
	require.NoError(t, stage.Commit())
	stage.Abort()
	v, err := lookup(session, "new-reader")
	require.NoError(t, err)
	require.Equal(t, 19, v)
	require.NoError(t, c.BindSessionResource(ctx, session, "other", "new-reader", 21))
	pending, err := c.StageSessionResources(ctx, session, client, map[SessionResourceHandle]any{"still-initializing": true})
	require.NoError(t, err)
	require.NoError(t, c.ReleaseSession(ctx, session))
	require.NoError(t, stage.Commit(), "a completed commit remains idempotent after release")
	require.ErrorIs(t, pending.Commit(), ErrCacheSessionReleased)
	pending.Abort()
	_, err = lookup(session, "still-initializing")
	require.ErrorIs(t, err, ErrCacheSessionReleased)
}
