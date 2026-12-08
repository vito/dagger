package core

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/dagger/dagger/engine/snapshots/testutil"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

// Build a synthetic roster with a skill directory. All inputs exist on disk
// throughout the pin tests: a missing pin, not a missing file, must refuse
// both publication and reading an opaque legacy revision.
func TestBatteryReceiptClosure(t *testing.T) {
	base := filepath.Join(t.TempDir(), "receipts")
	s, err := OpenBatteryStore(base)
	require.NoError(t, err)
	opaque, err := agentcheckpoint.Open(base)
	require.NoError(t, err)
	source := testutil.NewStore(t)
	ctx, cache, srv := transferCache(t, source, "", "receipt")
	q, err := CurrentQuery(ctx)
	require.NoError(t, err)
	frozenSrv, err := frozenSchema(ctx, q)
	require.NoError(t, err)
	w := &BatteryWriter{srv: srv, frozen: frozenSrv, store: s, required: map[digest.Digest]bool{}}
	ref, _ := source.Build(t, nil, "skill/file", "example")
	dir := attachTransferObject(t, ctx, cache, srv, "receipt", "fixture", partTestDirectory(ref, "/skill"))
	fs, err := w.filesystem(ctx, dir)
	require.NoError(t, err)
	edge := func(o dagql.AnyObjectResult) snapshotEdge {
		id, err := o.ID()
		require.NoError(t, err)
		return snapshotEdge{Row: id.EngineResultID(), value: o}
	}
	pack := fs.Unwrap().(*frozen[*batteryFilesystem]).State.Bundle
	pins := slices.Collect(maps.Keys(w.required))
	require.Len(t, pins, 2)
	layer := pins[0]
	if layer == pack {
		layer = pins[1]
	}
	c, err := freezePayload(ctx, w, &batteryConversation{Owner: "author", Skills: []batterySkill{{Value: edge(fs)}}})
	require.NoError(t, err)
	r, err := freezePayload(ctx, w, &batteryRoster{Version: batteryRosterVersion, Agents: []batteryAgent{{Handle: "author", State: AgentStateIdle, Conversation: edge(c)}}})
	require.NoError(t, err)
	graph, err := cache.ExportMaterializedGraph(ctx, r, snapshotPolicy)
	require.NoError(t, err)
	publishGraph := func(graph dagql.ValueBundle) (digest.Digest, []byte) {
		wire, err := json.Marshal(graph)
		require.NoError(t, err)
		id, err := s.PutBlob(ctx, bytes.NewReader(wire))
		require.NoError(t, err)
		manifest, err := json.Marshal(batteryImage{Version: 2, Graph: id})
		require.NoError(t, err)
		return id, manifest
	}
	g, manifest := publishGraph(graph)
	pins = append(pins, g)
	extra, err := s.PutBlob(ctx, bytes.NewBufferString("unrelated"))
	require.NoError(t, err)
	prev, err := s.Commit(ctx, "current", "", manifest, pins)
	require.NoError(t, err)
	for _, tc := range []struct {
		name   string
		remove digest.Digest
	}{{"graph", g}, {"filesystem", pack}, {"layer", layer}, {"extra", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			bad := slices.DeleteFunc(slices.Clone(pins), func(d digest.Digest) bool { return d == tc.remove })
			if tc.remove == "" {
				bad = append(bad, extra)
			}
			id, err := s.Commit(ctx, "current", prev, manifest, bad)
			require.ErrorIs(t, err, agentcheckpoint.ErrCorrupt)
			require.Empty(t, id)
			got, _, blobs, err := s.LoadScoped(ctx, "current")
			require.NoError(t, err)
			require.Equal(t, prev, got)
			_, err = blobs.OpenBlob(ctx, extra)
			require.ErrorIs(t, err, agentcheckpoint.ErrCorrupt)
			_, err = opaque.Commit(ctx, tc.name, "", manifest, bad)
			require.NoError(t, err)
			id, _, blobs, err = s.LoadScoped(ctx, tc.name)
			require.ErrorIs(t, err, agentcheckpoint.ErrCorrupt)
			require.Empty(t, id)
			require.Nil(t, blobs)
		})
	}
	t.Run("typed operands", func(t *testing.T) {
		// Keep exactly the same reachable ordinals, but put the skill's
		// Directory in a slot that requires a Workspace.
		g := graph
		g.Values = slices.Clone(graph.Values)
		rec := &g.Values[1].Record.Envelope
		var conv frozen[*batteryConversation]
		require.NoError(t, json.Unmarshal(rec.ObjectJSON, &conv))
		conv.State.Workspace = conv.State.Skills[0].Value
		conv.State.Skills = nil
		rec.ObjectJSON, err = json.Marshal(conv)
		require.NoError(t, err)
		d, m := publishGraph(g)
		id, err := s.Commit(ctx, "wrong-kind", "", m, []digest.Digest{d, pack, layer})
		require.ErrorContains(t, err, "operand")
		require.Empty(t, id)
		_, _, err = s.Load(ctx, "wrong-kind")
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}
