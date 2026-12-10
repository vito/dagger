package dagql

// THROWAWAY. Not for merging.
//
// The experiment of question 8 of the study note
// tmp/study/option3-recipe-rows.md ("the lazy reference becomes rows"):
// can a registered result with a call frame and no value exist today
// without a lookup serving it as a cache hit?
//
// It also prints the sizes of the structs the note's memory section counts.

import (
	"context"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
)

func TestOption3StudyFrameWithoutValueIsServed(t *testing.T) {
	ctx := cacheTestContext(t.Context())
	cache, err := NewCache(ctx, "", nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cache.CloseDiscardingPersistence()) })

	t.Logf("sizeof: sharedResult=%d ResultCall=%d ResultCallArg=%d ResultCallLiteral=%d ResultCallRef=%d ResultCallType=%d ResultCallModule=%d resultLazy=%d egraphTerm=%d",
		unsafe.Sizeof(sharedResult{}), unsafe.Sizeof(ResultCall{}), unsafe.Sizeof(ResultCallArg{}),
		unsafe.Sizeof(ResultCallLiteral{}), unsafe.Sizeof(ResultCallRef{}), unsafe.Sizeof(ResultCallType{}),
		unsafe.Sizeof(ResultCallModule{}), unsafe.Sizeof(resultLazy{}), unsafe.Sizeof(egraphTerm{}))

	newFrame := func() *ResultCall {
		return &ResultCall{
			Kind:  ResultCallKindField,
			Field: "aCallNobodyRan",
			Type:  NewResultCallType(&ast.Type{NamedType: "Int"}),
		}
	}

	// The only way the cache makes a row with a frame and no value today: a
	// call answered with nothing.
	ran := 0
	frame := newFrame()
	res, err := cache.GetOrInitCall(ctx, "first-session", noopTypeResolver{}, &CallRequest{ResultCall: frame}, func(context.Context) (AnyResult, error) {
		ran++
		return nil, nil
	})
	require.NoError(t, err)
	row := res.cacheSharedResult()
	require.NotNil(t, row)
	state := row.loadPayloadState()
	t.Logf("row %d: hasValue=%t self=%v persistedEnvelope=%v frame=%v", row.id, state.hasValue, state.self, state.persistedEnvelope != nil, row.loadResultCall() != nil)
	require.False(t, state.hasValue, "the row has no value")
	require.Nil(t, state.persistedEnvelope, "nor a saved one")
	require.NotNil(t, row.loadResultCall(), "but it has a frame")

	cache.egraphMu.RLock()
	noValue := row.noValueLocked()
	_, registered := cache.resultsByID[row.id]
	cache.egraphMu.RUnlock()
	t.Logf("registered=%t noValueLocked=%t estimate=%+v", registered, noValue, cache.MetadataEstimate())
	require.True(t, registered)

	// A lookup by the frame's recipe digest, from another session.
	recipe, err := frame.deriveRecipeDigest(cache)
	require.NoError(t, err)
	hit, ok, err := cache.lookupCacheForDigests(ctx, "second-session", noopTypeResolver{}, recipe, nil)
	require.NoError(t, err)
	t.Logf("lookupCacheForDigests: hit=%t", ok)
	if ok {
		t.Logf("  served row %d, value %v", hit.cacheSharedResult().id, hit.Unwrap())
	}

	// The call made again, by a caller whose resolver would return a value.
	again := newFrame()
	res2, err := cache.GetOrInitCall(ctx, "second-session", noopTypeResolver{}, &CallRequest{ResultCall: again}, func(context.Context) (AnyResult, error) {
		ran++
		return cacheTestIntResult(again, 5), nil
	})
	require.NoError(t, err)
	t.Logf("second call: resolver ran %d time(s) in all, served row %d, value %v, hitCache=%t", ran, res2.cacheSharedResult().id, res2.Unwrap(), res2.HitCache())

	// What the note claims: today such a row IS served, as a cached null.
	require.True(t, ok, "a row with a frame and no value is served as a hit")
	require.Equal(t, 1, ran, "and the second call does not run")
	require.Nil(t, res2.Unwrap(), "it is answered with nothing")
	require.False(t, noValue, "noValueLocked does not cover it: an engine has no engine holdings")
}
