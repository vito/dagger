package core

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	mrand "math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"dagger.io/dagger/core"
	"github.com/dagger/dagger/dagql"
	"github.com/dagger/dagger/engine/agentcheckpoint"
	bkconfig "github.com/dagger/dagger/internal/buildkit/cmd/buildkitd/config"
	"github.com/dagger/testctx"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

// engine-dev testProfile --test-verbose --pkg ./core/integration --run TestAgentRestore/TestCheckpointRepeatedSave.
// Every arm gets its own engine, state volume and checkpoint. No model requests,
// upstream Git refs, existing engine state or remote checkpoint endpoint.
func (AgentRestoreSuite) TestCheckpointRepeatedSave(ctx context.Context, t *testctx.T) {
	if os.Getenv(benchEnv) == "" {
		t.Skip("opt-in engine benchmark: set " + benchEnv)
	}
	const n = 100
	root := t.TempDir()
	rng := mrand.NewChaCha8([32]byte{1}) // reproducible, deliberately incompressible Git blobs
	data := make([]byte, 32<<10)
	for i := range 1024 {
		_, err := io.ReadFull(rng, data)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(root, fmt.Sprintf("data%04d.bin", i)), data, 0644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "marker"), []byte("edit 000\n"), 0644))
	git := func(args ...string) string {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_AUTHOR_DATE=2020-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2020-01-01T00:00:00Z"}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		return strings.TrimSpace(string(out))
	}
	git("init", "--template=", "--object-format=sha1", "-b", "main")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "fixture")
	head := git("rev-parse", "HEAD")
	// Pin the actual commit (including exact blob contents), not just the
	// generator: a global ignore, attribute filter or Git hook must not
	// silently turn this into a benchmark of a nine-byte repository.
	require.Equal(t, "39a2be602b0f3e22a9f3ee5303419f5625610504", head)
	t.Logf("BENCH git=%s files=1025 tracked_bytes=%d payload=ChaCha8/seed=01", head, 1024*len(data)+9)
	outer := connect(ctx, t)
	q := core.NewQuery(outer)
	for _, saves := range []bool{false, true} {
		vol := q.CacheVolume("checkpoint-bench-" + rand.Text())
		stateKey := "checkpoint-engine-" + rand.Text()
		engine := func(key string) *core.Container {
			return devEngineContainerWithStateKey(outer, key, engineWithBkConfig(ctx, t, func(_ context.Context, _ *testctx.T, cfg bkconfig.Config) bkconfig.Config {
				cfg.GRPC.DebugAddress = "0.0.0.0:6060"
				return cfg
			})).WithMountedCache("/checkpoint-store", vol).WithEnvVariable("_DAGGER_RECORDING_CHECKPOINT_DIR", "/checkpoint-store")
		}
		// Sample /proc from the engine's own PID namespace on request. FIFOs
		// keep the observer asleep during saves; the meter is not checkpoint data.
		meter := q.CacheVolume("checkpoint-meter-" + rand.Text())
		const withMeter = `set -eu
mkfifo /meter/request /meter/result
(while read -r sample </meter/request; do
  (for proc in /proc/[0-9]*; do
    if [ "$(cat "$proc/comm" 2>/dev/null)" = dagger-engine ]; then cat "$proc/io"; break; fi
  done) >/meter/result
done) &
exec /usr/local/bin/dagger-entrypoint.sh "$@"`
		source := engine(stateKey).WithMountedCache("/meter", meter).WithEntrypoint([]string{"sh", "-ec", withMeter, "meter"}, core.ContainerWithEntrypointOpts{KeepDefaultArgs: true})
		svc, tunnel, ep := startArchiveEngine(ctx, t, outer, source)
		c := checkpointConnect(ctx, t, ep, nil)
		src := core.NewQuery(c)
		repo := src.Directory().WithDirectory(".git", src.Host().Directory(filepath.Join(root, ".git")))
		ws := repo.AsGit().Head().AsWorkspace()
		require.Equal(t, head, mustBenchHead(ctx, t, ws))
		file := ws.File("marker")
		_, err := file.Contents(ctx)
		require.NoError(t, err)
		seed := src.LLM().WithModel(emptyReplayModel).WithWorkspace(ws).WithTools(file)
		tools, err := seed.Tools(ctx)
		require.NoError(t, err)
		tool := checkpointTool(t, tools, "file", "contents")
		model := agentContentRecordingModel(ctx, t, c, checkpointTurn(t, seed, "inspect", checkpointCall{tool, map[string]any{}}))
		seed = seed.WithModel(model)
		a, err := seed.Spawn(ctx, core.LLMSpawnOpts{Handle: "bench", Name: "bench"})
		require.NoError(t, err)
		// Agent-owned builtins describe `me`; the unowned seed does not.
		tools, err = a.Snapshot().Tools(ctx)
		require.NoError(t, err)
		t.Logf("BENCH saves=%t bound=File stateful=%s tools=%d toolset_bytes=%d tools_sha256=%x", saves, tool, strings.Count("\n"+tools, "\n## "), len(tools), sha256.Sum256([]byte(tools)))
		exe, err := os.Executable()
		require.NoError(t, err)
		probe := q.Container().From(wolfiImage).WithFile("/probe", q.Host().File(exe)).WithServiceBinding("source", svc).WithMountedCache("/checkpoint-store", vol).WithMountedCache("/state", q.CacheVolume(stateKey)).WithMountedCache("/meter", meter)
		sample := func(label string, transfer bool) {
			out, err := probe.WithEnvVariable("CHECKPOINT_COST_SAMPLE", label).WithEnvVariable("CHECKPOINT_COST_TRANSFER", strconv.FormatBool(transfer)).WithEnvVariable("CHECKPOINT_COST_NONCE", rand.Text()).WithExec([]string{"/probe", "-test.v", "-test.run=^TestCheckpointCostSample$"}).Stdout(ctx)
			require.NoError(t, err)
			t.Logf("BENCH saves=%t %s", saves, out)
		}
		var rev string
		save := func() {
			if saves {
				var r struct{ Revision string }
				checkpointQuery(ctx, t, c, `{revision:__recordingCheckpointSave(name:"cost")}`, nil, &r)
				require.NotEmpty(t, r.Revision)
				require.NotEqual(t, rev, r.Revision)
				rev = r.Revision
			}
		}
		sample("start", false)
		start := time.Now()
		save()
		t.Logf("BENCH saves=%t phase=base pause=%s", saves, time.Since(start))
		sample("base", false)
		for _, edit := range []bool{false, true} {
			var durations, turns []time.Duration
			for i := 1; i <= n; i++ {
				start := time.Now()
				if edit {
					// Compare independent replacements of the same file at a fixed base and
					// history length: cache/heap growth from piling up turns is a different cost.
					marker := fmt.Sprintf("edit %03d\n", i)
					edited := ws.WithNewFile("marker", marker)
					f := edited.File("marker")
					got, err := f.Contents(ctx)
					require.NoError(t, err)
					require.Equal(t, marker, got)
					_, err = edited.Git().Uncommitted().AsPatch().Contents(ctx)
					require.NoError(t, err)
					_, err = a.Reseed(ctx, src.LLM().WithModel(model).WithWorkspace(edited).WithTools(f))
					require.NoError(t, err)
				}
				turns = append(turns, time.Since(start))
				start = time.Now()
				save()
				durations = append(durations, time.Since(start))
				if i == n/2 {
					sample(fmt.Sprintf("edit=%t,i=%d", edit, i), false)
				}
			}
			summarize := func(name string, ds []time.Duration) {
				slices.Sort(ds)
				t.Logf("BENCH saves=%t edit=%t metric=%s n=%d p50=%s p95=%s max=%s", saves, edit, name, len(ds), ds[(n-1)/2], ds[(95*n+99)/100-1], ds[n-1])
			}
			summarize("save_pause", durations)
			summarize("edit_and_materialize", turns)
			sample(fmt.Sprintf("edit=%t,i=%d", edit, n), edit && saves)
		}
		// The writer stays live on its own disposable engine. Measure before
		// any restore adds reader-owned cache entries to the disk sample.
		sample("before-live-prune", false)
		require.NoError(t, src.Engine().LocalCache().Prune(ctx))
		sample("after-live-prune", false)
		if saves {
			// Same live writer and store, but freshly pruned engine cache;
			// not a warm-load latency comparison with the unpruned baseline.
			start := time.Now()
			warm := checkpointConnect(ctx, t, ep, nil)
			connected := time.Now()
			var loaded struct{ Revision string }
			checkpointQuery(ctx, t, warm, `{revision:__recordingCheckpointLoad(name:"cost")}`, nil, &loaded)
			require.Equal(t, rev, loaded.Revision)
			ready := time.Now()
			a := checkpointLookup(ctx, t, warm, "bench")
			_, err := a.Resume(ctx)
			require.NoError(t, err)
			checkpointSend(ctx, t, a, "inspect")
			done := time.Now()
			got, err := a.Snapshot().Transcript(ctx)
			require.NoError(t, err)
			require.Contains(t, got, "edit 100")
			t.Logf("BENCH warm_engine connect=%s load=%s loaded_to_stateful_reply=%s connect_to_stateful_reply=%s", connected.Sub(start), ready.Sub(connected), done.Sub(ready), done.Sub(start))
			_ = warm.Close()
		}
		_, err = svc.Stop(ctx, core.ServiceStopOpts{Kill: true})
		require.NoError(t, err)
		_, _ = tunnel.Stop(ctx)
		_ = c.Close()
		if !saves {
			continue
		}
		// Brand-new engine state. This is NOT a storage-cold test: the
		// transfer probe has just read the CAS and page cache isn't dropped.
		cold := time.Now()
		_, _, ep = startArchiveEngine(ctx, t, outer, engine("checkpoint-dest-"+rand.Text()).WithEntrypoint([]string{"sh", "-ec", checkpointOffline, "offline"}, core.ContainerWithEntrypointOpts{KeepDefaultArgs: true}))
		sink := newAgentTraceSink(t) // End-of-tool timestamp, never read during restore.
		target := checkpointConnect(ctx, t, ep, sink)
		loadStart := time.Now()
		var r struct{ Revision string }
		checkpointQuery(ctx, t, target, `{revision:__recordingCheckpointLoad(name:"cost")}`, nil, &r)
		require.Equal(t, rev, r.Revision)
		loaded := time.Now()
		a = checkpointLookup(ctx, t, target, "bench")
		_, err = a.Resume(ctx)
		require.NoError(t, err)
		checkpointSend(ctx, t, a, "inspect")
		done := time.Now()
		got, err := a.Snapshot().Transcript(ctx)
		require.NoError(t, err)
		require.Contains(t, got, "edit 100")
		restored, err := a.Snapshot().Tools(ctx)
		require.NoError(t, err)
		require.Equal(t, tools, restored)
		require.Equal(t, head, checkpointHead(ctx, t, a))
		marker, err := a.Snapshot().Workspace().File("marker").Contents(ctx)
		require.NoError(t, err)
		require.Equal(t, "edit 100\n", marker)
		t.Logf("BENCH fresh_engine boot_connect=%s load=%s loaded_to_stateful_reply=%s boot_to_stateful_reply=%s", loadStart.Sub(cold), loaded.Sub(loadStart), done.Sub(loaded), done.Sub(cold))
		var toolStart, toolEnd time.Time
		require.Eventually(t, func() bool {
			sink.mu.Lock()
			defer sink.mu.Unlock()
			for _, req := range sink.traces {
				for _, rs := range req.ResourceSpans {
					for _, ss := range rs.ScopeSpans {
						for _, s := range ss.Spans {
							if s.Name == tool && s.EndTimeUnixNano > s.StartTimeUnixNano {
								toolStart, toolEnd = time.Unix(0, int64(s.StartTimeUnixNano)), time.Unix(0, int64(s.EndTimeUnixNano))
								return true
							}
						}
					}
				}
			}
			return false
		}, 10*time.Second, 50*time.Millisecond, "missing restored stateful tool span")
		t.Logf("BENCH fresh_engine boot_to_stateful_tool_end=%s stateful_tool_wall=%s", toolEnd.Sub(cold), toolEnd.Sub(toolStart))
	}
}
func mustBenchHead(ctx context.Context, t *testctx.T, ws *core.Workspace) string {
	v, err := ws.Git().Head().CommitSHA(ctx)
	require.NoError(t, err)
	return v
}

// Isolated read-only observer (except for an ephemeral destination CAS). It
// runs OUTSIDE the measured engine, so walking metadata and parsing debug
// output aren't counted as live engine heap. Sample off the save critical path.
func TestCheckpointCostSample(t *testing.T) {
	label := os.Getenv("CHECKPOINT_COST_SAMPLE")
	if label == "" {
		t.Skip("benchmark sidecar only")
	}
	ctx := t.Context()
	get := func(path string, out any) {
		req, err := http.NewRequestWithContext(ctx, "GET", "http://source:6060/debug/"+path, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode)
		if out != nil {
			require.NoError(t, json.NewDecoder(resp.Body).Decode(out))
		}
	}
	// Bracket (don't charge) diagnostic traffic. Subtract the previous
	// after_observer from before_observer. These process counters include
	// reaped children; rchar/wchar are logical, not physical storage bytes.
	procIO := func(at string) {
		ioCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		body, err := exec.CommandContext(ioCtx, "sh", "-ec", "echo sample > /meter/request; exec cat /meter/result").CombinedOutput()
		require.NoError(t, err, "%s", body)
		require.Contains(t, string(body), "write_bytes:")
		t.Logf("IO phase=%s at=%s %s", label, at, strings.Join(strings.Fields(string(body)), " "))
	}
	procIO("before_observer")
	defer procIO("after_observer")
	var cache struct{ Results []dagql.EGraphDebugResult }
	get("dagql/egraph", &cache)
	var export, frozen int
	for _, r := range cache.Results {
		if r.SyntheticOp == "checkpointState" && (r.TypeName == "File" || r.TypeName == "Directory") {
			export++
		}
		if strings.HasPrefix(r.TypeName, "Frozen") {
			frozen++
		}
	}
	get("gc", nil)
	var vars struct {
		Memstats struct{ HeapAlloc, HeapObjects uint64 }
	}
	get("vars", &vars)
	require.Positive(t, vars.Memstats.HeapAlloc)
	type size struct{ Files, Logical, Allocated int64 }
	sizes := map[string]*size{}
	// Unoptimized implementations can consume tens of GiB before GC. Stop
	// rather than filling a shared worker; never prune anyone else's data.
	minFree := uint64(16 << 30)
	if label == "start" {
		minFree = 64 << 30
	}
	for _, path := range []string{"/checkpoint-store", "/state", os.TempDir()} {
		var stat syscall.Statfs_t
		require.NoError(t, syscall.Statfs(path, &stat))
		free := stat.Bavail * uint64(stat.Bsize)
		t.Logf("DISK phase=%s path=%s available_bytes=%d", label, path, free)
		require.GreaterOrEqual(t, free, minFree, "insufficient disk budget on %s", path)
	}
	err := filepath.WalkDir("/checkpoint-store", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		key := "metadata"
		if d.Type().IsRegular() {
			key = filepath.Base(filepath.Dir(p))
		}
		if sizes[key] == nil {
			sizes[key] = new(size)
		}
		s := sizes[key]
		s.Files++
		s.Logical += st.Size()
		s.Allocated += st.Sys().(*syscall.Stat_t).Blocks * 512
		return nil
	})
	require.NoError(t, err)
	raw, _ := json.Marshal(sizes)
	du, err := exec.CommandContext(ctx, "du", "-sk", "/state").CombinedOutput()
	require.NoError(t, err, "%s", du)
	t.Logf("SAMPLE phase=%s heap_after_gc=%d heap_objects=%d dagql_live=%d checkpoint_file_dir=%d frozen=%d checkpoint_bytes=%s engine_disk_KiB=%s", label, vars.Memstats.HeapAlloc, vars.Memstats.HeapObjects, len(cache.Results), export, frozen, raw, strings.TrimSpace(string(du)))
	if os.Getenv("CHECKPOINT_COST_TRANSFER") == "true" {
		costTransfer(t, ctx)
	}
}

// Replay revision order into an initially empty, separate local CAS, reading
// and writing missing bytes rather than calling them network upload bytes.
// Required bytes also give the blob-body cost of a PUT-everything client.
func costTransfer(t *testing.T, ctx context.Context) {
	head, err := os.ReadFile(filepath.Join(syncDir, "heads/cost"))
	require.NoError(t, err)
	var revs []syncRevision
	for id := digest.Digest(head); id != ""; {
		require.NoError(t, id.Validate())
		raw, err := os.ReadFile(filepath.Join(syncDir, "revisions", id.Encoded()))
		require.NoError(t, err)
		require.Equal(t, id, digest.FromBytes(raw))
		var r syncRevision
		require.NoError(t, json.Unmarshal(raw, &r))
		revs = append(revs, r)
		id = r.Previous
	}
	slices.Reverse(revs)
	require.Len(t, revs, 201)
	dest, err := agentcheckpoint.Open(filepath.Join(t.TempDir(), "cas"))
	require.NoError(t, err)
	seen := map[digest.Digest]int64{}
	var fresh, hit, largeNew, largeNewBytes, largeHit int64
	for i, r := range revs {
		for _, d := range r.Required {
			if size, ok := seen[d]; ok {
				if size >= 32<<20 {
					largeHit++
				}
				hit += size
				continue
			}
			f, err := os.Open(filepath.Join(syncDir, "blobs", d.Encoded()))
			require.NoError(t, err)
			st, err := f.Stat()
			require.NoError(t, err)
			// An unchanged repository can still acquire a new layer digest.
			// Compare actual tar member hash and mtime across two new packs;
			// distinguish byte churn from changing layer metadata.
			if st.Size() >= 32<<20 && largeNew < 2 && i <= 100 {
				tr := tar.NewReader(f)
				for {
					h, err := tr.Next()
					if err == io.EOF {
						break
					}
					require.NoError(t, err)
					if filepath.Base(h.Name) == "history.pack" {
						hash := sha256.New()
						_, err := io.Copy(hash, tr)
						require.NoError(t, err)
						t.Logf("PACK rev=%d layer=%s bytes=%d mtime=%s pack_bytes=%d sha256=%x", i+1, d, st.Size(), h.ModTime.UTC(), h.Size, hash.Sum(nil))
						break
					}
				}
				_, err = f.Seek(0, io.SeekStart)
				require.NoError(t, err)
			}
			got, err := dest.PutBlob(ctx, f)
			_ = f.Close()
			require.NoError(t, err)
			require.Equal(t, d, got)
			seen[d] = st.Size()
			fresh += st.Size()
			if st.Size() >= 32<<20 {
				largeNew++
				largeNewBytes += st.Size()
			}
		}
		if i == 0 || i == 100 || i == 200 {
			t.Logf("TRANSFER through_revision=%d missing_bytes_copied=%d already_present_bytes=%d all_required_body_bytes=%d distinct_cumulative=%d", i+1, fresh, hit, fresh+hit, len(seen))
			t.Logf("LAYERS through_revision=%d threshold=32MiB distinct_new=%d new_bytes=%d already_present=%d", i+1, largeNew, largeNewBytes, largeHit)
			if i > 0 {
				require.Zero(t, largeNew, "unchanged saves and marker replacements must not store another base-sized blob")
			}
			fresh, hit, largeNew, largeNewBytes, largeHit = 0, 0, 0, 0, 0
		}
	}
}
