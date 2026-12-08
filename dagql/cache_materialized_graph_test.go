package dagql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
)

type graphTestNode struct {
	Name     string
	Children []AnyResult
}
type graphTestPayload struct {
	Name     string   `json:"name"`
	Children []uint64 `json:"children,omitempty"`
}

func (n *graphTestNode) CachePayloadBytes() int64 { return int64(len(n.Name)) }
func (*graphTestNode) Type() *ast.Type            { return &ast.Type{NamedType: "GraphTestNode", NonNull: true} }
func (n *graphTestNode) EncodePersistedObject(_ context.Context, enc *PersistEncodeContext) (PersistedObjectEncoding, error) {
	p := graphTestPayload{Name: n.Name}
	for _, child := range n.Children {
		id, err := enc.ResultRef(child)
		if err != nil {
			return PersistedObjectEncoding{}, err
		}
		p.Children = append(p.Children, id)
	}
	raw, err := json.Marshal(p)
	return PersistedObjectEncoding{JSON: raw}, err
}

type graphTestCount struct{}
type graphTestImplicitID struct{}

func (*graphTestNode) DecodePersistedObject(ctx context.Context, dec *PersistDecodeContext, raw json.RawMessage) (Typed, error) {
	var p graphTestPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if count, ok := ctx.Value(graphTestCount{}).(*int); ok {
		*count++
	}
	if p.Name == "fail" {
		return nil, errors.New("node decode refused")
	}
	if p.Name == "implicit" {
		child, err := dec.ResultRef(ctx, ctx.Value(graphTestImplicitID{}).(uint64))
		return &graphTestNode{Name: p.Name, Children: []AnyResult{child}}, err
	}
	n := &graphTestNode{Name: p.Name}
	for _, id := range p.Children {
		child, err := dec.ResultRef(ctx, id)
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, child)
	}
	return n, nil
}
func (n *graphTestNode) AttachDependencyResults(_ context.Context, _ AnyResult, attach func(AnyResult) (AnyResult, error)) ([]AnyResult, error) {
	for i, res := range n.Children {
		child, err := attach(res)
		if err != nil {
			return nil, err
		}
		n.Children[i] = child
		if n.Name == "nullable child" {
			n.Children[i] = child.NullableWrapped()
		}
	}
	return n.Children, nil
}

type graphTestVisitor struct{}

func (graphTestVisitor) VisitPersistedReferences(v PersistedPayloadVisit, visit PersistedRefVisitor) (json.RawMessage, error) {
	var p graphTestPayload
	if err := json.Unmarshal(v.Payload, &p); err != nil {
		return nil, err
	}
	if p.Name == "" {
		return nil, errors.New("missing node name")
	}
	for i := range p.Children {
		if p.Children[i] == 0 {
			return nil, errors.New("null child")
		}
		if _, err := VisitPersistedRow(visit, PersistedRefChild, v.Path.Field("children").Index(i), &p.Children[i]); err != nil {
			return nil, err
		}
	}
	return json.Marshal(p)
}

const graphTestFamily = "dagql_test.GraphNode"

func init() {
	RegisterPersistedObjectFamily(PersistedObjectFamily{Name: graphTestFamily, Typed: (*graphTestNode)(nil), Visitor: graphTestVisitor{}})
}
func graphTestApprove(name, family string, p json.RawMessage) error {
	if name != "GraphTestNode" || family != graphTestFamily {
		return errors.New("unknown graph node")
	}
	return nil
}

func TestMaterializedGraphViews(t *testing.T) {
	ctx, c, srv := persistedListTestCache(t, "")
	srv.InstallObject(NewClass(srv, ClassOpts[*graphTestNode]{}))
	var nilRoot *ObjectResult[*graphTestNode]
	_, nilErr := c.ExportMaterializedGraph(ctx, nilRoot, graphTestApprove)
	require.Error(t, nilErr)
	leaf := persistedListTestResult(t, ctx, c, srv, "leaf", &graphTestNode{Name: "leaf"})
	parent := persistedListTestResult(t, ctx, c, srv, "parent", &graphTestNode{Name: "nullable child", Children: []AnyResult{leaf}})
	_, err := c.ExportMaterializedGraph(ctx, parent, graphTestApprove)
	require.ErrorContains(t, err, "non-null")
	frame := persistCodecFrame("absent", &graphTestNode{})
	frame.Type.NonNull = false
	absent, err := c.GetOrInitCall(ctx, "test-session", srv, &CallRequest{ResultCall: frame}, func(context.Context) (AnyResult, error) { return nil, nil })
	require.NoError(t, err)
	_, err = c.ExportMaterializedGraph(ctx, absent, graphTestApprove)
	require.Error(t, err)
}

func TestMaterializedGraph(t *testing.T) {
	var wire []byte
	producers := 0
	{
		ctx, c, srv := persistedListTestCache(t, "")
		srv.InstallObject(NewClass(srv, ClassOpts[*graphTestNode]{}))
		c.takeResultIDs(50)
		var producerReceiver AnyResult
		makeNode := func(name string, children ...AnyResult) AnyResult {
			v := &graphTestNode{name, children}
			frame := persistCodecFrame("producer_"+name, v)
			if producerReceiver != nil {
				frame.Receiver = &ResultCallRef{ResultID: rowNumber(producerReceiver)}
			}
			r, err := c.GetOrInitCall(ctx, "test-session", srv, &CallRequest{ResultCall: frame}, func(context.Context) (AnyResult, error) { producers++; return NewObjectResultForCall(v, srv, frame) })
			require.NoError(t, err)
			return r
		}
		shared := makeNode("shared")
		left := makeNode("left", shared)
		right := makeNode("right", shared)
		history := makeNode("history")
		producerReceiver = history
		root := makeNode("root", left, right)
		b, err := c.ExportMaterializedGraph(ctx, root, graphTestApprove)
		require.NoError(t, err)
		require.Len(t, b.Values, 4)
		wire, err = json.Marshal(b)
		require.NoError(t, err)
		require.NotContains(t, string(wire), "producer_")
		require.NotContains(t, string(wire), "history")
		require.Equal(t, 5, producers)
		_, err = c.ExportMaterializedGraph(ctx, root.NullableWrapped(), graphTestApprove)
		require.ErrorContains(t, err, "non-null")
		require.Panics(t, func() {
			_, _ = c.ExportMaterializedGraph(ctx, root, func(string, string, json.RawMessage) error { panic("policy") })
		})
		history.cacheSharedResult().openAttachment(nil)
		_, err = c.ExportMaterializedGraph(ctx, root, graphTestApprove)
		history.cacheSharedResult().endAttachment(nil)
		require.ErrorContains(t, err, "not successfully attached")
		// A transitive session requirement isn't lifted merely because its edge
		// was provenance rather than a payload reference.
		secret := persistCodecFrame("scoped-node", &graphTestNode{})
		scoped, err := c.GetOrInitCall(ctx, "test-session", srv, &CallRequest{ResultCall: secret}, func(context.Context) (AnyResult, error) {
			r, err := NewResultForCall(&graphTestNode{Name: "scoped"}, secret)
			if err != nil {
				return nil, err
			}
			return r.WithSessionResourceHandle(ctx, "private")
		})
		require.NoError(t, err)
		require.NoError(t, c.AddExplicitDependency(ctx, history, scoped, "session scope"))
		_, err = c.ExportMaterializedGraph(ctx, root, graphTestApprove)
		require.ErrorContains(t, err, "scoped")
		require.NoError(t, c.ReleaseSession(ctx, "test-session"))
		require.Zero(t, c.MetadataEstimate().ResultCount)
	}
	require.NotEmpty(t, wire)
	ctx, c, srv := persistedListTestCache(t, "")
	srv.InstallObject(NewClass(srv, ClassOpts[*graphTestNode]{}))
	c.takeResultIDs(100)
	decodes := 0
	ctx = context.WithValue(ctx, graphTestCount{}, &decodes)
	d := digest.FromBytes(wire)
	limit := len(`{"name":"root","children":[2,3]}`)
	_, err := c.ImportMaterializedGraph(ctx, srv, "bounded", wire, d, func(n, f string, p json.RawMessage) error {
		if len(p) > limit {
			return errors.New("payload too large")
		}
		return graphTestApprove(n, f, p)
	})
	require.ErrorContains(t, err, "payload too large")
	require.Zero(t, decodes)
	require.Zero(t, c.MetadataEstimate().ResultCount)
	root, err := c.ImportMaterializedGraph(ctx, srv, "import", wire, d, graphTestApprove)
	require.NoError(t, err)
	require.Equal(t, 4, decodes)
	require.Equal(t, 5, producers)
	node := root.Unwrap().(*graphTestNode)
	require.Equal(t, "root", node.Name)
	left := node.Children[0].Unwrap().(*graphTestNode)
	right := node.Children[1].Unwrap().(*graphTestNode)
	require.Equal(t, "left", left.Name)
	require.Equal(t, "right", right.Name)
	require.Same(t, left.Children[0].cacheSharedResult(), right.Children[0].cacheSharedResult())
	require.Greater(t, rowNumber(left.Children[0]), uint64(100))
	require.Equal(t, "shared", left.Children[0].Unwrap().(*graphTestNode).Name)
	re, err := c.ExportMaterializedGraph(ctx, root, graphTestApprove)
	require.NoError(t, err)
	rewire, err := json.Marshal(re)
	require.NoError(t, err)
	require.Equal(t, wire, rewire)
	require.Zero(t, c.MetadataEstimate().TermCount, "no recipe installed")
	require.Equal(t, 4, c.MetadataEstimate().ResultCount)
	require.EqualValues(t, len("rootleft rightshared")-1, c.MetadataEstimate().PayloadBytes)
	// Distinct calls may all return the same imported object concurrently.
	aliases := make(chan error, 16)
	for i := range cap(aliases) {
		go func() {
			_, err := c.GetOrInitCall(ctx, "import", srv, &CallRequest{ResultCall: persistCodecFrame(fmt.Sprintf("alias%d", i), node)}, func(context.Context) (AnyResult, error) { return root, nil })
			aliases <- err
		}()
	}
	for range cap(aliases) {
		require.NoError(t, <-aliases)
	}
	// The locally attached root and children behave as exact handles. Release
	// of the root session collects the closed graph through its owned edges.
	_, err = c.LoadResultByResultID(ctx, "import", srv, rowNumber(root))
	require.NoError(t, err)
	require.NoError(t, c.ReleaseSession(ctx, "import"))
	require.Zero(t, c.MetadataEstimate().ResultCount)
	require.Zero(t, c.MetadataEstimate().PayloadBytes)
	unrelated := persistedListTestResult(t, ctx, c, srv, "outside", String("unrelated"))
	ctx = context.WithValue(ctx, graphTestImplicitID{}, rowNumber(unrelated))
	for _, tc := range []struct {
		name    string
		edit    func(*ValueBundle)
		decoded bool
	}{
		{"missing row", func(b *ValueBundle) { b.Values = b.Values[:3] }, false},
		{"child points outside", func(b *ValueBundle) {
			b.Values[2].Record.Envelope.ObjectJSON = json.RawMessage(`{"name":"right","children":[77]}`)
		}, false},
		{"extra dependency", func(b *ValueBundle) { b.Values[0].DependencyIDs = append(b.Values[0].DependencyIDs, 4) }, false},
		{"held", func(b *ValueBundle) { b.Values[3].Held = d }, false},
		{"producer", func(b *ValueBundle) { b.Values[3].Record.Call = persistCodecFrame("producer", &graphTestNode{}) }, false},
		{"wrong family", func(b *ValueBundle) { b.Values[3].Record.Envelope.ObjectCodec = "other" }, false},
		{"missing name", func(b *ValueBundle) { b.Values[3].Record.Envelope.ObjectJSON = json.RawMessage(`{}`) }, false},
		{"session grant", func(b *ValueBundle) { b.Values[3].Record.Envelope.BoundSession = "private" }, false},
		{"late decoder error", func(b *ValueBundle) {
			b.Values[0].Record.Envelope.ObjectJSON = json.RawMessage(`{"name":"fail","children":[2,3]}`)
		}, true},
		{"decoder requested undeclared row", func(b *ValueBundle) {
			b.Values[0].Record.Envelope.ObjectJSON = json.RawMessage(`{"name":"implicit","children":[2,3]}`)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b ValueBundle
			require.NoError(t, json.Unmarshal(wire, &b))
			tc.edit(&b)
			broken, err := json.Marshal(b)
			require.NoError(t, err)
			decodes = 0
			r, err := c.ImportMaterializedGraph(ctx, srv, "failure", broken, digest.FromBytes(broken), graphTestApprove)
			require.Error(t, err)
			require.Nil(t, r)
			require.Equal(t, tc.decoded, decodes > 0)
			if tc.name == "decoder requested undeclared row" {
				require.ErrorContains(t, err, "not a declared child")
			}
			require.Equal(t, 1, c.MetadataEstimate().ResultCount)
		})
	}
	badDigest := digest.FromString(fmt.Sprintf("bad:%s", d))
	r, err := c.ImportMaterializedGraph(ctx, srv, "failure", wire, badDigest, graphTestApprove)
	require.Error(t, err)
	require.Nil(t, r)
}
