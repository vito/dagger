package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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

type countedCheckpointReads struct {
	agentcheckpoint.BlobReader
	count map[digest.Digest]int
}

func (r countedCheckpointReads) OpenBlob(ctx context.Context, d digest.Digest) (io.ReadCloser, error) {
	r.count[d]++
	return r.BlobReader.OpenBlob(ctx, d)
}

// Build a synthetic roster with a skill directory. All inputs exist on disk
// throughout the pin tests: a missing pin, not a missing file, must refuse
// both publication and reading an opaque legacy revision.
func TestCheckpointReceiptClosure(t *testing.T) {
	base := filepath.Join(t.TempDir(), "receipts")
	s, err := OpenCheckpointStore(base)
	require.NoError(t, err)
	opaque, err := agentcheckpoint.Open(base)
	require.NoError(t, err)
	source := testutil.NewStore(t)
	ctx, cache, srv := transferCache(t, source, "", "receipt")
	q, err := CurrentQuery(ctx)
	require.NoError(t, err)
	frozenSrv, err := frozenSchema(ctx, q)
	require.NoError(t, err)
	w := &CheckpointSnapshotWriter{srv: srv, frozen: frozenSrv, store: s, required: map[digest.Digest]bool{}}
	ref, _ := source.Build(t, nil, "skill/file", "example")
	dir := attachTransferObject(t, ctx, cache, srv, "receipt", "fixture", partTestDirectory(ref, "/skill"))
	fs, err := w.filesystem(ctx, dir)
	require.NoError(t, err)
	edge := func(o dagql.AnyObjectResult) snapshotEdge {
		id, err := o.ID()
		require.NoError(t, err)
		return snapshotEdge{Row: id.EngineResultID(), value: o}
	}
	pack := fs.Unwrap().(*frozen[*checkpointFilesystem]).State.Bundle
	pins := slices.Collect(maps.Keys(w.required))
	require.Len(t, pins, 2)
	layer := pins[0]
	if layer == pack {
		layer = pins[1]
	}
	// Distinct rows can still name the same immutable bytes.
	second, err := freezePayload(ctx, w, fs.Unwrap().(*frozen[*checkpointFilesystem]).State)
	require.NoError(t, err)
	c, err := freezePayload(ctx, w, &checkpointConversation{Owner: "author", Skills: []checkpointSkill{{Value: edge(fs)}, {Value: edge(second)}}})
	require.NoError(t, err)
	r, err := freezePayload(ctx, w, &checkpointRoster{Version: checkpointRosterVersion, Agents: []checkpointAgent{{Handle: "author", State: AgentStateIdle, Conversation: edge(c)}}})
	require.NoError(t, err)
	graph, err := cache.ExportMaterializedGraph(ctx, r, snapshotPolicy)
	require.NoError(t, err)
	publishGraph := func(graph dagql.ValueBundle) (digest.Digest, []byte) {
		wire, err := json.Marshal(graph)
		require.NoError(t, err)
		id, err := s.PutBlob(ctx, bytes.NewReader(wire))
		require.NoError(t, err)
		manifest, err := json.Marshal(checkpointImage{Version: 2, Graph: id})
		require.NoError(t, err)
		return id, manifest
	}
	g, manifest := publishGraph(graph)
	reads := countedCheckpointReads{s, map[digest.Digest]int{}}
	require.NoError(t, verifyCheckpointManifest(ctx, manifest, reads))
	require.Equal(t, map[digest.Digest]int{g: 1, pack: 1, layer: 1}, reads.count)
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
	t.Run("selection parent must be a filesystem snapshot", func(t *testing.T) {
		a, err := freezePayload(ctx, w, &checkpointSelection{Parent: edge(fs), Kind: "Directory", Path: "a"})
		require.NoError(t, err)
		b, err := freezePayload(ctx, w, &checkpointSelection{Parent: edge(a), Kind: "Directory", Path: "b"})
		require.NoError(t, err)
		bad, err := freezePayload(ctx, w, &checkpointConversation{Owner: "author", Skills: []checkpointSkill{{Value: edge(b)}}})
		require.NoError(t, err)
		roster, err := freezePayload(ctx, w, &checkpointRoster{Version: checkpointRosterVersion, Agents: []checkpointAgent{{Handle: "author", State: AgentStateIdle, Conversation: edge(bad)}}})
		require.NoError(t, err)
		graph, err := cache.ExportMaterializedGraph(ctx, roster, snapshotPolicy)
		require.NoError(t, err)
		d, m := publishGraph(graph)
		_, err = s.Commit(ctx, "current", prev, m, []digest.Digest{pack, layer, d})
		require.ErrorContains(t, err, "checkpoint selection needs a saved Directory")
		got, _, err := s.Load(ctx, "current")
		require.NoError(t, err)
		require.Equal(t, prev, got)
	})
	t.Run("selection root belongs to the selecting conversation", func(t *testing.T) {
		file, err := freezePayload(ctx, w, &checkpointSelection{Parent: edge(fs), Kind: "File", Path: "file"})
		require.NoError(t, err)
		// The author already binds fs. The reader's tool selection must
		// independently bind that exact Directory row, not just its bytes.
		for _, tc := range []struct {
			parent    dagql.AnyObjectResult
			duplicate bool
			wantErr   string
		}{{second, false, "selection parent is not directly bound by its conversation"}, {second, true, "duplicate checkpoint tool binding type"}, {fs, false, ""}} {
			tools := []checkpointTool{{Value: edge(file), Type: "File"}}
			if tc.duplicate {
				tools = append(tools, checkpointTool{Value: edge(fs), Type: "Directory"}, checkpointTool{Value: edge(second), Type: "Directory"})
			}
			reader, err := freezePayload(ctx, w, &checkpointConversation{Owner: "reader", Tools: tools, Skills: []checkpointSkill{{Value: edge(tc.parent)}}})
			require.NoError(t, err)
			roster, err := freezePayload(ctx, w, &checkpointRoster{Version: checkpointRosterVersion, Agents: []checkpointAgent{{Handle: "author", State: AgentStateIdle, Conversation: edge(c)}, {Handle: "reader", State: AgentStateIdle, Conversation: edge(reader)}}})
			require.NoError(t, err)
			graph, err := cache.ExportMaterializedGraph(ctx, roster, snapshotPolicy)
			require.NoError(t, err)
			d, m := publishGraph(graph)
			_, err = s.Commit(ctx, "owned-selection", "", m, []digest.Digest{pack, layer, d})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		}
	})
	t.Run("typed operands", func(t *testing.T) {
		// Keep exactly the same reachable ordinals, but put the skill's
		// Directory in a slot that requires a Workspace.
		g := graph
		g.Values = slices.Clone(graph.Values)
		rec := &g.Values[1].Record.Envelope
		var conv frozen[*checkpointConversation]
		require.NoError(t, json.Unmarshal(rec.ObjectJSON, &conv))
		conv.State.Workspace = conv.State.Skills[0].Value
		conv.State.Skills = conv.State.Skills[1:]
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
