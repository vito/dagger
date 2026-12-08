package core

import (
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/dagger/dagger/engine/snapshots/testutil"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"testing"
)

func TestBatteryFilesystemRejectsWhiteout(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, ".wh.user-data"), []byte("preserve me"), 0o644))
	require.ErrorContains(t, checkBatteryTree(root), "reserved whiteout name")
}

func TestBatteryStandaloneDirectory(t *testing.T) {
	source, dst := testutil.NewStore(t), testutil.NewStore(t)
	actx, a, as := transferCache(t, source, filepath.Join(t.TempDir(), "a.db"), "a")
	bctx, _, bs := transferCache(t, dst, filepath.Join(t.TempDir(), "b.db"), "b")
	base, _ := source.Build(t, nil, "private-sibling", "not selected")
	snap, _ := source.Build(t, base, "selected/file", "durable")
	v := partTestDirectory(snap, "/selected")
	obj := attachTransferObject(t, actx, a, as, "a", "original", v)
	s, err := agentcheckpoint.Open(filepath.Join(t.TempDir(), "checkpoints"))
	require.NoError(t, err)
	q, err := CurrentQuery(actx)
	require.NoError(t, err)
	frozenSrv, err := frozenSchema(actx, q, as)
	require.NoError(t, err)
	w := BatteryWriter{srv: as, frozen: frozenSrv, store: s, required: map[digest.Digest]bool{}}
	raw, err := w.filesystem(actx, obj)
	require.NoError(t, err)
	r := BatteryReader{srv: bs, store: s}
	encoded, ok := dagql.UnwrapAs[*frozen[*batteryFilesystem]](raw)
	require.True(t, ok)
	out, err := r.filesystem(bctx, encoded.State)
	require.NoError(t, err)
	dir := out.(dagql.ObjectResult[*Directory])
	logicalPath, ok := dir.Self().Dir.Peek()
	require.True(t, ok)
	require.Equal(t, "selected", filepath.Base(logicalPath))
	err = dir.Self().Mount(bctx, dir, func(p string) error {
		data, err := os.ReadFile(filepath.Join(p, "file"))
		require.NoError(t, err)
		require.Equal(t, "durable", string(data))
		return nil
	})
	require.NoError(t, err)
}
