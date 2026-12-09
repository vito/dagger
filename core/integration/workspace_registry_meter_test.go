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

func workspaceRegistryUploadBytes(ctx context.Context, t *testctx.T, c *dagger.Client, svc *core.Service) int64 {
	t.Helper()
	out, err := core.NewQuery(c).Container().From(alpineImage).WithServiceBinding("meter", svc).
		WithEnvVariable("SAMPLE_ID", rand.Text()).WithExec([]string{"wget", "-qO-", "http://meter:5000/_upload_bytes"}).Stdout(ctx)
	require.NoError(t, err)
	n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	require.NoError(t, err)
	return n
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
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "backend:5000"})
	proxy.Transport = &http.Transport{Proxy: nil}
	server := http.Server{Addr: ":5000", ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_upload_bytes" {
			fmt.Fprint(w, total.bytes.Load())
			return
		}
		if r.Body != nil && strings.Contains(r.URL.Path, "/blobs/uploads/") {
			r.Body = meteredUpload{io.TeeReader(r.Body, &total), r.Body}
		}
		proxy.ServeHTTP(w, r)
	})}
	t.Fatal(server.ListenAndServe())
}
