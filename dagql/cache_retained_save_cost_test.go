package dagql

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
)

// retainedCostObj is a saved object that names another row, as a step of a
// conversation names the step before it, and counts how many times a save
// encoded it.
type retainedCostObj struct {
	Child   uint64
	Text    string
	encodes *atomic.Int64
}

type retainedCostPayload struct {
	ChildID uint64 `json:"childID,omitempty"`
	Text    string `json:"text,omitempty"`
}

func (*retainedCostObj) Type() *ast.Type {
	return &ast.Type{NamedType: "RetainedCostObj", NonNull: true}
}

func (obj *retainedCostObj) EncodePersistedObject(context.Context, *PersistEncodeContext) (PersistedObjectEncoding, error) {
	if obj.encodes != nil {
		obj.encodes.Add(1)
	}
	payload, err := json.Marshal(retainedCostPayload{ChildID: obj.Child, Text: obj.Text})
	return PersistedObjectEncoding{JSON: payload}, err
}

func (*retainedCostObj) DecodePersistedObject(_ context.Context, _ *PersistDecodeContext, payload json.RawMessage) (Typed, error) {
	var persisted retainedCostPayload
	if err := json.Unmarshal(payload, &persisted); err != nil {
		return nil, err
	}
	return &retainedCostObj{Child: persisted.ChildID, Text: persisted.Text}, nil
}

type retainedCostVisitor struct{}

func (retainedCostVisitor) VisitPersistedReferences(v PersistedPayloadVisit, visit PersistedRefVisitor) (json.RawMessage, error) {
	var persisted retainedCostPayload
	if err := json.Unmarshal(v.Payload, &persisted); err != nil {
		return nil, err
	}
	changed, err := VisitPersistedRow(visit, PersistedRefChild, v.Path.Field("childID"), &persisted.ChildID)
	if err != nil || !changed {
		return v.Payload, err
	}
	return json.Marshal(persisted)
}

func init() {
	RegisterPersistedObjectFamily(PersistedObjectFamily{
		Name: "dagql_test.RetainedCostObj", Typed: (*retainedCostObj)(nil), Visitor: retainedCostVisitor{},
	})
}

// retainedCostClosure is a retained closure for the cost of a save of it:
// one retained root that owns a chain of entries live values.
type retainedCostClosure struct {
	path    string
	ctx     context.Context
	c       *Cache
	srv     *Server
	session context.Context
	// results are the chain's entries, the retained root last, and encodes
	// how many times a save encoded any of their values.
	results []AnyResult
	encodes atomic.Int64
}

// newRetainedCostClosure makes a cache with crash recovery that holds a
// chain of entries results, each a live object naming the one before it as a
// child and depending on it, with a frame that names, in an argument, a call
// of recipeDepth+1 frames inline: the shape of a kept conversation, whose
// every step names its tools by their recipes. The last entry is retained.
func newRetainedCostClosure(tb testing.TB, entries, recipeDepth int) *retainedCostClosure {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "cache.db")
	ctx := cacheTestContext(tb.Context())
	c, err := NewCache(ctx, path, nil, nil, WithCrashRecovery("boot-1"))
	require.NoError(tb, err)
	tb.Cleanup(func() { require.NoError(tb, c.CloseDiscardingPersistence()) })
	srv := newDagqlServerForTest(tb, &persistCodecRoot{})
	srv.InstallObject(NewClass(srv, ClassOpts[*retainedCostObj]{}))
	ctx = srvToContext(ContextWithCache(ctx, c), srv)

	closure := &retainedCostClosure{path: path, ctx: ctx, c: c, srv: srv, session: currentEntryTestSession(ctx, c, "source")}
	var prev AnyResult
	for i := range entries {
		closure.add(tb, fmt.Sprintf("retained-cost-%d", i), recipeDepth, prev)
		prev = closure.results[len(closure.results)-1]
	}
	_, err = c.RetainResult(closure.session, prev)
	require.NoError(tb, err)
	return closure
}

// add makes one more entry of the chain, which names prev as its child.
func (closure *retainedCostClosure) add(tb testing.TB, field string, recipeDepth int, prev AnyResult) AnyResult {
	tb.Helper()
	value := &retainedCostObj{Text: field, encodes: &closure.encodes}
	if prev != nil {
		id, err := closure.c.PersistedResultID(prev)
		require.NoError(tb, err)
		value.Child = id
	}
	frame := savedFrameTestHolder(field, savedFrameTestSharedCall(recipeDepth, 256))
	frame.Type = NewResultCallType(value.Type())
	res, err := closure.c.GetOrInitCall(closure.session, "source", closure.srv, &CallRequest{ResultCall: frame}, func(context.Context) (AnyResult, error) {
		return NewResultForCall(value, frame)
	})
	require.NoError(tb, err)
	if prev != nil {
		require.NoError(tb, closure.c.AddExplicitDependency(closure.session, res, prev, "test"))
	}
	closure.results = append(closure.results, res)
	return res
}

// savedRecords counts the record rows the retained store holds.
func (closure *retainedCostClosure) savedRecords(tb testing.TB) int {
	tb.Helper()
	rows, err := closure.c.retained.pdb.ListMirrorResults(closure.ctx)
	require.NoError(tb, err)
	return len(rows)
}

// retainedSaveCost is what one save of the retained closure cost.
type retainedSaveCost struct {
	took    time.Duration
	bytes   uint64
	objects uint64
	encodes int64
}

func (closure *retainedCostClosure) save(tb testing.TB) retainedSaveCost {
	tb.Helper()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	encodes := closure.encodes.Load()
	start := time.Now()
	require.NoError(tb, closure.c.saveRetained(closure.ctx))
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	return retainedSaveCost{
		took:    took,
		bytes:   after.TotalAlloc - before.TotalAlloc,
		objects: after.Mallocs - before.Mallocs,
		encodes: closure.encodes.Load() - encodes,
	}
}

// What a save of a retained closure costs when nothing changed since the
// save before it, and when one entry was added: the figures a change to the
// save is held against. It is not run in parallel with other tests: it reads
// the process's allocation counts.
func TestRetainedSaveCostOfUnchangedClosure(t *testing.T) {
	const entries, recipeDepth = 1000, 30
	closure := newRetainedCostClosure(t, entries, recipeDepth)

	first := closure.save(t)
	require.Equal(t, entries, closure.savedRecords(t))
	unchanged := closure.save(t)
	again := closure.save(t)

	// One more step of the conversation, retained too. The step before
	// it stays retained: letting its retention go asks for a save behind
	// the test (Cache.ReleaseRetention), which would be counted here.
	root := closure.results[len(closure.results)-1]
	next := closure.add(t, "retained-cost-next", recipeDepth, root)
	_, err := closure.c.RetainResult(closure.session, next)
	require.NoError(t, err)
	oneMore := closure.save(t)
	require.Equal(t, entries+1, closure.savedRecords(t))

	report := func(name string, cost retainedSaveCost, n int) {
		t.Logf("%-28s %9.2f ms %12d B %10d objects %6d encodes | per entry %8.1f us %8d B %6d objects",
			name, float64(cost.took.Microseconds())/1000, cost.bytes, cost.objects, cost.encodes,
			float64(cost.took.Microseconds())/float64(n), cost.bytes/uint64(n), cost.objects/uint64(n))
	}
	t.Logf("retained closure: %d entries, each frame naming a call of %d frames inline", entries, recipeDepth+1)
	report("first save (all new)", first, entries)
	report("second save (unchanged)", unchanged, entries)
	report("third save (unchanged)", again, entries)
	report("save after one more entry", oneMore, entries+1)
}

// BenchmarkRetainedSaveUnchanged is a save of a retained closure nothing
// changed in since the save before it.
func BenchmarkRetainedSaveUnchanged(b *testing.B) {
	for _, shape := range []struct{ entries, recipeDepth int }{{1000, 0}, {1000, 30}, {4000, 30}} {
		b.Run(fmt.Sprintf("entries=%d/recipeFrames=%d", shape.entries, shape.recipeDepth+1), func(b *testing.B) {
			closure := newRetainedCostClosure(b, shape.entries, shape.recipeDepth)
			require.NoError(b, closure.c.saveRetained(closure.ctx))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if err := closure.c.saveRetained(closure.ctx); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(shape.entries), "ns/entry")
		})
	}
}
