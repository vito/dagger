"""Opt-in same-engine checkpoint acceptance test (Linux, Python 3 + git).

Run ONLY in a disposable dev engine image with a private empty /var/lib/dagger
mount and root capabilities. Runs the image's CLI and engine, binds a local
HTTP provider, creates a fixture Git checkout. No Cloud/account/config needed.
See --help. Build pulls the repo's pinned public Go SDK image; continuations
run the restored static executable on scratch. No model network traffic leaves
loopback. By default, test fresh session exit and normal -r restore/export.

For the read-only search workload, supply --search-corpus /corpus with
the flat core/integration/*_test.go files from commit a0b2f692b99c; its hash
is checked before launch. In the example below add ripgrep alongside Python,
mount that source directory at /corpus, and pass --benchmark rotate (or
control) --search-corpus /corpus. Each turn requests one capped search on a
different (file, pattern) pair; every fifth also lists matching paths. The
model verifies the complete rows and full unabridged non-system history.
To record post-GC binary heap profiles, install cmd/pprof as `pprof` on PATH
and pass --profile-dir with a distinct output directory for each arm. This
also saves post-GC CLI profiles at its first and last working sample.

By default the benchmark deliberately disables the local telemetry archive
to test receipt-only restore with no archive fallback. Use --local-archive
on both arms to measure the normal archive-backed TUI, still without Cloud.

To measure build/export rotation, run --benchmark rotate and --benchmark control with the
same binaries, each on its own fresh state mount. Both run 100 turns at one
CLI prompt, verify the exact conversation and workspace each turn, and save
the initially unsaved files to the actual checkout on turn 11. Every 10 turns,
only the rotate arm must release its session. JSON lines include PID RSS and
HeapAlloc immediately before/after forced GC. Samples are at turn N-1 (live)
and N (after 1s quiescence; may be parked or already rejoined); both arms get
the same GCs. Latencies start at Enter: first_model_ms ends at the first
loopback model request, final_model_ms at its scripted final reply. Neither includes
waiting for a published checkpoint, a released session, or debug GC.

For example from this repo, with DangEval:

    let dev = engineDev(ws: ws).incrementSubnet
    let b = container.from("cgr.dev/chainguard/wolfi-base")
    let py = b.withExec(["apk", "add", "python-3.12"]).rootfs
    let ctr = dev.container.withDirectory("/", b.rootfs.diff(py))
      .withFile("/usr/local/bin/dagger", cli(ws: ws, source: ws.directory("/")).binary)
      .withFile("/dogfood.py", ws.file("hack/agent-checkpoint-dogfood.py"))
      .withMountedCache("/var/lib/dagger", cacheVolume("dogfood-" + Random.string))
    print(ctr.withExec(["python3.12", "-u", "/dogfood.py"],
      insecureRootCapabilities: true, disableDaggerInDagger: true).stdout)
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import tempfile
import threading
import time
import traceback
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import URLError
from urllib.request import ProxyHandler, build_opener

LOOPBACK = build_opener(ProxyHandler({}))

DEBUG = 'http://127.0.0.1:6060'
CONSOLE = 'http://127.0.0.1:6061'
BUILD_IMAGE = 'golang:1.27-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb'
EDIT = 'ws = ws.withNewFile("main.go", "package main\\nfunc main() { println(\\"LANTERN-BINARY\\") }\\n")'
BUILD = f'''let exe = container.from("{BUILD_IMAGE}")
  .withFile("/work/main.go", ws.file("main.go"))
  .withEnvVariable("CGO_ENABLED", "0")
  .withExec(["go", "build", "-o", "/out", "/work/main.go"])
print("sha256=" + exe.withExec(["sha256sum", "/out"]).stdout)
ws = ws.withFile("out", exe.file("/out"))'''
VERIFY = '''let f = ws.file("out")
print("head=" + ws.git.head.commit)
print("modified=" + JSON.encode(ws.git.uncommitted.modifiedPaths))
print("added=" + JSON.encode(ws.git.uncommitted.addedPaths))
print("source=" + JSON.encode(ws.file("main.go").contents))
print("mode=" + toString(f.stat.permissions))
print("digest=" + f.digest(excludeMetadata: true))
print(container.withFile("/out", f).withExec(["/out", "__LABEL__"]).stderr)'''


# sha256sum *_test.go | sha256sum in core/integration at a0b2f692b99c.
CORPUS_HASH = 'a71bdc4af1556e8e92b5439eeea7787d08699c823209b19462eb568712a197ed'
SEARCH_LIMIT = 32


class SearchWorkload:
    """A read-only alternative to the build/export benchmark. The fixture has
    no editor module installed: invoke its core primitives via DangEval, not a
    count/echo or grep in a subprocess. The local reader is only the oracle.
    """
    def __init__(self, corpus, turns):
        manifest = hashlib.sha256()
        root = Path('tests')
        root.mkdir()
        candidates = []
        patterns = ['require.NoError(', 'require.Equal(', 'WithExec(', 'Stdout(ctx',
                    'WithNewFile(', 't.Run(', 'func (', 'daggerCall(', 'WithDirectory(',
                    'require.Contains(', 'connect(ctx', 'require.ErrorContains(']
        for f in sorted(corpus.glob('*_test.go')):
            raw = f.read_bytes()
            manifest.update(f'{hashlib.sha256(raw).hexdigest()}  {f.name}\n'.encode())
            dest = root / f.name
            dest.write_bytes(raw)
            lines = raw.decode().splitlines(keepends=True)
            for pattern in patterns:
                rows = [dict(filePath=str(dest), lineNumber=n, matchedLines=line)
                        for n, line in enumerate(lines, 1) if pattern in line]
                if len(rows) > SEARCH_LIMIT and max(len(r['matchedLines']) for r in rows[:SEARCH_LIMIT]) < 240:
                    # Stable shuffle of (file, pattern) pairs spreads turns
                    # over different suites without depending on rg file order.
                    key = hashlib.sha256((str(dest) + pattern).encode()).digest()
                    candidates.append((key, dest, pattern, rows[:SEARCH_LIMIT]))
        assert manifest.hexdigest() == CORPUS_HASH, 'supply the pinned core/integration source directory'
        assert len(candidates) >= turns, f'only {len(candidates)} distinct capped queries'
        self.queries = sorted(candidates)[:turns]
        self.globs = ['*', 'workspace*', 'module*', 'agent*', '*git*', 'cache*', 'llm*',
                      '*config*', '*cli*', '*engine*']
        self.expected = []
        self.distinct_rows, self.distinct_paths = set(), set()
        self.sizes = {'search': [], 'glob': []}
        self.matches = self.glob_paths = 0
        print(json.dumps(dict(corpus_sha256=manifest.hexdigest(), corpus_files=len(list(root.iterdir())),
                              search_limit=SEARCH_LIMIT, searches=turns,
                              files_searched=len({q[1] for q in self.queries}),
                              distinct_literals=len({q[2] for q in self.queries}))), flush=True)

    def actions(self, turn):
        _, path, pattern, rows = self.queries[turn-1]
        expr = (f'ws.search(paths: [{json.dumps(str(path))}], pattern: {json.dumps(pattern)}, '
                f'literal: true, limit: {SEARCH_LIMIT}).' + '{{filePath, lineNumber, matchedLines}}')
        queries = [(expr, 'search', rows)]
        if (turn - 1) % 5 == 0:
            glob = 'tests/' + self.globs[((turn - 1) // 5) % len(self.globs)] + '_test.go'
            paths = sorted(map(str, Path('.').glob(glob)))
            assert paths, glob
            queries.append((f'ws.glob(pattern: {json.dumps(glob)})', 'glob', paths))
        self.expected = [(kind, rows) for _, kind, rows in queries]
        # Keep every record on its own short line. DangEval clips long
        # individual print lines even below its total output budget.
        return ['print(' + expr + '.map { r => "ROW=" + JSON.encode(r) }.join("\\n"))'
                for expr, _, _ in queries]

    def validate(self, step, result):
        kind, expected = self.expected[step]
        # Parse the actual model-visible tool content. A clipped tail,
        # paraphrase, placeholder or reordered grep line fails the oracle.
        assert re.search(r'^ok · [^\n]* · workspace scope$', result, re.M), f'{kind} did not complete'
        rows = [json.loads(s) for s in re.findall(r'^ROW=(.+)$', result, re.M)]
        assert len(rows) == len(expected), (kind, len(rows), len(expected), result[:100])
        assert (sorted(rows) if kind == 'glob' else rows) == expected, f'{kind} content mismatch'
        self.sizes[kind].append(len(result.encode()))
        if kind == 'search':
            self.matches += len(rows)
            self.distinct_rows.update((r['filePath'], r['lineNumber']) for r in rows)
        else:
            self.glob_paths += len(rows)
            self.distinct_paths.update(rows)

    def report(self, prefix):
        print(json.dumps(dict(tool_results={k: dict(calls=len(v), bytes=sum(v), first=v[0], last=v[-1],
                                                    min=min(v), max=max(v)) for k, v in self.sizes.items()},
                              distinct_grep_rows=len(self.distinct_rows), grep_matches=self.matches,
                              distinct_glob_paths=len(self.distinct_paths), glob_paths=self.glob_paths,
                              history_messages=len(prefix),
                              history_json_bytes=len(json.dumps(prefix, separators=(',', ':')).encode()))), flush=True)


def request(url, data=None):
    with LOOPBACK.open(url, data=data.encode() if data is not None else None, timeout=15) as r:
        return r.read().decode('utf-8', 'replace')


def until(probe, timeout=45):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            result = probe()
            if result:
                return result
        except URLError:
            pass
        time.sleep(0.15)
    raise TimeoutError(f'timed out waiting for {probe}')


def git(*args):
    env = {'PATH': os.environ['PATH'], 'HOME': str(Path.cwd().parent), 'GIT_CONFIG_NOSYSTEM': '1',
           'GIT_AUTHOR_DATE': '2000-01-01T00:00:00Z', 'GIT_COMMITTER_DATE': '2000-01-01T00:00:00Z'}
    return subprocess.check_output(['git', *args], env=env, text=True).strip()


class Provider(BaseHTTPRequestHandler):
    def do_POST(self):
        try:
            assert self.path == '/v1/chat/completions', self.path
            state = self.server
            assert self.headers['Authorization'] == 'Bearer ' + state.key
            body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            assert not body.get('stream')
            messages = body['messages']
            last_prompt = next(m['content'] for m in reversed(messages) if m['role'] == 'user')
            if isinstance(last_prompt, list):
                last_prompt = ''.join(part.get('text', '') for part in last_prompt)
            calls = []
            if state.credentials:
                state.credentials.check_request(body)
            if 'Create a concise title' in last_prompt:
                text = 'Checkpoint Dogfood'
            elif state.credentials:
                text, calls = state.credentials.exchange(state, body, last_prompt)
            else:
                label = state.label
                if state.step == 0:
                    state.first_request_at = time.monotonic()
                    if state.benchmark:
                        state.turn_session, = [s['session_id'] for s in lifecycle()['sessions']]
                assert label in last_prompt, (label, last_prompt)
                history = [m for m in messages if m['role'] != 'system']
                assert history[:len(state.prefix)] == state.prefix, 'restored model history differs from the committed turn'
                # A matching prefix alone would allow a duplicated conversation
                # between the restored messages and the new prompt.
                if state.step == 0 and state.prefix:
                    assert len(history) == len(state.prefix) + 1 and history[-1]['role'] == 'user', 'unexpected messages before resumed prompt'
                # Distinct argv forces a fresh binary execution on every cycle.
                verify = VERIFY.replace('__LABEL__', label)
                actions = [EDIT, BUILD, verify] if label == 'build' else [verify]
                if state.search:
                    actions = state.actions
                assert state.step <= len(actions)
                if state.step:
                    assert messages[-1]['role'] == 'tool' and messages[-1]['tool_call_id'] == f'{label}-{state.step-1}', 'unexpected tool call ID'
                    result = messages[-1]['content']
                    if state.search:
                        state.search.validate(state.step-1, result)
                    else:
                        print(f'tool result {label}/{state.step}: {result[:800]}', flush=True)
                        assert not result.startswith('error:') and 'error:' not in result[:200], result
                    if not state.search and state.step < len(actions):
                        path = 'main.go' if state.step == 1 else 'out'
                        assert 'ws written' in result and path in result, result
                        if path == 'out':
                            state.sha256 = re.search(r'sha256=([0-9a-f]{64})  /out', result)[1]
                    if not state.search and state.step == len(actions):
                        assert f'head={state.head}' in result and 'modified=["main.go"]' in result, result
                        assert 'source=' + json.dumps('package main\nfunc main() { println("LANTERN-BINARY") }\n') in result, result
                        assert 'added=[]' in result and 'mode=493' in result and '\nLANTERN-BINARY\n' in result, result
                        digest = re.search(r'digest=(\S+)', result)[1]
                        if state.digest:
                            assert state.digest == digest, (state.digest, digest)
                        state.digest = digest
                if state.search:
                    if state.step:
                        assert history[:-2] == state.turn_history and history[-2]['role'] == 'assistant', 'tool exchange duplicated or lost'
                        call, = history[-2]['tool_calls']
                        assert call['id'] == messages[-1]['tool_call_id'] and call['type'] == 'function'
                        assert call['function']['name'] == 'DangEval'
                        assert json.loads(call['function']['arguments']) == {'source': actions[state.step-1]}
                    state.turn_history = history
                if state.step < len(actions):
                    calls = [{'type': 'function', 'id': f'{label}-{state.step}', 'function': {'name': 'DangEval', 'arguments': json.dumps({'source': actions[state.step]})}}]
                    text = None
                else:
                    text = 'VERIFIED-' + label
                    state.prefix = history + [{'role': 'assistant', 'content': text}]
                    state.final_reply_at = time.monotonic()
                    state.completed_label = label
                state.step += 1
            msg = {'role': 'assistant', 'content': text}
            if calls:
                msg['tool_calls'] = calls
            data = json.dumps({'id': 'dogfood', 'object': 'chat.completion', 'model': body['model'], 'choices': [{'index': 0, 'finish_reason': 'tool_calls' if calls else 'stop', 'message': msg}]}).encode()
            self.send_response(200)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        except Exception:
            self.server.failure = traceback.format_exc()
            self.send_error(400, 'unexpected model exchange')


def lifecycle():
    return json.loads(request(DEBUG + '/debug/client-lifecycle'))


def rss(pid):
    status = Path(f'/proc/{pid}/status').read_text()
    return int(re.search(r'^VmRSS:\s+(\d+) kB', status, re.M)[1])


def heap_profile(directory, label, url):
    profile = directory / (label + '.pb.gz')
    with LOOPBACK.open(url + '/debug/pprof/heap', timeout=30) as r:
        profile.write_bytes(r.read())
    top = subprocess.check_output(['pprof', '-top', '-inuse_space', '-nodecount=5', str(profile)], text=True)
    print(json.dumps(dict(label=label, heap_profile=str(profile), inuse_space_top=top.splitlines()[-5:])), flush=True)


def sample(label, pid, alive, server=None):
    # Read actual /proc PID RSS, not Go's Sys or an entire container cgroup.
    before = rss(pid)
    heap_before = json.loads(request(DEBUG + '/debug/vars'))['memstats']['HeapAlloc']
    request(DEBUG + '/debug/gc')  # runtime.GC plus FreeOSMemory
    heap = json.loads(request(DEBUG + '/debug/vars'))['memstats']['HeapAlloc']
    life = lifecycle()
    sessions = [s['session_id'] for s in life['sessions'] or []]
    installs = life.get('result_install_sets') or {}
    print(json.dumps(dict(label=label, engine_pid=pid, rss_before_gc_kib=before,
                         rss_post_gc_kib=rss(pid), heap_before_gc_bytes=heap_before, heap_post_gc_bytes=heap, sessions=sessions,
                         cli_rss_kib=rss(server.cli_pid) if server and server.cli_pid else None,
                         records=life['records'], runtimes=life['runtimes'], dbs=life['open_client_dbs'],
                         result_install_sets=installs)), flush=True)
    if alive or (alive is None and sessions):
        assert len(sessions) == 1 and set(installs) == set(sessions) and installs[sessions[0]] > 0
        assert life['open_client_dbs'] == 1
    else:
        assert not sessions and not installs and life['records'] == life['runtimes'] == life['open_client_dbs'] == 0
    if server and server.profile_dir:
        heap_profile(server.profile_dir, label, DEBUG)
    return sessions


def committed_turn(store, marker):
    """Observe (never request) publication of the assistant's unique reply."""
    for head in store.glob('heads/trace-*'):
        revision = head.read_text().strip()
        receipt = json.loads((store / 'revisions' / revision.split(':')[1]).read_bytes())
        graph = json.loads(base64.b64decode(receipt['manifest']))['graph']
        contents = (store / 'blobs' / graph.split(':')[1]).read_bytes()
        if marker.encode() in contents:
            print('pre-exit checkpoint', head.name, revision, marker, flush=True)
            return head.name.removeprefix('trace-')


def assert_host_export(server):
    # Test files in the *CLI's actual checkout*, not a workspace query or UI
    # acknowledgement. In particular `git diff` can't see the ignored binary.
    assert not git('status', '--porcelain') and not Path('out').exists()
    request(CONSOLE + '/key', 'ctrl+s')
    source = 'package main\nfunc main() { println("LANTERN-BINARY") }\n'
    try:
        until(lambda: Path('main.go').read_text() == source and Path('out').is_file(), 20)
    except TimeoutError as e:
        raise AssertionError(f'Ctrl+S missing host edits: {git("status", "--short", "--ignored")!r}; '
                             f'out exists={Path("out").exists()}') from e
    assert git('rev-parse', 'HEAD') == server.head
    assert git('check-ignore', 'out') == 'out'
    assert Path('out').stat().st_mode & 0o777 == 0o755
    assert hashlib.sha256(Path('out').read_bytes()).hexdigest() == server.sha256
    assert subprocess.check_output(['./out'], stderr=subprocess.STDOUT, timeout=10) == b'LANTERN-BINARY\n'
    print('Ctrl+S exported main.go and ignored executable to host:', server.sha256, flush=True)


def play_turn(server, env, healthy, label):
    server.label, server.step = label, 0
    request(CONSOLE + '/type', label)
    start = time.monotonic()
    request(CONSOLE + '/key', 'enter')
    server.prior = 'VERIFIED-' + label
    if server.benchmark:
        # Reconnect notices can scroll the reply out of the viewport. Observe
        # the actual response plus its committed checkpoint, without a UI read.
        until(lambda: healthy() and server.completed_label == label, 150)
    else:
        until(lambda: healthy() and server.prior in request(CONSOLE + '/screen'), 150)
    print(json.dumps(dict(turn=label, first_model_ms=round((server.first_request_at-start)*1000, 1),
                          final_model_ms=round((server.final_reply_at-start)*1000, 1))), flush=True)
    if not server.smoke:
        return until(lambda: healthy() and committed_turn(Path(env['HOME']) / 'checkpoints', server.prior), 30)


def benchmark(server, env, pid, healthy):
    retired = set()
    session_id = None
    interval = server.interval
    for turn in range(1, server.turns + 1):
        label = 'build' if turn == 1 else f'turn-{turn:04d}'
        if server.search:
            label = f'search-{turn:04d}'
            server.actions = server.search.actions(turn)
        trace = play_turn(server, env, healthy, label)
        if session_id is None:
            session_id = server.turn_session
            assert session_id not in retired
        assert session_id == server.turn_session, 'unexpected session change during cycle'
        if turn % interval == interval - 1:
            assert sample(f'turn-{turn}-live', pid, True, server) == [session_id]
            if server.profile_dir and (turn == interval-1 or turn + interval > server.turns):
                # The same CLI stays up across every rotation. Compare its
                # first and last working heaps, outside the timed exchanges.
                url = 'http://' + env['PPROF']
                request(url + '/debug/gc')
                heap = json.loads(request(url + '/debug/vars'))['memstats']['HeapAlloc']
                print(json.dumps(dict(turn=turn, cli_post_gc_heap_bytes=heap)), flush=True)
                heap_profile(server.profile_dir, f'cli-turn-{turn}-live', url)
        if turn % interval == 0:
            if server.benchmark == 'rotate':
                # No more console requests until we've observed the old session
                # AND its cache session retire. The PID never changes.
                def retired_session():
                    life = lifecycle()
                    return (session_id not in [s['session_id'] for s in life['sessions'] or []]
                            and session_id not in (life.get('result_install_sets') or {}))
                start = time.monotonic()
                until(lambda: healthy() and retired_session(), 60)
                print(json.dumps(dict(retired=session_id, observed_wait_ms=round((time.monotonic()-start)*1000, 1))), flush=True)
                retired.add(session_id)
                session_id = None
            # Observe the same quiescence window in both arms. A frontend
            # read can rejoin on its own; report the replacement if it exists,
            # but never allow the old session/installs to masquerade as one.
            time.sleep(1)
            observed = sample(f'turn-{turn}-boundary', pid, None if retired else True, server)
            if retired:
                assert retired.isdisjoint(observed)
            else:
                assert observed == [session_id]
        if turn == interval + 1 and not server.search:
            assert_host_export(server)
    return trace


def session(server, env, pid, label, trace=None, export=False):
    server.label, server.step, server.failure = label, 0, None
    server.key = f'fake-only-{label}'
    args = ['dagger', 'agent'] + (['-r', trace] if trace else [])
    with tempfile.TemporaryFile() as log:
        p = subprocess.Popen(args, env={**env, 'OPENAI_API_KEY': server.key}, stdout=log, stderr=log)
        server.cli_pid = p.pid
        def healthy():
            if p.poll() is not None:
                raise RuntimeError(f'{args} exited early: {p.returncode}')
            if server.failure:
                raise RuntimeError(server.failure)
            if server.credentials:
                server.credentials.approval(server)
            return True
        try:
            until(lambda: healthy() and request(CONSOLE + '/toolset'))
            if trace:
                # The model validates the same boundary independently on the wire.
                until(lambda: healthy() and server.prior in request(CONSOLE + '/screen'), 12)
                print('restored UI:', server.prior, flush=True)
            if label == 'benchmark':
                live_trace = benchmark(server, env, pid, healthy)
            else:
                if label != 'control':
                    live_trace = play_turn(server, env, healthy, label)
                sample(label + '-live', pid, True, server)
            if export:
                assert_host_export(server)
            request(CONSOLE + '/type', '/exit')
            try:
                request(CONSOLE + '/key', 'enter')
                # The console stays open after the command finishes (also see
                # TestInitConsoleShowsCommands). Interrupt only that final view,
                # *after* the ordinary /exit has torn down the engine session.
                until(lambda: not lifecycle()['sessions'])
                if p.poll() is None:
                    p.send_signal(signal.SIGINT)
            except (URLError, ConnectionError):
                pass  # CLI may have already exited
            status = p.wait(20)
            assert status == 0, f'CLI exit code {status}'
        except Exception:
            if p.poll() is None:
                try:
                    print('last screen:', request(CONSOLE + '/screen'), flush=True)
                finally:
                    p.kill()
                    p.wait()
            log.seek(0)
            print('CLI tail:', log.read()[-3000:].decode(errors='replace'), flush=True)
            raise
        log.seek(0)
        output = log.read().decode(errors='replace')
    until(lambda: not lifecycle()['sessions'] and not lifecycle()['open_client_dbs'])
    server.cli_pid = None
    sample(label + '-released', pid, False, server)
    if label != 'control':
        m = re.search(r'dagger agent --resume ([a-f0-9]{32})', output)
        assert m, 'no resume hint: ' + output[-1000:]
        if not server.smoke:
            assert m[1] == live_trace, (m[1], live_trace)
        return m[1]


def run(home, cycles, smoke, arm, turns, interval, corpus, profile_dir, local_archive, credentials=None):
    repo = Path(home) / 'checkout'
    repo.mkdir()
    os.chdir(repo)
    Path('dagger.toml').touch()
    Path('.gitignore').write_text('/out\n')
    Path('main.go').write_text('package main\nfunc main() {}\n')
    search = SearchWorkload(corpus, turns) if corpus else None
    if credentials:
        credentials.install(Path(home), git)
    git('init', '-q', '-b', 'main')
    git('add', '.')
    git('-c', 'user.name=test', '-c', 'user.email=test@example.invalid', 'commit', '-qm', 'base')
    server = ThreadingHTTPServer(('127.0.0.1', 0), Provider)
    server.credentials = credentials
    if credentials:
        credentials.publish(repo, git)
    server.search, server.profile_dir, server.cli_pid = search, profile_dir, None
    if profile_dir:
        profile_dir.mkdir(parents=True, exist_ok=True)
    server.smoke = smoke
    server.benchmark, server.turns, server.interval = arm, turns, interval
    server.prefix = []
    server.completed_label = None
    server.head, server.digest, server.prior = git('rev-parse', 'HEAD'), None, None
    threading.Thread(target=server.serve_forever, daemon=True).start()
    cli_env = {'HOME': home, 'PATH': os.environ['PATH'], 'DAGGER_PROGRESS': 'tty',
               'DAGGER_TUI_CONSOLE': '127.0.0.1:6061', '_EXPERIMENTAL_DAGGER_RUNNER_HOST': 'tcp://127.0.0.1:1234',
               'OPENAI_MODEL': 'dogfood', 'OPENAI_SMALL_MODEL': 'dogfood', 'OPENAI_DISABLE_STREAMING': 'true',
               'OPENAI_BASE_URL': f'http://127.0.0.1:{server.server_port}/v1'}
    if arm and profile_dir:
        cli_env['PPROF'] = '127.0.0.1:6062'
    state_dir = Path('/var/lib/dagger')
    if not state_dir.is_dir() or any(state_dir.iterdir()):
        raise RuntimeError('test requires an empty disposable /var/lib/dagger mount')
    if not smoke and not local_archive:
        # Make the optional archive manager unavailable at startup. Any path
        # using archive reconstruction rather than the receipt must fail.
        (state_dir / 'telemetry').mkdir()
        (state_dir / 'telemetry/archives').touch()
    engine_env = {'PATH': os.environ['PATH'], 'HOME': home}
    engine_env['_DAGGER_AGENT_CHECKPOINT_DIR'] = '' if smoke else home + '/checkpoints'
    with tempfile.TemporaryFile() as log:
        engine = subprocess.Popen(['dagger-entrypoint.sh', '--network-name', 'dogfood', '--network-cidr', '10.90.0.0/16', '--addr', 'tcp://127.0.0.1:1234', '--debugaddr', '127.0.0.1:6060'], env=engine_env, stdout=log, stderr=log)
        try:
            until(lambda: request(DEBUG + '/debug/vars'), 20)
            engines = []
            for p in Path('/proc').glob('[0-9]*/comm'):
                try:
                    if p.read_text().strip() == 'dagger-engine':
                        engines.append(int(p.parent.name))
                except FileNotFoundError:
                    pass  # An unrelated short-lived process exited during the scan.
            pid, = engines
            sample('baseline', pid, False, server)
            if credentials:
                credentials.verify(server, cli_env, pid, session)
                print('PASS', flush=True)
                return
            if arm:
                cli_env['_DAGGER_AGENT_ROTATE_TURNS'] = str(interval) if arm == 'rotate' else '0'
                print(json.dumps(dict(arm=arm, turns=turns, interval=interval)), flush=True)
                trace = session(server, cli_env, pid, 'benchmark')
                if local_archive:
                    # Directory creation alone does not prove that this CLI
                    # actually retained a telemetry store across rejoins.
                    manifest = json.loads((state_dir / 'telemetry/archives' / (trace + '.json')).read_text())
                    assert manifest['traceID'] == trace and not manifest.get('telemetryOnly') and not manifest.get('failure')
                    segments = manifest.get('segments') or 1
                    expected = (turns + interval - 1) // interval if arm == 'rotate' else 1
                    # An eager rejoin after the last turn can add a final segment.
                    assert expected <= segments <= expected + (arm == 'rotate' and turns % interval == 0)
                    print(json.dumps(dict(archive_segments=segments, archive_bytes=manifest['sizeBytes'],
                                          archive_state=manifest['state'], archive_high_water=manifest['highWater'])), flush=True)
                if search:
                    search.report(server.prefix)
                store = Path(home) / 'checkpoints'
                print(json.dumps(dict(revisions=len(list((store / 'revisions').iterdir())),
                                      store_bytes=sum(p.stat().st_size for p in store.rglob('*') if p.is_file()))), flush=True)
                print('PASS', flush=True)
                return
            session(server, cli_env, pid, 'control')
            trace = session(server, cli_env, pid, 'build')
            assert not Path('out').exists() and not git('status', '--porcelain')
            if not smoke:
                list_env = {k: v for k, v in cli_env.items() if k != 'DAGGER_TUI_CONSOLE'}
                listing = subprocess.check_output(['dagger', 'agent', '-r', '--progress=plain'], env=list_env, text=True, timeout=30, stderr=subprocess.STDOUT)
                assert re.search(rf'{trace}\s+checkpoint', listing), listing
                print('bare -r lists checkpoint:', trace, flush=True)
                for i in range(cycles):
                    trace = session(server, cli_env, pid, f'resume-{i+1}', trace, export=i == cycles - 1)
            print('PASS', flush=True)
        except Exception:
            log.seek(0)
            logs = log.read().decode(errors='replace').splitlines()
            print('checkpoint log:', '\n'.join(s for s in logs if 'checkpoint' in s.lower())[-3500:], flush=True)
            print('heads:', [(p.name, p.read_text()) for p in Path(home).glob('checkpoints/heads/trace-*')], flush=True)
            print('engine tail:', '\n'.join(logs[-5:]), flush=True)
            raise
        finally:
            engine.terminate()
            engine.wait(30)
            server.server_close()


if __name__ == '__main__':
    if not __debug__:
        raise RuntimeError('run without Python optimization: assertions are acceptance checks')
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--cycles', type=int, default=3)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--smoke', action='store_true', help='test the workload only; no restore')
    mode.add_argument('--benchmark', choices=['rotate', 'control'],
                      help='keep one CLI prompt open; run both arms with separate empty engine mounts')
    parser.add_argument('--turns', type=int, default=100, help='user turns per benchmark arm')
    parser.add_argument('--interval', type=int, default=10, help='sample every N turns (also rotate in rotate arm)')
    parser.add_argument('--search-corpus', type=Path, help='replace build/export with read-only Workspace.search/glob on pinned core/integration')
    parser.add_argument('--profile-dir', type=Path, help='save post-GC engine heap pprof at sample points; requires pprof on PATH')
    parser.add_argument('--local-archive', action='store_true', help='leave local telemetry archives enabled for the benchmark')
    args = parser.parse_args()
    if args.local_archive and not args.benchmark:
        parser.error('--local-archive requires --benchmark')
    if args.search_corpus and not args.benchmark:
        parser.error('--search-corpus requires --benchmark')
    if args.cycles < 1:
        parser.error('--cycles must be positive (use --smoke for workload-only)')
    if args.benchmark and not (2 <= args.interval < args.turns):
        parser.error('benchmark needs --interval >= 2 and at least one post-boundary turn')
    with tempfile.TemporaryDirectory() as home:
        run(home, args.cycles, args.smoke, args.benchmark, args.turns, args.interval,
            args.search_corpus.resolve() if args.search_corpus else None,
            args.profile_dir.resolve() if args.profile_dir else None, args.local_archive)
