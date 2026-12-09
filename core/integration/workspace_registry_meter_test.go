package core

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dagger.io/dagger"
	"dagger.io/dagger/core"
	"github.com/dagger/testctx"
	"github.com/stretchr/testify/require"
)

// Measure request bodies at the registry, not layer sizes inferred from a
// manifest. Keep failed attempts and retries in the total as they cost bytes
// too. Run a real registry behind the meter; credentials and endpoints from
// the host are not used. Its relative upload locations keep PATCH/PUT on the
// metered connection.
func meteredWorkspaceRegistry(ctx context.Context, t *testctx.T, c *dagger.Client) *core.Service {
	t.Helper()
	q := core.NewQuery(c)
	exe, err := os.Executable()
	require.NoError(t, err)
	registry := q.Container().From("registry:3").
		WithEnvVariable("REGISTRY_HTTP_RELATIVEURLS", "true").
		WithMountedCache("/var/lib/registry", q.CacheVolume("workspace-oci-registry-"+rand.Text())).
		WithExposedPort(5000).AsService()
	meter, err := q.Container().From(wolfiImage).WithFile("/probe", q.Host().File(exe)).
		WithServiceBinding("backend", registry).WithEnvVariable("WORKSPACE_OCI_METER", "1").
		WithExposedPort(5000).AsService(core.ContainerAsServiceOpts{Args: []string{"/probe", "-test.run=^TestWorkspaceOCIMeterSidecar$"}}).Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = meter.Stop(context.WithoutCancel(ctx)) })
	return meter
}

func workspaceRegistrySampler(ctx context.Context, t *testctx.T, c *dagger.Client, svc *core.Service) func() int64 {
	var generation string
	return func() int64 {
		t.Helper()
		out, err := core.NewQuery(c).Container().From(alpineImage).WithServiceBinding("meter", svc).
			WithEnvVariable("SAMPLE_ID", rand.Text()).WithExec([]string{"wget", "-Y", "off", "-qO-", "http://meter:5000/_upload_bytes"}).Stdout(ctx)
		require.NoError(t, err)
		id, count, ok := strings.Cut(strings.TrimSpace(out), " ")
		require.True(t, ok)
		if generation == "" {
			generation = id
		}
		require.Equal(t, generation, id, "upload counter restarted")
		n, err := strconv.ParseInt(count, 10, 64)
		require.NoError(t, err)
		return n
	}
}

type uploadMeter struct{ bytes atomic.Int64 }

func (m *uploadMeter) Write(b []byte) (int, error) {
	m.bytes.Add(int64(len(b)))
	return len(b), nil
}

type meteredUpload struct {
	io.Reader
	io.Closer
}

func TestWorkspaceOCIMeterSidecar(t *testing.T) {
	if os.Getenv("WORKSPACE_OCI_METER") != "1" {
		t.Skip("isolated registry meter sidecar only")
	}
	var total uploadMeter
	var failed atomic.Bool
	generation := rand.Text()
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "backend:5000"})
	proxy.Transport = &http.Transport{Proxy: nil}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		failed.Store(true) // A failed forward may have read only part of the body.
		http.Error(w, err.Error(), http.StatusBadGateway)
	}
	isUpload := func(r *http.Request) bool {
		p := path.Clean(r.URL.Path)
		return r.Method == http.MethodPost && strings.HasSuffix(p, "/blobs/uploads") ||
			(r.Method == http.MethodPatch || r.Method == http.MethodPut) && strings.HasSuffix(path.Dir(p), "/blobs/uploads")
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if isUpload(resp.Request) && resp.StatusCode/100 != 2 {
			failed.Store(true) // Early rejection can leave request bytes unread.
		}
		return nil
	}
	server := http.Server{Addr: ":5000", ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_upload_bytes" {
			if failed.Load() {
				http.Error(w, "incomplete registry measurement", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, generation, " ", total.bytes.Load())
			return
		}
		if r.Body != nil && isUpload(r) {
			r.Body = meteredUpload{io.TeeReader(r.Body, &total), r.Body}
		}
		proxy.ServeHTTP(w, r)
	})}
	t.Fatal(server.ListenAndServe())
}
