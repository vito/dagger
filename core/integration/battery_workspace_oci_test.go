package core

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"

	"dagger.io/dagger"
	"dagger.io/dagger/core"
	enginecore "github.com/dagger/dagger/core"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	"github.com/dagger/testctx"
	"github.com/google/pprof/profile"
	"github.com/moby/go-archive/compression"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
)

// Recover the Workspace on an actual saved Agent. In contrast to publishing
// a container image, this must preserve both a usable GitRef and the pending
// overlay, including explicit files Git would not put in a patch.
func (AgentRestoreSuite) TestBatteryWorkspaceOCI(ctx context.Context, t *testctx.T) {
	checkout, git := workspaceExportCheckout(ctx, t)
	write := func(name, s string) {
		require.NoError(t, os.WriteFile(filepath.Join(checkout, name), []byte(s), 0644))
	}
	write(".gitignore", "probe.test\n")
	write("go.mod", "module example.test/probe\n\ngo 1.22\n")
	write("probe_test.go", workspaceOCIProbe)
	write("obsolete", "only in HEAD\n")
	large := make([]byte, 1<<20)
	_, err := rand.Read(large)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(checkout, "base.bin"), large, 0644))
	git("add", ".")
	git("commit", "-m", "probe fixture")
	head := git("rev-parse", "HEAD")
	buildWorkspaceOCIProbe(ctx, t, checkout)
	status := git("status", "--ignored", "--porcelain")
	require.Contains(t, status, "!! probe.test")
	require.Contains(t, status, "?? heap.pprof.gz")
	var want []string
	for _, name := range []string{"probe.test", "heap.pprof.gz"} {
		b, err := os.ReadFile(filepath.Join(checkout, name))
		require.NoError(t, err)
		if name == "heap.pprof.gz" {
			require.True(t, bytes.HasPrefix(b, []byte{0x1f, 0x8b}))
			p, err := profile.ParseData(b)
			require.NoError(t, err)
			require.NotEmpty(t, p.Sample)
		}
		st, err := os.Stat(filepath.Join(checkout, name))
		require.NoError(t, err)
		want = append(want, fmt.Sprintf("%s sha256=%x mode=%04o", name, sha256.Sum256(b), st.Mode().Perm()))
	}

	outer := connect(ctx, t)
	q := core.NewQuery(outer)
	vol := q.CacheVolume("battery-workspace-oci-" + rand.Text())
	engine := func(vol *core.CacheVolume) *core.Container {
		return devEngineContainer(outer).WithMountedCache("/battery", vol).WithEnvVariable("_DAGGER_BATTERY_DIR", "/battery")
	}
	producer, tunnel, ep := startArchiveEngine(ctx, t, outer, engine(vol))
	c := batteryConnect(ctx, t, ep, nil)
	src := core.NewQuery(c)
	base := src.Directory().WithDirectory(".git", src.Host().Directory(filepath.Join(checkout, ".git"))).AsGit().Head().AsWorkspace()
	// Git tracks the executable bit, not the host's permission mask. Compare
	// against the actual materialized Workspace, not the pre-import checkout.
	st, err := base.Directory("/").File("base.bin").Stat(ctx)
	require.NoError(t, err)
	perm, err := st.Permissions(ctx)
	require.NoError(t, err)
	want = append(want, fmt.Sprintf("base.bin sha256=%x mode=%04o", sha256.Sum256(large), perm))
	seed := src.LLM().WithModel(emptyReplayModel)
	a, err := seed.WithWorkspace(base).Spawn(ctx, core.LLMSpawnOpts{Handle: "probe", Name: "probe"})
	require.NoError(t, err)
	save := func() string {
		var r struct{ Revision string }
		batteryQuery(ctx, t, c, `{revision:__batterySave(name:"workspace-oci")}`, nil, &r)
		require.NotEmpty(t, r.Revision)
		return r.Revision
	}
	clean := save()
	edit := func(ws *core.Workspace) string {
		// Evaluate source work before freeze; serialization is not a license
		// to re-run a producer or resolve a client-owned path on the target.
		_, err := ws.Directory("/").Sync(ctx)
		require.NoError(t, err)
		_, err = a.Reseed(ctx, seed.WithWorkspace(ws))
		require.NoError(t, err)
		return save()
	}
	outputs := base.WithoutFile("obsolete").
		WithFile("probe.test", src.Host().File(filepath.Join(checkout, "probe.test"))).
		WithFile("heap.pprof.gz", src.Host().File(filepath.Join(checkout, "heap.pprof.gz")))
	dirty := edit(outputs)
	small := edit(outputs.WithNewFile("base.txt", "edited\n"))
	_, err = producer.Stop(ctx, core.ServiceStopOpts{Kill: true})
	require.NoError(t, err)
	_, _ = tunnel.Stop(ctx)
	_ = c.Close()
	require.NoError(t, os.RemoveAll(checkout))

	exe, err := os.Executable()
	require.NoError(t, err)
	expectedFiles, err := json.Marshal(want)
	require.NoError(t, err)
	dest := q.CacheVolume("battery-workspace-target-" + rand.Text())
	out, err := q.Container().From(wolfiImage).WithFile("/probe", q.Host().File(exe)).WithMountedCache("/battery", vol).WithMountedCache("/dest", dest).
		WithEnvVariable("BATTERY_OCI_FILES", string(expectedFiles)).
		WithEnvVariable("BATTERY_OCI_CLEAN", clean).WithEnvVariable("BATTERY_OCI_SMALL", small).WithEnvVariable("BATTERY_OCI_DIRTY", dirty).
		WithExec([]string{"/probe", "-test.v", "-test.run=^TestBatteryWorkspaceOCIWire$"}).Stdout(ctx)
	require.NoError(t, err)
	t.Log(out)

	_, _, ep = startArchiveEngine(ctx, t, outer, engine(dest).WithEntrypoint([]string{"sh", "-ec", batteryOffline, "offline"}, core.ContainerWithEntrypointOpts{KeepDefaultArgs: true}))
	target := batteryConnect(ctx, t, ep, nil)
	for _, name := range []string{"missing-manifest", "missing-config", "missing-base", "missing-delta"} {
		err = target.Do(ctx, &dagger.Request{Query: `query($name:String!){__batteryLoad(name:$name)}`, Variables: map[string]any{"name": name}}, &dagger.Response{})
		require.ErrorContains(t, err, "corrupt checkpoint", name)
	}
	err = target.Do(ctx, &dagger.Request{Query: `{__agentReference(handle:"probe"){id}}`}, &dagger.Response{})
	require.ErrorContains(t, err, "has no runtime entry in this session")
	var loaded struct{ Revision string }
	batteryQuery(ctx, t, target, `{revision:__batteryLoad(name:"workspace-oci")}`, nil, &loaded)
	require.Equal(t, small, loaded.Revision)
	a = batteryLookup(ctx, t, target, "probe")
	ws := a.Snapshot().Workspace()
	require.Equal(t, head, batteryHead(ctx, t, a))
	changes := ws.Git().Uncommitted()
	added, err := changes.AddedPaths(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"heap.pprof.gz"}, added, "ignored executable is usable but not a Git addition")
	modified, err := changes.ModifiedPaths(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"base.txt"}, modified)
	removed, err := changes.RemovedPaths(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"obsolete"}, removed)
	old, err := ws.Git().Head().Tree().File("obsolete").Contents(ctx)
	require.NoError(t, err)
	require.Equal(t, "only in HEAD\n", old)
	files, err := ws.Directory("/").Entries(ctx)
	require.NoError(t, err)
	require.NotContains(t, files, "obsolete")
	s, err := ws.File("base.txt").Contents(ctx)
	require.NoError(t, err)
	require.Equal(t, "edited\n", s)
	out, err = core.NewQuery(target).Container().WithRootfs(ws.Directory("/")).WithExec([]string{"/probe.test", "-test.v", "-test.run=^TestRecovered$", "base.bin", "probe.test", "heap.pprof.gz"}).Stdout(ctx)
	require.NoError(t, err)
	require.Contains(t, out, "--- PASS: TestRecovered")
	for _, line := range want {
		require.Contains(t, out, line)
	}
}

// This process sees the battery volume but no engine state or checkout. Read
// the actual CAS bytes independently of thaw: a successful round trip via a
// parallel legacy changeset or a recipe is not evidence for the image codec.
func TestBatteryWorkspaceOCIWire(t *testing.T) {
	if os.Getenv("BATTERY_OCI_CLEAN") == "" {
		t.Skip("battery volume sidecar only")
	}
	ctx := t.Context()
	const destDir = "/dest/checkpoints"
	store, err := enginecore.OpenBatteryStore(destDir)
	require.NoError(t, err)
	opaque, err := agentcheckpoint.Open(destDir)
	require.NoError(t, err)
	var expectedFiles []string
	require.NoError(t, json.Unmarshal([]byte(os.Getenv("BATTERY_OCI_FILES")), &expectedFiles))
	encoding := map[string]compression.Compression{
		oci.MediaTypeImageLayer: compression.None, oci.MediaTypeImageLayerGzip: compression.Gzip, oci.MediaTypeImageLayerZstd: compression.Zstd,
	}
	seen := map[digest.Digest]bool{}
	copied := map[digest.Digest]bool{}
	var previous digest.Digest
	var base oci.Descriptor
	var binaryLayer digest.Digest
	for _, phase := range []string{"CLEAN", "DIRTY", "SMALL"} {
		id, err := digest.Parse(os.Getenv("BATTERY_OCI_" + phase))
		require.NoError(t, err)
		body, err := os.ReadFile(filepath.Join(syncDir, "revisions", id.Encoded()))
		require.NoError(t, err)
		require.Equal(t, id, digest.FromBytes(body))
		var rev syncRevision
		require.NoError(t, json.Unmarshal(body, &rev))
		require.Equal(t, previous, rev.Previous)
		read := func(d digest.Digest) []byte {
			t.Helper()
			require.Contains(t, rev.Required, d)
			require.NoError(t, d.Validate())
			b, err := os.ReadFile(filepath.Join(syncDir, "blobs", d.Encoded()))
			require.NoError(t, err)
			require.Equal(t, d, digest.FromBytes(b))
			return b
		}
		// Only the revision-scoped closure is copied to the destination volume,
		// not engine state or other files from the producer's battery directory.
		var transferred int64
		for _, d := range rev.Required {
			if !copied[d] {
				b := read(d)
				got, err := store.PutBlob(ctx, bytes.NewReader(b))
				require.NoError(t, err)
				require.Equal(t, d, got)
				transferred += int64(len(b))
				copied[d] = true
			}
		}
		got, err := store.Commit(ctx, "workspace-oci", previous, rev.Manifest, rev.Required)
		require.NoError(t, err)
		require.Equal(t, id, got)
		previous = id
		var root struct{ Graph digest.Digest }
		require.NoError(t, json.Unmarshal(rev.Manifest, &root))
		var graph dagql.ValueBundle
		require.NoError(t, json.Unmarshal(read(root.Graph), &graph))
		require.Empty(t, graph.Calls)
		var images []oci.Descriptor
		for _, v := range graph.Values {
			require.Nil(t, v.Record.Call)
			e := v.Record.Envelope
			if e.TypeName == "FrozenWorkspace" {
				var ws struct {
					State struct {
						Image              oci.Descriptor
						Git                struct{ Row uint64 }
						Changes, Directory json.RawMessage
					}
				}
				require.NoError(t, json.Unmarshal(e.ObjectJSON, &ws))
				require.NotZero(t, ws.State.Git.Row)
				require.Empty(t, ws.State.Directory)
				require.Empty(t, ws.State.Changes)
				images = append(images, ws.State.Image)
			}
		}
		require.Len(t, images, 1)
		var newOCIBytes int64
		readDesc := func(d oci.Descriptor) []byte {
			t.Helper()
			b := read(d.Digest)
			require.Equal(t, int64(len(b)), d.Size)
			if !seen[d.Digest] {
				newOCIBytes += d.Size
				seen[d.Digest] = true
			}
			return b
		}
		img := images[0]
		require.Equal(t, oci.MediaTypeImageManifest, img.MediaType)
		var manifest oci.Manifest
		require.NoError(t, json.Unmarshal(readDesc(img), &manifest))
		require.Equal(t, img.MediaType, manifest.MediaType)
		require.Equal(t, 2, manifest.SchemaVersion)
		require.Equal(t, oci.MediaTypeImageConfig, manifest.Config.MediaType)
		var config oci.Image
		require.NoError(t, json.Unmarshal(readDesc(manifest.Config), &config))
		require.Equal(t, "layers", config.RootFS.Type)
		require.Len(t, config.RootFS.DiffIDs, len(manifest.Layers))
		if phase == "CLEAN" {
			require.Len(t, manifest.Layers, 1)
			base = manifest.Layers[0]
		} else {
			require.GreaterOrEqual(t, len(manifest.Layers), 2)
			require.Equal(t, base, manifest.Layers[0], "large base must remain a shared prefix")
		}
		var changes []string
		for i, layer := range manifest.Layers {
			b := readDesc(layer)
			require.Contains(t, encoding, layer.MediaType)
			require.Equal(t, encoding[layer.MediaType], compression.Detect(b), "tar encoding must match the descriptor")
			r, err := compression.DecompressStream(bytes.NewReader(b))
			require.NoError(t, err)
			raw, err := io.ReadAll(r)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			require.Equal(t, config.RootFS.DiffIDs[i], digest.FromBytes(raw))
			var entries []string
			tr := tar.NewReader(bytes.NewReader(raw))
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				require.NoError(t, err)
				name := path.Clean(h.Name)
				if name != "." {
					entries = append(entries, name)
				}
				switch name {
				case "base.bin", "probe.test", "heap.pprof.gz":
					require.Equal(t, byte(tar.TypeReg), h.Typeflag)
					hash := sha256.New()
					_, err := io.Copy(hash, tr)
					require.NoError(t, err)
					require.Contains(t, expectedFiles, fmt.Sprintf("%s sha256=%x mode=%04o", name, hash.Sum(nil), h.FileInfo().Mode().Perm()))
				}
			}
			if i == 0 {
				require.ElementsMatch(t, []string{"base.txt", ".gitignore", "go.mod", "probe_test.go", "base.bin", "obsolete"}, entries)
			} else {
				changes = append(changes, entries...)
				if phase == "DIRTY" && slices.Contains(entries, "probe.test") {
					binaryLayer = layer.Digest
				}
			}
		}
		if phase != "CLEAN" {
			want := []string{".wh.obsolete", "probe.test", "heap.pprof.gz"}
			if phase == "SMALL" {
				want = append(want, "base.txt")
			}
			require.ElementsMatch(t, want, changes)
		}
		t.Logf("%s manifest=%s layers=%d CAS body bytes copied=%d (OCI bytes=%d)", phase, img.Digest, len(manifest.Layers), transferred, newOCIBytes)
		if phase == "SMALL" {
			require.NotEmpty(t, binaryLayer)
			t.Logf("one-line follow-up retained previous executable layer: %t", slices.ContainsFunc(manifest.Layers, func(d oci.Descriptor) bool { return d.Digest == binaryLayer }))
			// All bytes exist in the volume. A typed publisher must reject an
			// incomplete pin set; a foreign opaque receipt must not load either.
			for kind, d := range map[string]oci.Descriptor{"manifest": img, "config": manifest.Config, "base": base, "delta": manifest.Layers[len(manifest.Layers)-1]} {
				pins := slices.DeleteFunc(slices.Clone(rev.Required), func(p digest.Digest) bool { return p == d.Digest })
				got, err := store.Commit(ctx, "workspace-oci", id, rev.Manifest, pins)
				require.Error(t, err, kind)
				require.Empty(t, got)
				_, err = opaque.Commit(ctx, "missing-"+kind, "", rev.Manifest, pins)
				require.NoError(t, err)
			}
			head, _, err := store.Load(ctx, "workspace-oci")
			require.NoError(t, err)
			require.Equal(t, id, head)
		}
	}
}
