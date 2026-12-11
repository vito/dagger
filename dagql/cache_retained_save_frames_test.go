package dagql

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dagger/dagger/dagql/call"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

// retainedFullSaveCheck compares the retained store, as its saves left it,
// with what one save of the whole closure writes into an empty database now:
// a save that leaves out what it takes for unchanged must leave the same
// rows.
func retainedFullSaveCheck(t *testing.T, closure *retainedCostClosure) {
	t.Helper()
	c, ctx := closure.c, context.WithValue(closure.ctx, runningSaveKey{}, true)
	full, busy, err := c.snapshotRetained(ctx, &retainedStore{}, nil)
	require.NoError(t, err)
	require.Zero(t, busy)
	db, pdb, err := prepareCacheDBs(ctx, filepath.Join(t.TempDir(), "full.db"), false)
	require.NoError(t, err)
	defer closeCacheDBs(db, pdb)
	require.NoError(t, c.applyPersistStateSnapshot(ctx, db, pdb, &full))
	for _, table := range persistCompareTables {
		saved, err := persistTableRows(ctx, c.retained.db, table)
		require.NoError(t, err)
		whole, err := persistTableRows(ctx, db, table)
		require.NoError(t, err)
		// Rows hold whole frames: a failure says how many differ, not which.
		differing := 0
		for _, row := range saved {
			if _, found := slices.BinarySearch(whole, row); !found {
				differing++
			}
		}
		require.True(t, differing == 0 && len(saved) == len(whole),
			"table %s: the saves left %d rows, %d of them not those of a save of the whole closure, which writes %d", table, len(saved), differing, len(whole))
	}
}

// A frame is replaced, never changed in place, and a replacement counts a
// write to its entry's record. So a save of a closure whose entries' counts
// and dependencies are those of the save before encodes no frame again; it
// encodes the frame of an entry whose value changed inside itself, for the
// row it then writes, of one whose frame was replaced or gained its
// content-preferred digest, and of one whose dependencies changed. After
// each, the store holds what a save of the whole
// closure would have written, and a start after the process died restores
// it.
func TestRetainedSaveEncodesOnlyFramesThatCanHaveChanged(t *testing.T) {
	const entries = 20
	closure := newRetainedCostClosure(t, entries, 8)
	c := closure.c
	framesSaved := map[sharedResultID]int{}
	c.testSavedFrame = func(id sharedResultID) { framesSaved[id]++ }
	save := func() (frames, values int) {
		t.Helper()
		clear(framesSaved)
		cost := closure.save(t)
		for _, n := range framesSaved {
			frames += n
		}
		return frames, int(cost.encodes)
	}
	id := func(i int) sharedResultID { return closure.results[i].cacheSharedResult().id }

	frames, values := save()
	require.Equal(t, entries, frames, "the first save encodes every frame")
	require.Equal(t, entries, values)
	retainedFullSaveCheck(t, closure)

	frames, values = save()
	require.Zero(t, frames, "nothing changed: no frame is encoded again")
	require.Equal(t, entries, values, "a live value can change inside itself: each is still encoded and compared")
	retainedFullSaveCheck(t, closure)

	// A value changes inside itself: its row is written, with its frame.
	closure.results[3].cacheSharedResult().loadSelf().(*retainedCostObj).Text = "changed inside itself"
	frames, _ = save()
	require.Equal(t, map[sharedResultID]int{id(3): 1}, framesSaved)
	require.Equal(t, 1, frames)
	require.Equal(t, map[string]int{"RetainedCostObj": 1}, c.retained.changedInside,
		"the save counts the value that changed with nothing its entry keeps saying so")
	retainedFullSaveCheck(t, closure)
	frames, _ = save()
	require.Zero(t, frames, "the row was written: its frame is kept again")
	require.Empty(t, c.retained.changedInside)

	// A frame is replaced, as a taught content digest replaces it.
	res := closure.results[5].cacheSharedResult()
	replaced := res.loadResultCall().fork()
	replaced.ExtraDigests = append(replaced.ExtraDigests, call.ExtraDigest{Digest: digest.FromString("taught"), Label: call.ExtraDigestLabelContent})
	c.egraphMu.Lock()
	res.storeResultCall(replaced)
	c.egraphMu.Unlock()
	frames, _ = save()
	require.Equal(t, map[sharedResultID]int{id(5): 1}, framesSaved)
	require.Equal(t, 1, frames)
	require.Empty(t, c.retained.changedInside, "a frame replaced is a write its entry counted")
	retainedFullSaveCheck(t, closure)

	// A frame gains, in place, the content-preferred digest computed for
	// it, which its JSON carries.
	_, err := closure.results[7].cacheSharedResult().loadResultCall().deriveContentPreferredDigest(c)
	require.NoError(t, err)
	frames, _ = save()
	require.Equal(t, map[sharedResultID]int{id(7): 1}, framesSaved)
	require.Equal(t, 1, frames)
	retainedFullSaveCheck(t, closure)
	frames, _ = save()
	require.Zero(t, frames)

	// An entry's dependencies change: its frame is checked against them
	// again, so it is encoded again.
	require.NoError(t, c.AddExplicitDependency(closure.session, closure.results[9], closure.results[2], "test"))
	frames, _ = save()
	require.Equal(t, map[sharedResultID]int{id(9): 1}, framesSaved)
	require.Equal(t, 1, frames)
	retainedFullSaveCheck(t, closure)

	// One more step, and the store is one a start restores.
	next := closure.add(t, "retained-frames-next", 8, closure.results[entries-1])
	_, err = c.RetainResult(closure.session, next)
	require.NoError(t, err)
	frames, _ = save()
	require.Equal(t, 1, frames, "only the new entry's frame is encoded")
	retainedFullSaveCheck(t, closure)

	killTestCache(t, c)
	_, restarted, _ := retainedStoreTestCache(t, closure.path, "boot-1")
	require.Equal(t, CachePersistenceResetNone, restarted.PersistenceResetReason())
	require.True(t, restarted.RecoveredRetained())
	restarted.egraphMu.RLock()
	restored := len(restarted.resultsByID)
	restarted.egraphMu.RUnlock()
	require.Equal(t, entries+1, restored)
}
