package core

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"dagger.io/dagger/core"
	"github.com/dagger/dagger/engine/config"
	"github.com/dagger/testctx"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/google/pprof/profile"
	"github.com/stretchr/testify/require"
)

// TestWorkspaceOCILayerRecovery saves materialized files, not the Workspace
// recipe or a Git patch. Neither a checkout nor an engine cache is a restore
// input. All pushes use the same disposable registry repository.
func (WorkspaceSuite) TestWorkspaceOCILayerRecovery(ctx context.Context, t *testctx.T) {
	const host = "workspace-registry:5000"
	const repo = "dagger/selected"
	const tag = host + "/" + repo + ":save"
	outer := connect(ctx, t)
	registry := meteredWorkspaceRegistry(ctx, t, outer)
	newEngine := func() *core.Container {
		return devEngineContainer(outer, engineWithConfig(ctx, t, func(_ context.Context, _ *testctx.T, cfg config.Config) config.Config {
			if cfg.Registries == nil {
				cfg.Registries = map[string]config.RegistryConfig{}
			}
			cfg.Registries[host] = config.RegistryConfig{PlainHTTP: ptr(true)}
			return cfg
		})).WithServiceBinding("workspace-registry", registry)
	}
	producer, tunnel, ep := startArchiveEngine(ctx, t, outer, newEngine())
	checkout, git := workspaceExportCheckout(ctx, t) // base.txt is a sibling, never in the image
	dir := filepath.Join(checkout, "selected")
	require.NoError(t, os.Mkdir(dir, 0755))
	write := func(name, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0644))
	}
	write(".gitignore", "base.bin\nprobe.test\n!heap.pprof.gz\n")
	write("go.mod", "module example.test/probe\n\ngo 1.22\n")
	write("probe_test.go", workspaceOCIProbe)
	write("obsolete", "old\n")
	git("add", "selected")
	git("commit", "-m", "selected tree")
	baseBytes := make([]byte, 8<<20)
	_, err := rand.Read(baseBytes)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "base.bin"), baseBytes, 0644))

	open := func() *core.Query { return core.NewQuery(isolatedWorkspaceClient(ctx, t, ep, checkout, nil)) }
	uploaded := workspaceRegistrySampler(ctx, t, outer, registry)
	q := open()
	initial := uploaded()
	seed := q.CurrentWorkspace().Directory("/selected") // no Git filters
	baseRef, err := q.Container().WithRootfs(seed).Publish(ctx, tag)
	require.NoError(t, err)
	baseUpload := uploaded() - initial

	buildWorkspaceOCIProbe(ctx, t, dir)
	require.NoError(t, os.Remove(filepath.Join(dir, "obsolete")))
	status := git("status", "--ignored", "--porcelain", "--", "selected")
	require.Contains(t, status, "!! selected/probe.test")
	require.Contains(t, status, "?? selected/heap.pprof.gz")
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		return b
	}
	pprof := read("heap.pprof.gz")
	require.True(t, bytes.HasPrefix(pprof, []byte{0x1f, 0x8b}), "expected a gzip profile")
	parsed, err := profile.ParseData(pprof)
	require.NoError(t, err)
	require.NotEmpty(t, parsed.Sample)
	sourceFiles, err := os.ReadDir(dir)
	require.NoError(t, err)
	var paths, want []string
	for _, entry := range sourceFiles {
		file := entry.Name()
		paths = append(paths, file)
		st, err := os.Stat(filepath.Join(dir, file))
		require.NoError(t, err)
		want = append(want, fmt.Sprintf("%s sha256=%x mode=%04o", file, sha256.Sum256(read(file)), st.Mode().Perm()))
	}

	// A new client sees the changed checkout. Apply its selected Directory
	// diff to the *pulled* rootfs, not to a flattened replacement tree.
	q = open()
	base := q.Container().From(baseRef)
	root := base.Rootfs()
	changes := q.CurrentWorkspace().Directory("/selected").Changes(root)
	nextRef, err := base.WithRootfs(root.WithChanges(changes)).Publish(ctx, tag)
	require.NoError(t, err)
	deltaUpload := uploaded() - initial - baseUpload
	require.NotEqual(t, baseRef, nextRef)

	_, err = producer.Stop(ctx, core.ServiceStopOpts{Kill: true})
	require.NoError(t, err)
	_, _ = tunnel.Stop(ctx)
	require.NoError(t, os.RemoveAll(checkout))

	// Inspect the distribution objects directly, including the names inside
	// the change tar. HEADs or equal layer digests alone do not prove reuse
	// on the wire, hence the separate request-body meter above.
	registryTunnel, err := core.NewQuery(outer).Host().Tunnel(registry).Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = registryTunnel.Stop(context.WithoutCancel(ctx)) })
	registryAddr, err := registryTunnel.Endpoint(ctx)
	require.NoError(t, err)
	inspect := func(ref string) (*v1.Manifest, v1.Image) {
		_, digest, ok := strings.Cut(ref, "@")
		require.True(t, ok)
		d, err := name.NewDigest(registryAddr+"/"+repo+"@"+digest, name.Insecure)
		require.NoError(t, err)
		img, err := remote.Image(d, remote.WithContext(ctx), remote.WithAuth(authn.Anonymous))
		require.NoError(t, err)
		raw, err := img.RawManifest()
		require.NoError(t, err)
		require.Equal(t, digest, fmt.Sprintf("sha256:%x", sha256.Sum256(raw)))
		m, err := img.Manifest()
		require.NoError(t, err)
		require.Equal(t, types.OCIManifestSchema1, m.MediaType)
		return m, img
	}
	baseManifest, seedImage := inspect(baseRef)
	nextManifest, img := inspect(nextRef)
	require.Len(t, baseManifest.Layers, 1)
	require.Len(t, nextManifest.Layers, 2)
	require.Equal(t, baseManifest.Layers[0], nextManifest.Layers[0])
	delta := nextManifest.Layers[1]
	require.Equal(t, baseManifest.Layers[0].Size+baseManifest.Config.Size, baseUpload)
	require.Equal(t, delta.Size+nextManifest.Config.Size, deltaUpload)
	t.Logf("base=%s layer=%s blob upload=%d; next=%s delta=%s blob upload=%d", baseRef, baseManifest.Layers[0].Digest, baseUpload, nextRef, delta.Digest, deltaUpload)
	layerEntries := func(img v1.Image, d v1.Descriptor) []string {
		t.Helper()
		layer, err := img.LayerByDigest(d.Digest)
		require.NoError(t, err)
		r, err := layer.Uncompressed()
		require.NoError(t, err)
		defer r.Close()
		tr := tar.NewReader(r)
		var entries []string
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return entries
			}
			require.NoError(t, err)
			if path.Clean(h.Name) != "." {
				entries = append(entries, path.Clean(h.Name))
			}
		}
	}
	require.ElementsMatch(t, []string{".wh.obsolete", "probe.test", "heap.pprof.gz"}, layerEntries(img, delta))

	// Move the mutable tag away. A consumer that falls back to the tag
	// instead of loading the requested digest won't find the executable.
	moved, err := name.NewTag(registryAddr+"/"+repo+":save", name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.Tag(moved, seedImage, remote.WithContext(ctx), remote.WithAuth(authn.Anonymous)))

	_, _, dest := startArchiveEngine(ctx, t, outer, newEngine()) // unique /var/lib/dagger
	q = core.NewQuery(isolatedWorkspaceClient(ctx, t, dest, t.TempDir(), nil))
	_, dgst, _ := strings.Cut(nextRef, "@")
	restored := q.Container().From(host + "/" + repo + "@" + dgst)
	files, err := restored.Rootfs().Entries(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, paths, files)
	out, err := restored.WithExec(append([]string{"/probe.test", "-test.v", "-test.run=^TestRecovered$"}, paths...)).Stdout(ctx)
	require.NoError(t, err)
	require.Contains(t, out, "--- PASS: TestRecovered")
	for _, line := range want {
		require.Contains(t, out, line)
	}
	t.Log(out)

	// Continue from the materialized tree. Nothing in this client refers to
	// a Directory or Changeset handle from the killed producer.
	parent := restored.Rootfs()
	edit := parent.AsWorkspace().WithNewFile("continued.txt", "fresh engine\n").Directory("/")
	before := uploaded()
	thirdRef, err := restored.WithRootfs(parent.WithChanges(edit.Changes(parent))).Publish(ctx, tag)
	require.NoError(t, err)
	thirdUpload := uploaded() - before
	third, thirdImage := inspect(thirdRef)
	require.Len(t, third.Layers, 3)
	require.Equal(t, nextManifest.Layers, third.Layers[:2])
	require.Equal(t, third.Layers[2].Size+third.Config.Size, thirdUpload)
	require.Less(t, thirdUpload, int64(4<<10), "a one-line edit on this scratch image should upload less than 4 KiB of blobs")
	require.ElementsMatch(t, []string{"continued.txt"}, layerEntries(thirdImage, third.Layers[2]))
	continued, err := q.Container().From(thirdRef).File("/continued.txt").Contents(ctx)
	require.NoError(t, err)
	require.Equal(t, "fresh engine\n", continued)
	t.Logf("continued=%s delta=%s blob upload=%d", thirdRef, third.Layers[2].Digest, thirdUpload)
}

// Build with only the local stdlib. This yields a real executable and a
// real, gzipped pprof protobuf (not a synthetic file named .gz).
func buildWorkspaceOCIProbe(ctx context.Context, t *testctx.T, dir string) {
	t.Helper()
	run := func(prog string, args ...string) {
		cmd := exec.CommandContext(ctx, prog, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	run("go", "test", "-c", "-o", "probe.test", ".")
	run(filepath.Join(dir, "probe.test"), "-test.run=^TestProfile$", "-test.memprofile=heap.pprof.gz")
}

const workspaceOCIProbe = `package probe

import (
	"crypto/sha256"
	"flag"
	"os"
	"testing"
)

func TestProfile(t *testing.T) {
	if _, err := os.ReadFile("base.bin"); err != nil {
		t.Fatal(err)
	}
}

func TestRecovered(t *testing.T) {
	for _, name := range flag.Args() {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s sha256=%x mode=%04o", name, sha256.Sum256(b), st.Mode().Perm())
	}
}
`
