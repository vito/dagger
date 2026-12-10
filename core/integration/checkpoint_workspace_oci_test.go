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
	"time"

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

// Save a dirty checkout plus an independent agent change, then restore the
// checkpoint in a fresh session. Exercise the exact private Ctrl+S verb, not
// Workspace.export with a baseline supplied by the test.
func (AgentRestoreSuite) TestCheckpointWorkspaceExport(ctx context.Context, t *testctx.T) {
	checkout, git := workspaceExportCheckout(ctx, t)
	write := func(name, contents string) {
		require.NoError(t, os.WriteFile(filepath.Join(checkout, name), []byte(contents), 0644))
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(checkout, name))
		require.NoError(t, err)
		return string(b)
	}
	write("output", "original\n")
	git("add", "output")
	git("commit", "-m", "original output")
	head := git("rev-parse", "HEAD")
	write("base.txt", "pre-existing local edit\n")
	outer := connect(ctx, t)
	_, _, endpoint := startArchiveEngine(ctx, t, outer, devEngineContainer(outer).WithMountedCache("/checkpoint-store", core.NewQuery(outer).CacheVolume("checkpoint-export-"+rand.Text())).WithEnvVariable("_DAGGER_RECORDING_CHECKPOINT_DIR", "/checkpoint-store"))
	client := func() *dagger.Client { return isolatedWorkspaceClient(ctx, t, endpoint, checkout, nil) }
	c := client()
	q := core.NewQuery(c)
	base := snapshotWorkspace(ctx, t, c, q.CurrentWorkspace())
	_, err := base.Directory("/").Sync(ctx)
	require.NoError(t, err)
	tip := base.WithNewFile("output", "agent output\n")
	_, err = tip.Directory("/").Sync(ctx)
	require.NoError(t, err)
	// A CLI conversation may already have edits before its first spawn.
	seed, err := q.LLM().WithModel(emptyReplayModel).WithWorkspace(tip).ID(ctx)
	require.NoError(t, err)
	baseID, err := base.ID(ctx)
	require.NoError(t, err)
	var spawned struct{ Node struct{ Agent core.ID } }
	checkpointQuery(ctx, t, c, `query($id:ID!,$base:ID){node(id:$id){... on LLM{agent:__spawnWithWorkspaceBaseline(name:"writer",baseline:$base)}}}`, map[string]any{"id": seed, "base": baseID}, &spawned)
	handle, err := core.Ref[*core.Agent](q, spawned.Node.Agent).Handle(ctx)
	require.NoError(t, err)
	var receipt struct{ Revision string }
	save := func() {
		checkpointQuery(ctx, t, c, `{revision:__recordingCheckpointSave(name:"export")}`, nil, &receipt)
		require.NotEmpty(t, receipt.Revision)
	}
	reopen := func() {
		require.NoError(t, c.Close())
		c = client()
		var loaded struct{ Revision string }
		checkpointQuery(ctx, t, c, `{revision:__recordingCheckpointLoad(name:"export")}`, nil, &loaded)
		require.Equal(t, receipt.Revision, loaded.Revision)
	}
	export := func(path string) error {
		var res struct{ Agent struct{ Saved string } }
		err := c.Do(ctx, &dagger.Request{Query: `query($p:String!,$handle:String!){agent:__agentReference(handle:$handle){saved:__exportWorkspace(path:$p)}}`, Variables: map[string]any{"p": path, "handle": handle}}, &dagger.Response{Data: &res})
		if err == nil {
			require.NotEmpty(t, res.Agent.Saved)
		}
		return err
	}
	save()
	reopen()
	other, otherGit := workspaceExportCheckout(ctx, t)
	otherGit("checkout", "--orphan", "elsewhere")
	otherGit("commit", "-m", "unrelated root")
	otherHead, otherIndex := otherGit("rev-parse", "HEAD"), otherGit("write-tree")
	require.Error(t, export(other))
	require.Equal(t, otherHead, otherGit("rev-parse", "HEAD"))
	require.Equal(t, otherIndex, otherGit("write-tree"))
	require.Empty(t, otherGit("status", "--porcelain"))
	write("output", "conflicting user edit\n")
	git("add", "output")
	index := git("write-tree")
	require.Error(t, export(checkout))
	require.Equal(t, index, git("write-tree"))
	require.Equal(t, head, git("rev-parse", "HEAD"))
	require.Equal(t, "conflicting user edit\n", read("output"))
	git("restore", "--worktree", "--staged", "output")
	write("base.txt", "additional local edit\n")
	require.NoError(t, export(checkout))
	require.Equal(t, "agent output\n", read("output"))
	require.Equal(t, "additional local edit\n", read("base.txt"))
	write("output", "later user edit\n")
	require.NoError(t, export(checkout))
	save()
	reopen()
	require.NoError(t, export(checkout))
	require.Equal(t, "later user edit\n", read("output"), "the advanced baseline survives another restore")
	require.Equal(t, head, git("rev-parse", "HEAD"))
}

// A superproject pack does not include any of these three gitlink trees.
// Restore them in a cold, offline engine, with only the receipt store in
// common. Neither the opener's cwd nor its lockfile is an input.
func (AgentRestoreSuite) TestCheckpointWorkspaceGitlinks(ctx context.Context, t *testctx.T) {
	const head = "93ab1e4eea380f7f4a35d0c651d1abff50879daa"
	outer := connect(ctx, t)
	vol := core.NewQuery(outer).CacheVolume("checkpoint-gitlinks-" + rand.Text())
	engine := func() *core.Container {
		return devEngineContainer(outer).WithMountedCache("/checkpoint-store", vol).WithEnvVariable("_DAGGER_RECORDING_CHECKPOINT_DIR", "/checkpoint-store")
	}
	producer, tunnel, ep := startArchiveEngine(ctx, t, outer, engine())
	c := checkpointConnect(ctx, t, ep, nil)
	q := core.NewQuery(c)
	base := q.Git("https://github.com/vito/dang").Ref(head).AsWorkspace()
	want := map[string]string{}
	for _, p := range []string{"docs/schemes", "editors/zed", "editors/nvim"} {
		files, err := base.Directory(p).Entries(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, files)
		require.NotContains(t, files, ".git")
		d, err := base.Directory(p).Digest(ctx)
		require.NoError(t, err)
		want[p] = d
	}
	lock, err := base.File("dagger.lock").Contents(ctx)
	require.NoError(t, err)
	ws := base.WithNewFile("pending.txt", "saved change")
	_, err = ws.Directory("/").Sync(ctx)
	require.NoError(t, err)
	_, err = q.LLM().WithModel(emptyReplayModel).WithWorkspace(ws).Spawn(ctx, core.LLMSpawnOpts{Handle: "gitlinks", Name: "gitlinks"})
	require.NoError(t, err)
	var saved struct{ Revision string }
	checkpointQuery(ctx, t, c, `{revision:__recordingCheckpointSave(name:"gitlinks")}`, nil, &saved)
	require.NoError(t, c.Close())
	_, err = producer.Stop(ctx, core.ServiceStopOpts{Kill: true})
	require.NoError(t, err)
	_, _ = tunnel.Stop(ctx)
	_, _, ep = startArchiveEngine(ctx, t, outer, engine().WithEntrypoint([]string{"sh", "-ec", checkpointOffline, "offline"}, core.ContainerWithEntrypointOpts{KeepDefaultArgs: true}))
	for _, changedLock := range []bool{false, true} {
		dst := t.TempDir()
		if changedLock {
			require.NoError(t, os.WriteFile(filepath.Join(dst, "dagger.lock"), []byte("# unrelated opener\n"), 0644))
		}
		c = isolatedWorkspaceClient(ctx, t, ep, dst, nil)
		var loaded struct{ Revision string }
		checkpointQuery(ctx, t, c, `{revision:__recordingCheckpointLoad(name:"gitlinks")}`, nil, &loaded)
		require.Equal(t, saved, loaded)
		a := checkpointLookup(ctx, t, c, "gitlinks")
		require.Equal(t, head, checkpointHead(ctx, t, a))
		w := a.Snapshot().Workspace()
		got, err := w.File("dagger.lock").Contents(ctx)
		require.NoError(t, err)
		require.Equal(t, lock, got)
		for p, want := range want {
			got, err := w.Directory(p).Digest(ctx)
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
		delta := w.Git().Uncommitted()
		paths, err := delta.AddedPaths(ctx)
		require.NoError(t, err)
		require.Equal(t, []string{"pending.txt"}, paths)
		committed := w.WithCommit(delta, "offline child", workspaceCommitDate)
		got, err = committed.File("pending.txt").Contents(ctx)
		require.NoError(t, err)
		require.Equal(t, "saved change", got)
		for p, want := range want {
			got, err := committed.Directory(p).Digest(ctx)
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
		require.NoError(t, c.Close())
	}
}

// Recover the Workspace on an actual saved Agent. In contrast to publishing
// a container image, this must preserve both a usable GitRef and the pending
// overlay, including explicit files Git would not put in a patch.
func (AgentRestoreSuite) TestCheckpointWorkspaceOCI(ctx context.Context, t *testctx.T) {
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
	vol := q.CacheVolume("checkpoint-workspace-oci-" + rand.Text())
	engine := func(vol *core.CacheVolume) *core.Container {
		return devEngineContainer(outer).WithMountedCache("/checkpoint-store", vol).WithEnvVariable("_DAGGER_RECORDING_CHECKPOINT_DIR", "/checkpoint-store")
	}
	producer, tunnel, ep := startArchiveEngine(ctx, t, outer, engine(vol))
	c := checkpointConnect(ctx, t, ep, nil)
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
	save := func(phase string) string {
		start := time.Now()
		var r struct{ Revision string }
		checkpointQuery(ctx, t, c, `{revision:__recordingCheckpointSave(name:"workspace-oci")}`, nil, &r)
		t.Logf("%s __recordingCheckpointSave: %s", phase, time.Since(start))
		require.NotEmpty(t, r.Revision)
		return r.Revision
	}
	clean := save("CLEAN")
	edit := func(phase string, ws *core.Workspace) string {
		// Evaluate source work before freeze; serialization is not a license
		// to re-run a producer or resolve a client-owned path on the target.
		_, err := ws.Directory("/").Sync(ctx)
		require.NoError(t, err)
		_, err = a.Reseed(ctx, seed.WithWorkspace(ws))
		require.NoError(t, err)
		return save(phase)
	}
	// A common HEAD does not authorize including a sibling's pending bytes
	// anywhere in the next receipt, even if a later layer removes them.
	sibling := edit("SIBLING", base.WithNewFile("sibling-only", "not in the output workspace"))
	outputs := base.WithoutFile("obsolete").
		WithFile("probe.test", src.Host().File(filepath.Join(checkout, "probe.test"))).
		WithFile("heap.pprof.gz", src.Host().File(filepath.Join(checkout, "heap.pprof.gz")))
	dirty := edit("DIRTY", outputs)
	small := edit("SMALL", outputs.WithNewFile("base.txt", "edited\n"))
	repeat := save("REPEAT")
	_, err = producer.Stop(ctx, core.ServiceStopOpts{Kill: true})
	require.NoError(t, err)
	_, _ = tunnel.Stop(ctx)
	_ = c.Close()
	require.NoError(t, os.RemoveAll(checkout))

	exe, err := os.Executable()
	require.NoError(t, err)
	expectedFiles, err := json.Marshal(want)
	require.NoError(t, err)
	dest := q.CacheVolume("checkpoint-workspace-target-" + rand.Text())
	warm := q.CacheVolume("checkpoint-workspace-warm-" + rand.Text())
	out, err := q.Container().From(wolfiImage).WithFile("/probe", q.Host().File(exe)).
		WithMountedCache("/checkpoint-store", vol).WithMountedCache("/warm", warm).WithMountedCache("/dest", dest).
		WithEnvVariable("CHECKPOINT_OCI_FILES", string(expectedFiles)).
		WithEnvVariable("CHECKPOINT_OCI_CLEAN", clean).WithEnvVariable("CHECKPOINT_OCI_SIBLING", sibling).
		WithEnvVariable("CHECKPOINT_OCI_DIRTY", dirty).WithEnvVariable("CHECKPOINT_OCI_SMALL", small).WithEnvVariable("CHECKPOINT_OCI_REPEAT", repeat).
		WithExec([]string{"/probe", "-test.v", "-test.run=^TestCheckpointWorkspaceOCIWire$"}).Stdout(ctx)
	require.NoError(t, err)
	t.Log(out)

	offline := func(vol *core.CacheVolume) *core.Container {
		return engine(vol).WithEntrypoint([]string{"sh", "-ec", checkpointOffline, "offline"}, core.ContainerWithEntrypointOpts{KeepDefaultArgs: true})
	}
	// Keep intentionally broken receipts on the warm replica, not on the
	// fresh target used below to prove the latest receipt is self-contained.
	bad, bt, ep := startArchiveEngine(ctx, t, outer, offline(warm))
	target := checkpointConnect(ctx, t, ep, nil)
	for _, name := range []string{"missing-manifest", "missing-config", "missing-base", "missing-binary", "missing-delta"} {
		err = target.Do(ctx, &dagger.Request{Query: `query($name:String!){__recordingCheckpointLoad(name:$name)}`, Variables: map[string]any{"name": name}}, &dagger.Response{})
		require.ErrorContains(t, err, "corrupt checkpoint", name)
	}
	err = target.Do(ctx, &dagger.Request{Query: `{__agentReference(handle:"probe"){id}}`}, &dagger.Response{})
	require.ErrorContains(t, err, "has no runtime entry in this session")
	// Failed preflights must not prevent retrying a complete receipt in
	// this same session. This warm load is not the cold restore below.
	load := func(client *dagger.Client) *core.Agent {
		var loaded struct{ Revision string }
		checkpointQuery(ctx, t, client, `{revision:__recordingCheckpointLoad(name:"workspace-oci")}`, nil, &loaded)
		require.Equal(t, repeat, loaded.Revision)
		return checkpointLookup(ctx, t, client, "probe")
	}
	require.Equal(t, head, checkpointHead(ctx, t, load(target)))
	_, err = bad.Stop(ctx, core.ServiceStopOpts{Kill: true})
	require.NoError(t, err)
	_, _ = bt.Stop(ctx)
	_ = target.Close()
	_, _, ep = startArchiveEngine(ctx, t, outer, offline(dest))
	target = checkpointConnect(ctx, t, ep, nil)
	a = load(target)
	ws := a.Snapshot().Workspace()
	require.Equal(t, head, checkpointHead(ctx, t, a))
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

// This process sees the checkpoint volume but no engine state or checkout. Read
// the actual CAS bytes independently of thaw: a successful round trip via a
// parallel legacy changeset or a recipe is not evidence for the image codec.
func TestCheckpointWorkspaceOCIWire(t *testing.T) {
	if os.Getenv("CHECKPOINT_OCI_CLEAN") == "" {
		t.Skip("checkpoint volume sidecar only")
	}
	ctx := t.Context()
	const warmDir = "/warm/checkpoints"
	store, err := enginecore.OpenCheckpointStore(warmDir)
	require.NoError(t, err)
	opaque, err := agentcheckpoint.Open(warmDir)
	require.NoError(t, err)
	var expectedFiles []string
	require.NoError(t, json.Unmarshal([]byte(os.Getenv("CHECKPOINT_OCI_FILES")), &expectedFiles))
	encoding := map[string]compression.Compression{
		oci.MediaTypeImageLayer: compression.None, oci.MediaTypeImageLayerGzip: compression.Gzip, oci.MediaTypeImageLayerZstd: compression.Zstd,
	}
	copied := map[digest.Digest]bool{}
	var previous digest.Digest
	var base, smallImage oci.Descriptor
	var siblingLayer digest.Digest
	var dirtyLayers []oci.Descriptor
	for _, phase := range []string{"CLEAN", "SIBLING", "DIRTY", "SMALL", "REPEAT"} {
		id, err := digest.Parse(os.Getenv("CHECKPOINT_OCI_" + phase))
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
		// Measure actual PutBlob payload on a replica which skips known
		// digests, not HTTP traffic or local save I/O. Log receipt bytes
		// separately from the blob bodies.
		newBodies := map[digest.Digest]int64{}
		var transferred int64
		for _, d := range rev.Required {
			if !copied[d] {
				b := read(d)
				body := &countedBlob{Reader: bytes.NewReader(b)}
				got, err := store.PutBlob(ctx, body)
				require.NoError(t, err)
				require.Equal(t, d, got)
				newBodies[d] = body.n
				transferred += body.n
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
		// The clean baseline remains a separate Workspace when the tip is
		// dirty. Inspect the image of the tip, not its export boundary.
		var images []oci.Descriptor
		for _, v := range graph.Values {
			require.Nil(t, v.Record.Call)
			e := v.Record.Envelope
			if e.TypeName == "FrozenWorkspace" {
				var ws struct {
					State struct {
						Overlay            bool
						Image              oci.Descriptor
						Git                struct{ Row uint64 }
						Changes, Directory json.RawMessage
					}
				}
				require.NoError(t, json.Unmarshal(e.ObjectJSON, &ws))
				require.NotZero(t, ws.State.Git.Row)
				require.Empty(t, ws.State.Directory)
				require.Empty(t, ws.State.Changes)
				if phase == "CLEAN" || ws.State.Overlay {
					images = append(images, ws.State.Image)
				}
			}
		}
		require.Len(t, images, 1)
		readDesc := func(d oci.Descriptor) []byte {
			t.Helper()
			b := read(d.Digest)
			require.Equal(t, int64(len(b)), d.Size)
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
		switch phase {
		case "SIBLING":
			require.Len(t, manifest.Layers, 2)
			siblingLayer = manifest.Layers[1].Digest
		case "DIRTY":
			require.Len(t, manifest.Layers, 2, "unrelated dirty sibling must not become a parent")
			require.NotContains(t, rev.Required, siblingLayer)
			dirtyLayers = manifest.Layers
		case "SMALL":
			require.Len(t, manifest.Layers, len(dirtyLayers)+1)
			require.Equal(t, dirtyLayers, manifest.Layers[:len(dirtyLayers)], "reuse the entire prior chain")
			for _, layer := range dirtyLayers {
				require.NotContains(t, newBodies, layer.Digest, "retained layer retransmitted")
			}
			smallImage = img
		case "REPEAT":
			require.Equal(t, smallImage, img, "saving unchanged workspace must not append an empty layer")
		}
		var changes []string
		var layerBytes int64
		for i, layer := range manifest.Layers {
			layerBytes += newBodies[layer.Digest]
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
				if phase == "SMALL" && i == len(dirtyLayers) {
					require.Equal(t, []string{"base.txt"}, entries, "only the tracked edit belongs in the new delta")
				}
			}
		}
		t.Logf("%s manifest=%s layers=%d CAS body bytes copied=%d (workspace layer bytes=%d; other CAS bytes=%d); receipt bytes=%d", phase, img.Digest, len(manifest.Layers), transferred, layerBytes, transferred-layerBytes, len(body))
		outputs := []string{".wh.obsolete", "probe.test", "heap.pprof.gz"}
		switch phase {
		case "SIBLING":
			require.Equal(t, []string{"sibling-only"}, changes)
		case "DIRTY":
			require.ElementsMatch(t, outputs, changes)
		case "SMALL", "REPEAT":
			require.ElementsMatch(t, append(outputs, "base.txt"), changes)
			require.Less(t, transferred, int64(256<<10), "one line should not retransmit the executable, even outside the OCI image")
		}
		if phase == "SMALL" {
			require.Positive(t, layerBytes)
			require.Less(t, layerBytes, int64(64<<10), "the incremental tar must be tiny")
		}
		if phase == "REPEAT" {
			require.Zero(t, layerBytes)
			importWorkspaceReceipt(ctx, t, id, body, rev)
			// All bytes exist in the volume. A typed publisher must reject an
			// incomplete pin set; a foreign opaque receipt must not load either.
			for kind, d := range map[string]oci.Descriptor{"manifest": img, "config": manifest.Config, "base": base, "binary": dirtyLayers[1], "delta": manifest.Layers[len(manifest.Layers)-1]} {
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

// Transfer one verified receipt, not the warm replica. No parent revisions,
// older manifests, snapshots or source paths can help the destination thaw.
func importWorkspaceReceipt(ctx context.Context, t *testing.T, id digest.Digest, body []byte, rev syncRevision) {
	t.Helper()
	src, err := enginecore.OpenCheckpointStore(syncDir)
	require.NoError(t, err)
	head, _, pins, err := src.LoadScoped(ctx, "workspace-oci")
	require.NoError(t, err)
	require.Equal(t, id, head)
	const destDir = "/dest/checkpoints"
	require.NoDirExists(t, destDir)
	dst, err := enginecore.OpenCheckpointStore(destDir)
	require.NoError(t, err)
	for _, d := range rev.Required {
		r, err := pins.OpenBlob(ctx, d)
		require.NoError(t, err)
		got, err := dst.PutBlob(ctx, r)
		require.NoError(t, r.Close())
		require.NoError(t, err)
		require.Equal(t, d, got)
	}
	got, err := dst.ImportRevision(ctx, "workspace-oci", id, body)
	require.NoError(t, err)
	require.Equal(t, id, got)
	receipts, err := os.ReadDir(filepath.Join(destDir, "revisions"))
	require.NoError(t, err)
	require.Len(t, receipts, 1)
	require.Equal(t, id.Encoded(), receipts[0].Name())
}
