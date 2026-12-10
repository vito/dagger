package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/dagql/call"
)

// EXPERIMENT: what changes when LLM.withTools takes its object as an ordinary
// argument instead of by lazy reference (dagql.InputSpec.LazyRef). These tests
// record what each form does; they decide nothing. Each case runs with the
// argument lazy, as it is declared today, and eager.

// A conversation replayed from its recipe on an engine that does not hold it,
// as a resume on a cache miss does.
//
// Lazy: only the conversation's own calls run. Its withTools frame keeps the
// tool object's whole recipe inline, and when that recipe has too many paths
// to write the replayed conversation is left out of the save.
//
// Eager: every call of the tool object's recipe runs too, and of the tool
// objects it binds in turn (a member agent's). The frame names the object's
// result row, so the conversation is saved however many paths its tool
// object's recipe has.
func TestExperimentEagerWithToolsReplay(t *testing.T) {
	prompt := func(text string) dagql.Selector {
		return dagql.Selector{Field: "withPrompt", Args: []dagql.NamedInput{{Name: "prompt", Value: dagql.NewString(text)}}}
	}
	llm := func(model string) dagql.Selector {
		return dagql.Selector{Field: "llm", Args: []dagql.NamedInput{{Name: "model", Value: dagql.NewString(model)}}}
	}
	withTools := func(t *testing.T, object dagql.AnyResult) dagql.Selector {
		t.Helper()
		id, err := object.ID()
		require.NoError(t, err)
		return dagql.Selector{Field: "withTools", Args: []dagql.NamedInput{{Name: "object", Value: dagql.NewAnyID(id)}}}
	}
	// Too many paths to the tool object's first call to write inline
	// (dagql's maxSavedInlineCallBytes), as in
	// TestReplayedConversationIsSavedOnceItCommitsAStep.
	const joins = 14
	for _, tc := range []struct {
		name string
		lazy bool
		// ran is how many calls the replay runs.
		ran int
		// saved says a restart finds the replayed conversation.
		saved bool
	}{
		{name: "lazy", lazy: true, ran: 3},
		// The chief's three, the member's three, and the shared object's
		// first call and joins.
		{name: "eager", ran: 3 + 3 + 1 + joins, saved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recording, err := dagql.NewCache(t.Context(), "", nil, nil)
			require.NoError(t, err)
			ctx, srv, _ := replaySavedTestServerWithArg(t, "recorded", recording, tc.lazy)
			var shared dagql.ObjectResult[*LLM]
			require.NoError(t, srv.Select(ctx, srv.Root(), &shared, llm("shared")))
			for range joins {
				id, err := shared.ID()
				require.NoError(t, err)
				require.NoError(t, srv.Select(ctx, shared, &shared,
					dagql.Selector{Field: "joined", Args: []dagql.NamedInput{{Name: "other", Value: dagql.NewID[*LLM](id)}}}))
			}
			var member, chief dagql.ObjectResult[*LLM]
			require.NoError(t, srv.Select(ctx, srv.Root(), &member, llm("member"), withTools(t, shared), prompt("member composed")))
			require.NoError(t, srv.Select(ctx, srv.Root(), &chief, llm("chief"), withTools(t, member), prompt("chief composed")))
			chiefRecipe, err := chief.RecipeID(ctx)
			require.NoError(t, err)
			require.NoError(t, recording.ReleaseSession(ctx, "recorded"))
			require.NoError(t, recording.Close(ctx))

			path := filepath.Join(t.TempDir(), "cache.db")
			cache, err := dagql.NewCache(t.Context(), path, nil, nil)
			require.NoError(t, err)
			ctx, srv, ran := replaySavedTestServerWithArg(t, "resumed", cache, tc.lazy)
			loaded, err := srv.Load(ctx, chiefRecipe)
			require.NoError(t, err)
			require.Equal(t, tc.ran, *ran)
			seed, ok := loaded.(dagql.ObjectResult[*LLM])
			require.True(t, ok, "got %T", loaded)
			require.Equal(t, tc.lazy, seed.Self().mcp.boundTools[0].object == nil, "a lazy binding is not loaded, an eager one is")

			// The frame of the replayed withTools: the receiver of the
			// conversation's last call.
			last, err := seed.ResultCall()
			require.NoError(t, err)
			require.NotZero(t, last.Receiver.ResultID)
			bind, err := cache.ResultCallByResultID(ctx, "resumed", last.Receiver.ResultID)
			require.NoError(t, err)
			require.Equal(t, "withTools", bind.Field)
			object := bind.Args[0].Value.ResultRef
			require.NotNil(t, object)
			if tc.lazy {
				require.NotNil(t, object.Call, "the lazy argument's frame keeps the object's recipe inline")
				require.Zero(t, object.ResultID)
			} else {
				require.Nil(t, object.Call)
				require.NotZero(t, object.ResultID, "the eager argument's frame names the object's result row")
			}

			rt := &AgentRuntime{name: "agent", key: "agent-key", retainer: newAgentLeafRetainer(ctx)}
			rt.seed, rt.last = seed, seed
			rt.retain(ctx, seed)
			rt.holdCommitted(ctx, seed)
			rt.lastRevision++
			require.NoError(t, rt.retainer.close(context.WithoutCancel(ctx)))
			require.NoError(t, cache.ReleaseSession(ctx, "resumed"))
			require.NoError(t, cache.WaitSessionRelease(ctx, "resumed"))
			require.NoError(t, cache.Close(ctx))

			cache, err = dagql.NewCache(t.Context(), path, nil, nil)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, cache.Close(context.Background())) })
			ctx, srv, ran = replaySavedTestServerWithArg(t, "restarted", cache, tc.lazy)
			_, err = srv.Load(ctx, chiefRecipe)
			require.NoError(t, err)
			if tc.saved {
				require.Zero(t, *ran, "the replayed conversation was saved: a hit after the restart")
			} else {
				require.Positive(t, *ran, "the save left the replayed conversation out: it replays again")
			}
		})
	}
}

// A conversation's recipe names every object ever bound to it: each state a
// tool left its object in is one more withTools. Only the last binding of a
// type is ever used.
//
// Lazy: a replay constructs none of them, and a superseded one that can no
// longer be constructed is no obstacle.
//
// Eager: a replay constructs every one, superseded or not, and one that fails
// fails the whole load.
func TestExperimentEagerWithToolsReplaysSupersededObjects(t *testing.T) {
	for _, tc := range []struct {
		name string
		lazy bool
	}{
		{name: "lazy", lazy: true},
		{name: "eager"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recipe := func(models ...string) *call.ID {
				id := call.New().Append((&LLM{}).Type(), "llm",
					call.WithArgs(call.NewArgument("model", call.NewLiteralString("chief"), false)))
				for _, model := range models {
					object := call.New().Append((&LLM{}).Type(), "llm",
						call.WithArgs(call.NewArgument("model", call.NewLiteralString(model), false)))
					id = id.Append((&LLM{}).Type(), "withTools",
						call.WithArgs(call.NewArgument("object", call.NewLiteralID(object), false)))
				}
				return id
			}
			cache, err := dagql.NewCache(t.Context(), "", nil, nil)
			require.NoError(t, err)
			ctx, srv, ran := replaySavedTestServerWithArg(t, "resumed", cache, tc.lazy)
			loaded, err := srv.Load(ctx, recipe("state-1", "state-2", "state-3"))
			require.NoError(t, err)
			restored, ok := dagql.UnwrapAs[*LLM](loaded)
			require.True(t, ok)
			require.Len(t, restored.mcp.boundTools, 1, "one binding per type: the last")
			if tc.lazy {
				require.Equal(t, 4, *ran, "the chief's call and its three withTools")
			} else {
				require.Equal(t, 7, *ran, "and the three objects' calls, two of them superseded")
			}

			// A superseded state that can no longer be constructed: its
			// recipe calls a field its type no longer has.
			gone := call.New().
				Append((&LLM{}).Type(), "llm", call.WithArgs(call.NewArgument("model", call.NewLiteralString("state-0"), false))).
				Append((&LLM{}).Type(), "gone")
			stale := call.New().
				Append((&LLM{}).Type(), "llm", call.WithArgs(call.NewArgument("model", call.NewLiteralString("chief"), false))).
				Append((&LLM{}).Type(), "withTools", call.WithArgs(call.NewArgument("object", call.NewLiteralID(gone), false)))
			for _, arg := range recipe("state-3").Args() {
				stale = stale.Append((&LLM{}).Type(), "withTools", call.WithArgs(arg))
			}
			_, err = srv.Load(ctx, stale)
			if tc.lazy {
				require.NoError(t, err)
			} else {
				require.Error(t, err, "the whole conversation fails to load")
			}
		})
	}
}

// A conversation kept in the engine's cache, served to a session that has not
// bound what its tool object was built with (a secret), as a resume on a cache
// hit is.
//
// Lazy: the argument's result is a dependency the conversation only holds
// (dagql's heldDeps). The session is served the conversation and asked for
// nothing; a tool call asks, host-less, and a refusal fails that call only
// (TestConversationIsServedWithoutWhatItsToolObjectsRequire).
//
// Eager: the argument's result is an ordinary dependency, so the conversation
// requires what the object requires. The load asks for the secret at once, in
// the resuming client itself (not host-less, not as a restored binding). With
// the answer it is a hit. Refused, the conversation is a miss, its recipe is
// replayed, the replay constructs the object, and the same refusal fails the
// whole load.
func TestExperimentEagerWithToolsAsksAtResume(t *testing.T) {
	for _, tc := range []struct {
		name  string
		eager bool
		deny  bool
	}{
		{name: "lazy"},
		{name: "lazy, refused", deny: true},
		{name: "eager", eager: true},
		{name: "eager, refused", eager: true, deny: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache, err := dagql.NewCache(t.Context(), "", nil, nil)
			require.NoError(t, err)
			f := &heldToolFixture{cache: cache, query: &hostlessCountingServer{}, eagerArg: tc.eager}
			ctx, srv := f.session(t, "source")
			prompt := func(text string) dagql.Selector {
				return dagql.Selector{Field: "withPrompt", Args: []dagql.NamedInput{{Name: "prompt", Value: dagql.NewString(text)}}}
			}
			var tool dagql.ObjectResult[*LLM]
			require.NoError(t, srv.Select(ctx, srv.Root(), &tool, dagql.Selector{Field: "token"}, prompt("built with the token")))
			toolID, err := tool.ID()
			require.NoError(t, err)
			var conversation dagql.ObjectResult[*LLM]
			require.NoError(t, srv.Select(ctx, srv.Root(), &conversation,
				dagql.Selector{Field: "llm", Args: []dagql.NamedInput{{Name: "model", Value: dagql.NewString("test-model")}}},
				dagql.Selector{Field: "bindLoaded", Args: []dagql.NamedInput{{Name: "object", Value: dagql.NewAnyID(toolID)}}},
				prompt("a step after the binding"),
			))
			recipe, err := conversation.RecipeID(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, f.tokenCalls)
			_, err = cache.RetainResult(ctx, conversation)
			require.NoError(t, err)
			require.NoError(t, cache.ReleaseSession(ctx, "source"))
			require.NoError(t, cache.WaitSessionRelease(ctx, "source"))

			ctx, srv = f.session(t, "resumed")
			ran := f.ran
			if tc.deny {
				f.deny = errors.New("the owner said no")
			}
			_, err = srv.Load(ctx, recipe)
			switch {
			case !tc.eager:
				require.NoError(t, err)
				require.Equal(t, ran, f.ran, "a hit")
				require.Equal(t, 1, f.tokenCalls, "that asks for nothing, so there is nothing to refuse")
			case !tc.deny:
				require.NoError(t, err)
				require.Equal(t, ran, f.ran, "a hit, once the session has the token")
				require.Equal(t, 2, f.tokenCalls, "the load asked for the token")
				require.Zero(t, f.restoredTokenCalls, "as the resuming client itself, not as a restored binding")
				require.Zero(t, f.query.hostless, "and not host-less")
			default:
				require.ErrorContains(t, err, "the owner said no", "the refusal fails the whole load")
				require.Greater(t, f.tokenCalls, 1)
				require.Zero(t, f.restoredTokenCalls)
				require.Zero(t, f.query.hostless)
			}
		})
	}
}
