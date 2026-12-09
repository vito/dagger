package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dagger.io/dagger"
	"dagger.io/dagger/core"
	enginecore "github.com/dagger/dagger/core"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/dagger/testctx"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

// A test-only client for the disposable checkpoint service. It runs with just
// one engine's checkpoint volume: upload cannot see the destination, download
// cannot see the source. No endpoint or credentials from the host are used.
const syncDir = "/checkpoint-store/checkpoints"
const syncURL = "http://checkpoint:8080/v1/checkpoints/"
const syncName = "acceptance"
const syncToken = "checkpoint-test-token"
const maxSyncBody = 64 << 20

type syncRevision struct {
	Version  int             `json:"version"`
	Name     string          `json:"name"`
	Previous digest.Digest   `json:"previous,omitempty"`
	Required []digest.Digest `json:"required,omitempty"`
	Manifest []byte          `json:"manifest"`
}

const publisherFile = "/run/secrets/checkpoint-publisher"

type checkpointClient struct {
	client *http.Client
	token  string
}

type countedBlob struct {
	io.Reader
	n int64
}

func (b *countedBlob) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.n += int64(n)
	return n, err
}

func (s checkpointClient) request(ctx context.Context, t *testing.T, method, path string, body io.Reader, code int) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, syncURL+path, body)
	require.NoError(t, err)
	req.SetBasicAuth(s.token, "")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	} else if method == http.MethodPut {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSyncBody+1))
	require.NoError(t, err)
	require.LessOrEqual(t, len(raw), maxSyncBody)
	require.Equalf(t, code, resp.StatusCode, "%s %s", method, path)
	return raw
}
func verifiedSyncRevision(t *testing.T, raw []byte, id digest.Digest) syncRevision {
	t.Helper()
	var r syncRevision
	require.NoError(t, json.Unmarshal(raw, &r))
	canonical, err := json.Marshal(r)
	require.NoError(t, err)
	// The HTTP response may have whitespace. Verify the complete decoded
	// descriptor, not just the manifest, against the publisher's receipt.
	require.Equal(t, id, digest.FromBytes(canonical))
	require.Equal(t, 1, r.Version)
	require.Equal(t, syncName, r.Name)
	require.Empty(t, r.Previous, "first revision fixture")
	require.NotEmpty(t, r.Required)
	for _, d := range r.Required {
		require.NoError(t, d.Validate())
		require.Equal(t, digest.SHA256, d.Algorithm())
	}
	return r
}

// Inspect the wire format independently of LoadRecordingCheckpoint. A cold round trip
// alone also passes on v1's slot dictionary. Require a genuine graph with
// separate conversation rows, not a single value wrapping that dictionary.
func requireNativeGraph(ctx context.Context, t *testing.T, store *agentcheckpoint.Store, r syncRevision) digest.Digest {
	t.Helper()
	var manifest struct {
		Version int           `json:"version"`
		Graph   digest.Digest `json:"graph"`
	}
	dec := json.NewDecoder(bytes.NewReader(r.Manifest))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&manifest))
	require.Equal(t, 2, manifest.Version)
	require.Contains(t, r.Required, manifest.Graph)
	f, err := store.OpenBlob(ctx, manifest.Graph)
	require.NoError(t, err)
	defer f.Close()
	var graph dagql.ValueBundle
	require.NoError(t, json.NewDecoder(io.LimitReader(f, maxSyncBody+1)).Decode(&graph))
	require.Equal(t, dagql.ValueBundleVersion, graph.Version)
	require.Len(t, graph.Roots, 1)
	require.Empty(t, graph.Calls, "no producer calls to replay")
	types := map[string]int{}
	rows := map[uint64]dagql.TransferredValue{}
	for i, v := range graph.Values {
		id := uint64(i + 1)
		require.Equal(t, id, uint64(v.Ordinal))
		require.Equal(t, id, v.SenderNumber)
		require.Equal(t, id, v.Record.ResultID)
		require.Nil(t, v.Record.Call, "producer frame traveled in checkpoint")
		rows[id] = v
		e := v.Record.Envelope
		require.Equal(t, "core.checkpoint."+e.TypeName, e.ObjectCodec)
		require.Empty(t, e.SessionResourceHandle)
		require.Empty(t, e.BoundSession)
		require.Empty(t, v.Held, "must not assume the target holds this row")
		types[e.TypeName]++
	}
	// Read the payload edges, not just the row inventory. The worker's
	// committed history is different from the chief's (still uncommitted).
	type edge struct{ Row uint64 }
	readState := func(id uint64, typ string, state any) {
		t.Helper()
		e := rows[id].Record.Envelope
		require.Equal(t, typ, e.TypeName)
		var object struct{ State json.RawMessage }
		require.NoError(t, json.Unmarshal(e.ObjectJSON, &object))
		require.NoError(t, json.Unmarshal(object.State, state))
	}
	var roster struct {
		Agents []struct {
			Handle        string
			Conversation  edge
			Subscriptions map[string]struct{ States []string }
		}
	}
	readState(uint64(graph.Roots[0].Ordinal), "FrozenRoster", &roster)
	require.Len(t, roster.Agents, 2)
	packs := map[string]digest.Digest{}
	for _, a := range roster.Agents {
		if a.Handle == "worker" {
			require.Equal(t, []string{"FAILED"}, a.Subscriptions["chief"].States)
		}
		var conversation struct {
			Owner     string
			Workspace edge
		}
		readState(a.Conversation.Row, "FrozenConversation", &conversation)
		require.Equal(t, a.Handle, conversation.Owner)
		var ws struct{ Git edge }
		readState(conversation.Workspace.Row, "FrozenWorkspace", &ws)
		var ref struct{ Pack edge }
		readState(ws.Git.Row, "FrozenGitRef", &ref)
		var fs struct{ Bundle digest.Digest }
		readState(ref.Pack.Row, "FrozenFilesystem", &fs)
		require.Contains(t, r.Required, fs.Bundle)
		packs[a.Handle] = fs.Bundle
	}
	require.NotEmpty(t, packs["chief"])
	require.NotEmpty(t, packs["worker"])
	require.NotEqual(t, packs["chief"], packs["worker"])
	t.Logf("native v%d graph %s: %d values %v, %d required blobs", graph.Version, manifest.Graph, len(graph.Values), types, len(r.Required))
	return packs["worker"]
}

func TestCheckpointSyncSidecar(t *testing.T) {
	mode := os.Getenv("CHECKPOINT_TEST_SIDECAR")
	if mode == "" {
		t.Skip("only invoked with an isolated test checkpoint volume")
	}
	ctx := t.Context()
	id, err := digest.Parse(os.Getenv("CHECKPOINT_RECEIPT"))
	require.NoError(t, err)
	require.Equal(t, digest.SHA256, id.Algorithm())
	store, err := enginecore.OpenCheckpointStore(syncDir)
	require.NoError(t, err)
	var source syncRevision
	if mode == "upload" || mode == "withhold" {
		head, _, err := store.Load(ctx, syncName)
		require.NoError(t, err)
		require.Equal(t, id, head)
		raw, err := os.ReadFile(filepath.Join(syncDir, "revisions", id.Encoded()))
		require.NoError(t, err)
		source = verifiedSyncRevision(t, raw, id)
		data := requireNativeGraph(ctx, t, store, source)
		if mode == "withhold" {
			pins := slices.DeleteFunc(slices.Clone(source.Required), func(d digest.Digest) bool { return d == data })
			got, err := store.Commit(ctx, syncName, id, source.Manifest, pins)
			require.Error(t, err)
			require.Empty(t, got, "incomplete successor must not receive a receipt")
			head, _, err = store.Load(ctx, syncName)
			require.NoError(t, err)
			require.Equal(t, id, head, "failed publication changed head")
			// Preserve the foreign, opaque-store fixture. The engine must not
			// treat its envelope as evidence of typed verification.
			opaque, err := agentcheckpoint.Open(syncDir)
			require.NoError(t, err)
			_, err = opaque.Commit(ctx, "incomplete", "", source.Manifest, pins)
			require.NoError(t, err)
			require.NoError(t, os.Mkdir("/checkpoint-store/withheld", 0700))
			require.NoError(t, os.Rename(filepath.Join(syncDir, "blobs", data.Encoded()), filepath.Join("/checkpoint-store/withheld", data.Encoded())))
			t.Logf("withheld required data blob %s", data)
			return
		}
	}
	ip := net.ParseIP(os.Getenv("CHECKPOINT_TEST_IP"))
	require.NotNil(t, ip.To4())
	s := checkpointClient{&http.Client{Timeout: time.Minute, Transport: &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), "8080"))
	}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, syncToken}
	switch mode {
	case "upload":
		r := source
		p, err := json.Marshal(map[string]any{"manifest": r.Manifest, "required": r.Required, "ttlSeconds": 600})
		require.NoError(t, err)
		// Load above verified the typed closure for this immutable revision.
		// Only this publisher, not a blob reader/stager, may attest to it.
		key, err := os.ReadFile(publisherFile)
		require.NoError(t, err)
		publisher := checkpointClient{s.client, string(key)}
		// Verification by the publisher is necessary but not sufficient: the
		// service still checks that it actually has all the bytes before ack.
		publisher.request(ctx, t, "POST", "heads/"+syncName, bytes.NewReader(p), http.StatusUnprocessableEntity)
		s.request(ctx, t, "GET", "heads/"+syncName, nil, http.StatusNotFound)
		var uploaded int64
		for _, d := range r.Required {
			f, err := store.OpenBlob(ctx, d)
			require.NoError(t, err)
			body := &countedBlob{Reader: f}
			s.request(ctx, t, "PUT", "blobs/"+d.String(), body, http.StatusNoContent)
			uploaded += body.n
			_ = f.Close()
		}
		// Even a completely staged, valid revision requires a verified publisher.
		s.request(ctx, t, "POST", "heads/"+syncName, bytes.NewReader(p), http.StatusForbidden)
		s.request(ctx, t, "GET", "heads/"+syncName, nil, http.StatusNotFound)
		raw := publisher.request(ctx, t, "POST", "heads/"+syncName, bytes.NewReader(p), http.StatusOK)
		var receipt struct {
			Revision  digest.Digest
			ExpiresAt time.Time
		}
		require.NoError(t, json.Unmarshal(raw, &receipt))
		require.Equal(t, id, receipt.Revision)
		require.True(t, receipt.ExpiresAt.After(time.Now()))
		t.Logf("remote committed %s (%d blobs; %d uploaded payload bytes; empty backend)", id, len(r.Required), uploaded)
	case "download":
		_, _, err := store.Load(ctx, syncName)
		require.True(t, errors.Is(err, os.ErrNotExist), "destination must start empty")
		raw := s.request(ctx, t, "GET", "heads/"+syncName, nil, http.StatusOK)
		r := verifiedSyncRevision(t, raw, id)
		for _, d := range r.Required {
			raw := s.request(ctx, t, "GET", fmt.Sprintf("revisions/%s/blobs/%s", id, d), nil, http.StatusOK)
			require.Equal(t, d, digest.FromBytes(raw))
			got, err := store.PutBlob(ctx, bytes.NewReader(raw))
			require.NoError(t, err)
			require.Equal(t, d, got)
		}
		// The local engine must not observe a head unless *all* authorized blob
		// reads and verifications succeeded. Use its ordinary fsync+CAS writer.
		got, err := store.Commit(ctx, syncName, "", r.Manifest, r.Required)
		require.NoError(t, err)
		require.Equal(t, id, got)
	default:
		t.Fatalf("invalid sidecar operation %q", mode)
	}
}

type checkpointTransfer struct {
	sidecar   *core.Container
	publisher *core.Secret
}

// Supply a test-only checkout of the publisher-gated remote-cache dev fixture
// via _DAGGER_TEST_CHECKPOINT_CONTEXT or an ephemeral testdata mount. Never
// vendor the private fixture or accept an external server URL.
func startCheckpointTransfer(ctx context.Context, t *testctx.T, outer *dagger.Client) *checkpointTransfer {
	t.Helper()
	q := core.NewQuery(outer)
	exe, err := os.Executable()
	require.NoError(t, err)
	path := os.Getenv("_DAGGER_TEST_CHECKPOINT_CONTEXT")
	if path == "" {
		path = "./testdata/checkpoint-remote-context"
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			t.Skip("opt-in: stage the real remote-cache dev context at testdata/checkpoint-remote-context")
		}
	}
	base := q.Container().From(wolfiImage).WithExec([]string{"apk", "add", "--no-cache", "iptables", "cmd:getent"})
	// Random isolate: never reuse a server or a ledger from an earlier run.
	key := make([]byte, 32)
	_, err = rand.Read(key)
	require.NoError(t, err)
	publisher := q.SetSecret("checkpoint-publisher-"+rand.Text(), hex.EncodeToString(key))
	backend, err := q.Host().Directory(path).DockerBuild(core.DirectoryDockerBuildOpts{Dockerfile: "hack/checkpoint-dev/Dockerfile"}).WithMountedSecret(publisherFile, publisher).WithoutExposedPort(5000).WithEnvVariable("CHECKPOINT_TEST_NONCE", rand.Text()).WithExposedPort(8080).AsService(core.ContainerAsServiceOpts{UseEntrypoint: true}).Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = backend.Stop(context.WithoutCancel(ctx)) })
	return &checkpointTransfer{base.WithFile("/checkpoint-sync.test", q.Host().File(exe)).WithServiceBinding("checkpoint", backend), publisher}
}

const syncOffline = `set -eu
iface=$(awk '$2=="00000000"{print $1;exit}' /proc/net/route)
test -n "$iface"
host=$(getent hosts checkpoint | awk 'NR==1 {print $1}')
test -n "$host"
export CHECKPOINT_TEST_IP="$host"
iptables -I OUTPUT 1 -o "$iface" -j REJECT
iptables -I OUTPUT 1 -o "$iface" -d "$host" -p tcp --dport 8080 -j ACCEPT
if [ -e /proc/net/if_inet6 ] && grep -qw "$iface" /proc/net/if_inet6; then echo 1 > "/proc/sys/net/ipv6/conf/$iface/disable_ipv6"; fi
exec /checkpoint-sync.test -test.v -test.run='^TestCheckpointSyncSidecar$'`

func (s *checkpointTransfer) sync(ctx context.Context, t *testctx.T, mode, receipt string, vol *core.CacheVolume) {
	t.Helper()
	start := time.Now()
	sidecar := s.sidecar
	if mode == "upload" {
		sidecar = sidecar.WithMountedSecret(publisherFile, s.publisher)
	}
	out, err := sidecar.WithMountedCache("/checkpoint-store", vol).WithEnvVariable("CHECKPOINT_TEST_SIDECAR", mode).WithEnvVariable("CHECKPOINT_RECEIPT", receipt).WithEnvVariable("CHECKPOINT_TEST_NONCE", rand.Text()).WithExec([]string{"sh", "-ec", syncOffline}, core.ContainerWithExecOpts{InsecureRootCapabilities: true}).Stdout(ctx)
	require.NoError(t, err)
	t.Logf("%s transfer wall: %s; %s", mode, time.Since(start), out)
}
