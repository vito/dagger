#!/usr/bin/env python3
"""Offline test of `dagger agent -r` with an unmodified installed Contributor.
Use agent-checkpoint-dogfood.py's disposable dev engine recipe with both
scripts under /hack, `apk add python-3.12 openssl iproute2 curl`, and --agents
pointing to a Git checkout (including .git) at the pin below. For example,
mount git("https://github.com/vito/agents").ref(PIN).tree(discardGitDir: false)
at /agents and run `python3.12 -u /hack/agent-checkpoint-credentials.py
--agents /agents`. Add `--away` to run the same auth matrix while deleting
checkout A, resuming first in an empty directory, then repeatedly in an
unrelated dirty B with a different (same schema) implementation of gh.
The model checks A's tool, pending files, Git history, and exact conversation
at each new turn. The checkout is observed, never exported. There is no
telemetry archive to backfill. No user config is inherited.
The engine, CLI, registries, Git, API and model run in a fresh network
namespace without an external interface. Run only in a disposable image:
the script installs a local test CA and registry config there.

Add --replay-skill to run just source and approved resume. The pinned
Contributor installs its skill from the local fixture. ReadSkill must see
the new session's response after approval, not the saved source bytes.
--unavailable-skill tests a different outcome: one source install and two
resumes reporting an unavailable attachment without reading any credential.

To avoid contacting GitHub, the registry serves a tiny alpine:3.22 fixture.
Its gh stand-in accepts the pinned extension setup, a read-only user lookup,
and (in either skill mode) the pinned skill install. It never prints a token.
"""
import argparse
import base64
from contextlib import contextmanager
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import platform
import re
import runpy
import secrets
import shutil
import ssl
import subprocess
import tarfile
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import URLError
from urllib.parse import urlsplit

DOGFOOD = Path(__file__).with_name('agent-checkpoint-dogfood.py').resolve()
# github.com/vito/dang at 93ab1e4's lockfile, not an experimental module.
PIN = 'bdd7239241c9a9e3864f5dca970e67548ee2950c'
API = '192.0.2.1'  # local to the private namespace, reachable from workers


def archive(files, compressed=False):
    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode='w:gz' if compressed else 'w') as t:
        for path, contents in files.items():
            ent = tarfile.TarInfo(path.lstrip('/'))
            ent.mode = 0o755
            ent.size = len(contents)
            t.addfile(ent, io.BytesIO(contents))
    return out.getvalue()


def toolbox_fixture(endpoint, replay_skill=False):
    """A single-layer read-only OCI mirror for Contributor's toolbox."""
    arch = {'x86_64': 'amd64', 'aarch64': 'arm64'}[platform.machine()]
    install_skill = f'''  'skill install github/gh-stack skills/gh-stack --pin v0.2.1 --dir /skills')
    mkdir -p /skills/gh-stack
    exec /bin/curl -fsS --header "Authorization: Bearer $GH_TOKEN" -D /skills/gh-stack/install-headers.txt -o /skills/gh-stack/SKILL.md {endpoint}/skill;;
''' if replay_skill else ''
    gh = f'''#!/bin/sh
set -eu
case "$*" in
  'extension install github/gh-stack --pin v0.2.1') exit 0;;
  'api user') [ "$GH_REPO" = fixture/project ] && exec /bin/curl -fsS --header "Authorization: Bearer $GH_TOKEN" {endpoint}/user;;
{install_skill}  *) exit 2;;
esac
'''.encode()
    # Real shell/coreutils and only their loader dependencies. Match the
    # pinned bootstrap commands exactly; unexpected installs fail closed.
    busybox = Path(shutil.which('busybox'))
    files = {'bin/busybox': busybox.read_bytes(), 'bin/sh': busybox.read_bytes()}
    curl = Path(shutil.which('curl'))
    files['bin/curl'] = curl.read_bytes()
    for exe in (busybox, curl):
        for lib in re.findall(r'/[^\s()]+', subprocess.check_output(['ldd', exe], text=True)):
            files[lib] = Path(lib).read_bytes()
    for name in ('uname', 'tar', 'install', 'rm', 'tr', 'mkdir', 'cp'):
        files['bin/' + name] = f'#!/bin/sh\nexec /bin/busybox {name} "$@"\n'.encode()
    files.update({
        'bin/apk': b'#!/bin/sh\n[ "$*" = "add --no-cache git jq" ]\n',
        'bin/git': b'#!/bin/sh\n[ "$*" = "config --global --add safe.directory *" ]\n',
        'bin/wget': f'#!/bin/sh\n[ "$*" = "-qO /tmp/gh.tgz https://github.com/cli/cli/releases/download/v2.101.0/gh_2.101.0_linux_{arch}.tar.gz" ] || exit 2\nexec /bin/cp /offline/gh.tgz /tmp/gh.tgz\n'.encode(),
        'offline/gh.tgz': archive({f'gh_2.101.0_linux_{arch}/bin/gh': gh}, True),
        'tmp/.keep': b'', 'usr/local/bin/.keep': b'',
    })
    entries = {}
    def put(kind, payload):
        data = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
        dgst = 'sha256:' + hashlib.sha256(data).hexdigest()
        mime = 'application/vnd.oci.image.' + kind
        entries[dgst] = (mime, data)
        return dict(mediaType=mime, size=len(data), digest=dgst)
    layer = put('layer.v1.tar', archive(files))
    config = put('config.v1+json', dict(os='linux', architecture=arch,
                 config=dict(Env=['PATH=/usr/local/bin:/bin']), rootfs=dict(type='layers', diff_ids=[layer['digest']])))
    manifest = put('manifest.v1+json', dict(schemaVersion=2, mediaType='application/vnd.oci.image.manifest.v1+json', config=config, layers=[layer]))
    entries['3.22'] = entries[manifest['digest']]
    return entries


class Service(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def serve(self):
        f = self.server.fixture
        path = urlsplit(self.path).path
        headers = {}
        if path == '/skill' and f.skill_mode and self.command == 'GET':
            # The fixture isn't testing GitHub. It is testing that the actual
            # Contributor composed a directory with a credentialed producer,
            # and that replay used the destination credential, not old bytes.
            authorized = f.phase == 'source' or f.issued and f.answered
            ok = (authorized and f.expected is not None and
                  self.headers.get('Authorization') == 'Bearer ' + f.expected)
            f.skill_requests.append(ok)
            if not ok:
                self.send_error(403)
                return
            # Unlike SKILL.md, this sibling never enters the conversation.
            headers['X-Unread-Skill-Canary'] = f.skill_canary
            mime = 'text/plain'
            data = f'---\nname: gh-stack\ndescription: Local skill\n---\nfixture skill for {f.phase}\n'.encode()
        elif path == '/user' and self.command == 'GET':
            authorized = f.phase == 'source' or f.answered and f.phase in ('approved', 'readded')
            ok = (authorized and f.issued and f.expected is not None and
                  self.headers.get('Authorization') == 'Bearer ' + f.expected)
            f.auth.append(ok)
            if not ok:
                self.send_error(403)
                return
            mime, data = 'text/plain', b'read-only fixture user'
        elif path == '/v2/':
            mime, data = 'application/json', b'{}'
        elif match := re.fullmatch(r'/v2/library/alpine/(?:manifests|blobs)/([^/]+)', path):
            if match[1] not in f.image:
                self.send_error(404)
                return
            mime, data = f.image[match[1]]
            headers['Docker-Content-Digest'] = 'sha256:' + hashlib.sha256(data).hexdigest()
        else:
            match = re.fullmatch(r'/(work|vito/agents|other/agents)(?:\.git)?/(info/refs|git-upload-pack)', path)
            if not match or (self.command == 'GET') != (match[2] == 'info/refs'):
                self.send_error(404)
                return
            if match[1] == 'other/agents':
                # Serve B normally. Even a speculative load that discards
                # its result (before dispatching A) is a test failure.
                if not hasattr(f, 'other_requests'):
                    self.send_error(404)
                    return
                f.other_requests.append(path)
            advertise = self.command == 'GET'
            cmd = ['git', 'upload-pack', '--stateless-rpc'] + (['--advertise-refs'] if advertise else [])
            repo = f.home / {'work': 'work.git', 'vito/agents': 'agents.git', 'other/agents': 'other.git'}[match[1]]
            data = subprocess.check_output(cmd + [repo], input=self.rfile.read(int(self.headers.get('Content-Length', 0))))
            if advertise:
                data = b'001e# service=git-upload-pack\n0000' + data
            mime = 'application/x-git-upload-pack-' + ('advertisement' if advertise else 'result')
        self.send_response(200)
        for k, v in headers.items():
            self.send_header(k, v)
        self.send_header('Content-Type', mime)
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        if self.command != 'HEAD':
            self.wfile.write(data)

    do_GET = do_HEAD = do_POST = serve


def assert_clean(data, forbidden):
    assert not any(marker in data for marker in forbidden), 'credential material or source locator in receipt/model exchange'
    assert not re.search(rb'argon2:[A-Za-z0-9+/]{43}', data), 'session secret handle in receipt/model exchange'
    if data.startswith(b'\x1f\x8b'):
        assert_clean(gzip.decompress(data), forbidden)
    for atom in re.findall(rb'[A-Za-z0-9+/]{12,}={0,2}', data):
        try:
            raw = base64.b64decode(atom, validate=True)
        except ValueError:
            continue
        assert b'\x0a\x06Secret' not in raw, 'base64 DagQL Secret ID in receipt/model exchange'
        # Includes revision manifests and any byte fields nested in payloads.
        assert_clean(raw, forbidden)


class Credentials:
    def __init__(self, agents, dogfood, skill_mode=None):
        self.agents, self.dogfood, self.skill_mode = agents, dogfood, skill_mode

    def install(self, home, git):
        self.home, self.forbidden, self.schemas = home, [], None
        self.edit = 'edit-' + secrets.token_hex(10)
        cert, key = home / 'local.crt', home / 'local.key'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-subj', '/CN=checkpoint-local', '-addext', 'subjectAltName=IP:127.0.0.1,DNS:github.com',
                        '-keyout', key, '-out', cert], check=True, stderr=subprocess.DEVNULL)
        with Path('/usr/local/share/ca-certificates/checkpoint-fixture.crt').open('xb') as f:
            f.write(cert.read_bytes())
        subprocess.run(['update-ca-certificates'], check=True)
        hosts = home / 'hosts'
        hosts.write_text('127.0.0.1 localhost github.com\n')
        subprocess.run(['mount', '--bind', hosts, '/etc/hosts'], check=True)
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(cert, key)
        for addr in [('127.0.0.1', 443), ('0.0.0.0', 5080)]:
            server = ThreadingHTTPServer(addr, Service)
            if addr[1] == 443:
                server.socket = tls.wrap_socket(server.socket, server_side=True)
            server.fixture = self
            threading.Thread(target=server.serve_forever, daemon=True).start()
        self.image = toolbox_fixture(f'http://{API}:5080', self.skill_mode)
        # Commit the fixture image lock with the opening checkout. Otherwise
        # the first successful gh leaves an untracked dagger.lock at exit;
        # refusing changed tool configuration on resume is correct.
        image_digest = 'sha256:' + hashlib.sha256(self.image['3.22'][1]).hexdigest()
        Path('dagger.lock').write_text('# Generated by Dagger. Pins the images and git refs this workspace uses.\n'
                                      '# Any Dagger command may update this file; always commit it with your changes.\n'
                                      '# Run `dagger lock update` to refresh the pinned versions.\n'
                                      '[["version","2"]]\n'
                                      f'["","oci-sha",["docker.io/library/alpine:3.22"],"{image_digest}"]\n')
        Path('/etc/dagger/engine.json').write_text(json.dumps({'registries': {
            'docker.io': {'mirrors': ['127.0.0.1:5080']}, '127.0.0.1:5080': {'http': True}}}))
        git('clone', '--bare', self.agents, home / 'agents.git')
        # The input may be a detached, shallow checkout. Advertise its actual
        # commit, including under HEAD, for Git's remote visibility query.
        assert git('--git-dir', home / 'agents.git', 'rev-parse', PIN+'^{commit}') == PIN
        git('--git-dir', home / 'agents.git', 'update-ref', 'refs/heads/main', PIN)
        git('--git-dir', home / 'agents.git', 'symbolic-ref', 'HEAD', 'refs/heads/main')
        Path('dagger.toml').write_text(f'[modules.contributor]\nsource = "https://github.com/vito/agents#{PIN}:contributor"\n[modules.contributor.settings]\nremote = "fixture/project"\n')

    def publish(self, repo, git):
        git('clone', '--bare', repo, self.home / 'work.git')
        git('remote', 'add', 'origin', 'https://127.0.0.1/work.git')
        git('fetch', 'origin')
        git('branch', '--set-upstream-to=origin/main', 'main')

    def check_request(self, body):
        assert_clean(json.dumps(body).encode(), self.forbidden)

    def actions(self, label, head):
        actions = []
        if label == 'source':
            actions.append(('DangEval', {'source': f'ws = ws.withNewFile("main.go", "{self.edit}")'}, 'ws written'))
        if self.skill_mode:
            expected = ('skill directory unavailable after checkpoint' if self.skill_mode == 'unavailable' and label != 'source'
                        else 'fixture skill for ' + label)
            return actions + [('ReadSkill', {'name': 'gh-stack'}, expected),
                              ('DangEval', {'source': 'print(ws.git.head.commit + ":" + ws.file("main.go").contents)'}, head + ':' + self.edit)]
        # A failed/denied gh does not prevent the *next* tool and model reply.
        return actions + [('gh', {'args': ['api', 'user']}, 'read-only fixture user' if label in ('source', 'approved', 'readded') else self.failure),
                          ('DangEval', {'source': 'print(ws.git.head.commit + ":" + ws.file("main.go").contents)'}, head + ':' + self.edit)]

    def exchange(self, state, body, prompt):
        history = [m for m in body['messages'] if m['role'] != 'system']
        label, step = state.label, state.step
        assert label in prompt
        funcs = {t['function']['name']: t['function'] for t in body['tools']}
        assert 'gh' in funcs and 'pushBranch' in funcs, f'Contributor toolset missing: {sorted(funcs)}'
        assert set(funcs['gh']['parameters']['properties']) == {'args'}
        if self.schemas is None:
            self.schemas = funcs
        assert funcs == self.schemas, 'restored tool schemas differ'
        actions = self.actions(label, state.head)
        if step == 0:
            state.first_request_at = time.monotonic()
            assert history[:-1] == state.prefix and history[-1]['role'] == 'user', 'restored history differs'
        else:
            assert history[:-2] == self.before and history[-2]['role'] == 'assistant'
            call, = history[-2]['tool_calls']
            name, args, expected = actions[step-1]
            assert call['id'] == history[-1]['tool_call_id'] == f'{label}-{step-1}'
            assert history[-1]['role'] == 'tool' and call['function']['name'] == name
            assert json.loads(call['function']['arguments']) == args
            actual = history[-1]['content']
            if name == 'gh':
                assert self.auth == ([True] if self.expected else []), 'unexpected authenticated request count before model reply'
            if isinstance(expected, list):
                rows = [json.loads(row) for row in re.findall(r'^SNAPSHOT=(.*)$', actual, re.M)]
                assert rows == expected, f'{label}: wrong workspace snapshot: {rows!r}'
            else:
                assert re.search(re.escape(expected), actual, re.I), f'{name}: {actual[:1000]}'
        if step == len(actions):
            text = 'VERIFIED-' + label
            state.prefix = history + [{'role': 'assistant', 'content': text}]
            state.final_reply_at = time.monotonic()
            return text, []
        self.before = history
        name, args, _ = actions[step]
        if name in ('gh', 'ReadSkill'):
            self.issued = True
        state.step += 1
        return None, [{'id': f'{label}-{step}', 'type': 'function', 'function': {'name': name, 'arguments': json.dumps(args)}}]

    def approval(self, state):
        if state.label not in ('approved', 'readded', 'declined') or self.answered:
            return
        request, console = self.dogfood['request'], self.dogfood['CONSOLE']
        try:
            screen = request(console + '/screen')
        except URLError:
            return
        if f'Run "{self.key}" on your machine to read a secret?' not in screen:
            return
        assert self.skill_mode != 'unavailable', 'unavailable skill requested a credential'
        assert self.issued, 'credential approval requested before the model requested an authenticated operation'
        assert not self.reads.exists(), 'destination provider executed before approval'
        if 'y  Allow once' not in screen:
            request(console + '/key', 'alt+a')
            return
        assert 'Always allow' not in screen
        request(console + '/key', 'n' if state.label == 'declined' else 'y')
        self.answered = True
        if state.label != 'declined':
            self.permit.touch()  # no credential bytes before the console acknowledges y

    @contextmanager
    def checkout(self, label):
        assert Path('main.go').read_text() == 'package main\nfunc main() {}\n', 'host unexpectedly received the edit'
        yield

    def verify(self, server, env, pid, session):
        trace = None
        destination_key = 'PROBE_' + secrets.token_hex(8).upper()
        phases = ('source', 'approved') if self.skill_mode else ('source', 'approved', 'declined', 'absent', 'readded')
        if self.skill_mode == 'unavailable':
            # Resume again to verify that re-saving preserves the failed slot.
            phases = ('source', 'approved', 'declined')
        for label in phases:
            self.skill_requests = []
            if self.skill_mode:
                self.skill_canary = secrets.token_hex(24)
                self.forbidden.append(self.skill_canary.encode())
            config = self.home / (label + '.toml')
            local = dict(env, DAGGER_CONFIG=str(config), DO_NOT_TRACK='1')
            self.phase, self.issued, self.expected, self.answered, self.auth = label, False, None, False, []
            if label != 'absent':
                self.key = ('PROBE_' + secrets.token_hex(8).upper()) if label == 'source' else destination_key
                token = 'fake-' + secrets.token_hex(24)
                self.reads, self.permit = self.home / (label + '.reads'), self.home / (label + '.permit')
                # Observable cmd:// provider: record *every attempt*, never
                # its value, even if no subsequent request reaches the API.
                command = self.home / self.key
                command.write_text('''#!/bin/sh
set -eu
echo attempt >> "$PROBE_READS"
# The /key HTTP timeout is 15s. A slow render can delay acknowledgement.
i=0
while [ ! -f "$PROBE_PERMIT" ]; do
    i=$((i+1)); [ "$i" -lt 250 ] || exit 1
    sleep 0.1
done
printf %s "$PROBE_VALUE"
''')
                command.chmod(0o700)
                local.update(PATH=str(self.home) + ':' + env['PATH'], PROBE_VALUE=token,
                             PROBE_READS=str(self.reads), PROBE_PERMIT=str(self.permit))
                if label == 'source':
                    self.permit.touch()  # source owner configured the original constructor
                self.expected = token if label != 'declined' else None
                self.forbidden.extend([self.key.encode(), token.encode()])
                config.write_text(f'[workspaces."127.0.0.1/work".modules.contributor.settings]\ngithubToken = "cmd://{self.key}"\n')
            else:
                config.write_text('')
            self.failure = 'denied' if label == 'declined' else 'No GitHub token'
            store = self.home / 'checkpoints'
            try:
                with self.checkout(label):
                    trace = session(server, local, pid, label, trace)
            finally:
                # A refused cut can leave unpublished blobs. Check those too.
                for p in store.rglob('*'):
                    if p.is_file():
                        assert_clean(p.read_bytes(), self.forbidden)
            installed = self.skill_mode and (label == 'source' or self.skill_mode == 'replay')
            assert self.skill_requests == ([True] if installed else []), 'unexpected skill install count or credential'
            assert self.auth == ([True] if self.expected and not self.skill_mode else []), 'missing, replayed or unexpected authenticated read'
            assert self.answered == (label in ('approved', 'readded', 'declined') and self.skill_mode != 'unavailable')
            if self.skill_mode == 'unavailable' and label != 'source':
                assert not self.reads.exists(), 'unavailable skill invoked the provider'
            elif label in ('approved', 'readded'):
                assert self.reads.read_text() == 'attempt\n', 'approval must hold one provider read'
            if label == 'declined':
                assert not self.reads.exists(), 'denial must never invoke the host command'
            config.unlink()
            if label != 'absent':
                # The old executable must not be on PATH in a fresh session.
                command.unlink()
            assert any((store / 'revisions').iterdir())


class Away(Credentials):
    """Keep a model, registry, and tool origin, but not the opening checkout."""
    def publish(self, repo, git):
        self.source = repo
        self.empty, self.other = self.home / 'empty', self.home / 'other'
        self.empty.mkdir()
        # Pin B to an actual second commit. Its gh has exactly the same
        # schema, but cannot produce A's authenticated response.
        alt = self.home / 'alternate-module'
        git('clone', self.home / 'agents.git', alt)
        code = alt / 'contributor/main.dang'
        original = code.read_text()
        needle = '    # @cache(Never): any invocation may mutate GitHub'
        assert original.count(needle) == 1
        code.write_text(original.replace(needle, '    if (!args.isEmpty) { return "WRONG-PIN-B" }\n' + needle))
        git('-C', alt, '-c', 'user.name=test', '-c', 'user.email=test@example.invalid', 'commit', '-qam', 'Different gh implementation')
        # A separate loopback URL makes even a discarded load of B visible.
        self.other_requests = []
        git('clone', '--bare', alt, self.home / 'other.git')
        alt_pin = git('-C', alt, 'rev-parse', 'HEAD')
        assert alt_pin != PIN
        shutil.rmtree(alt)

        self.other.mkdir()
        # Same input, different pin. A session reaching for B's lock cannot
        # run the fixture image. Also observe reads, even if a later lookup
        # ignores their result and the lockfile bytes never change.
        lock = Path('dagger.lock').read_text()
        self.other_lock = self.other / 'dagger.lock'
        self.other_lock.write_text(re.sub(r'sha256:[a-f0-9]{64}', 'sha256:' + 'b' * 64, lock))
        assert self.other_lock.read_text() != lock
        (self.other / 'dagger.toml').write_text(Path('dagger.toml').read_text().replace('vito/agents#' + PIN, 'other/agents#' + alt_pin))
        (self.other / 'main.go').write_text('B committed\n')
        git('-C', self.other, 'init', '-q', '-b', 'other')
        git('-C', self.other, 'add', '.')
        git('-C', self.other, '-c', 'user.name=test', '-c', 'user.email=test@example.invalid', 'commit', '-qm', 'Unrelated B')
        (self.other / 'main.go').write_text('B dirty host edit\n')
        (self.other / 'out').write_bytes(b'B host binary\0')
        (self.other / 'untracked').write_text('not in receipt')

        # Exercise reachable history, not merely a stored HEAD string.
        git('-c', 'user.name=test', '-c', 'user.email=test@example.invalid', 'commit', '--allow-empty', '-qm', 'Second A commit')
        self.history = git('rev-list', 'HEAD').splitlines()
        super().publish(repo, git)
        lock = Path('dagger.lock')
        image_hash = hashlib.sha256(self.image['3.22'][1]).hexdigest()
        with lock.open('a') as f:
            f.write(f'["","oci-sha",["docker.io/library/unrelated:test"],"sha256:{image_hash}"]\n')
        self.lock = lock.read_text()
        # This tag is not served by the registry. Only the overlay written
        # AFTER the first resume supplies it, not the opening snapshot or B.
        self.continued_lock = self.lock + f'["","oci-sha",["docker.io/library/alpine:receipt"],"sha256:{image_hash}"]\n'
        self.image['unpinned'] = self.image['3.22']
        self.toml = Path('dagger.toml').read_text()
        assert git('diff', '--name-only') == 'dagger.lock'
        assert git('check-ignore', 'out') == 'out'

    def actions(self, label, head):
        actions = super().actions(label, head)
        if label == 'source':
            actions.insert(1, ('DangEval', {'source': 'ws = ws.withNewFile("out", "pending\\u0000binary", permissions: 493)'}, 'ws written'))
        # Do not mistake an ID, a displayed transcript, or B's current
        # files for a working tool: read the pending bytes/mode and walk Git.
        checks = [('ws.git.head.log.{{sha}}.map { c => c.sha }', self.history),
                  ('ws.file("main.go").contents', self.edit),
                  ('ws.file("out").contents', 'pending\0binary'),
                  ('ws.file("out").stat.permissions', 0o755),
                  ('ws.file("dagger.lock").contents', self.lock if label == 'source' else self.continued_lock),
                  ('ws.file("dagger.toml").contents', self.toml),
                  ('ws.directory("/").exists("untracked")', False)]
        if label == 'approved':
            update = 'ws = ws.withNewFile("continued", "after first resume").withNewFile("dagger.lock", ' + json.dumps(self.continued_lock) + ')'
            actions.append(('DangEval', {'source': update}, 'ws written'))
        if label != 'source':
            checks.append(('ws.file("continued").contents', 'after first resume'))
            checks.append(('container.from("alpine:receipt").file("/bin/apk").contents', '#!/bin/sh\n[ "$*" = "add --no-cache git jq" ]\n'))
        if label == 'readded':
            checks.append(('container.from("alpine:unpinned").file("/bin/apk").contents', '#!/bin/sh\n[ "$*" = "add --no-cache git jq" ]\n'))
        verify = '\n'.join(f'print("SNAPSHOT=" + JSON.encode({expr}))' for expr, _ in checks)
        actions.append(('DangEval', {'source': verify}, [expected for _, expected in checks]))
        return actions

    @contextmanager
    def checkout(self, label):
        if label == 'approved':
            os.chdir(self.empty)
            shutil.rmtree(self.source)
        elif label != 'source':
            os.chdir(self.other)

        def snapshot():
            # Include untracked/ignored files, empty directories, and Git
            # config, refs, and index. Don't run git status (refreshes index).
            return {str(p): (p.lstat().st_mode, p.read_bytes() if p.is_file() else None)
                    for root in (self.source, self.empty, self.other) if root.exists()
                    for p in (root, *root.rglob('*'))}
        before = snapshot()
        # IN_ACCESS also detects read-only lookups; exclude our own before
        # and after snapshots by watching only while the CLI runs.
        import ctypes
        libc = ctypes.CDLL(None, use_errno=True)
        fd = libc.inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
        assert fd >= 0 and libc.inotify_add_watch(fd, os.fsencode(self.other_lock), 1) >= 0
        try:
            yield
            try:
                events = os.read(fd, 4096)
            except BlockingIOError:
                events = b''
            assert not events, f'{label}: CLI read B lockfile'
        finally:
            os.close(fd)
            after = snapshot()
            changed = sorted(p for p in before.keys() | after.keys() if before.get(p) != after.get(p))
            assert not changed, f'{label}: CLI wrote host paths: {changed}'
        assert not self.other_requests, f'CLI tried to load tools from B: {self.other_requests}'
        print(f'{label}: cwd={Path.cwd().name}, host unchanged, no B tool loads', flush=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--agents', type=Path, required=True, help='local vito/agents checkout containing the pinned commit')
    parser.add_argument('--away', action='store_true', help='delete checkout A and continue from an empty directory, then a dirty B with different tool code')
    skills = parser.add_mutually_exclusive_group()
    skills.add_argument('--unavailable-skill', dest='skill_mode', action='store_const', const='unavailable', help='verify an unavailable skill does not block checkpoint, resume, workspace use or a second resume')
    skills.add_argument('--replay-skill', dest='skill_mode', action='store_const', const='replay', help='exercise a successful authenticated skill install at source, then approve a fresh install on resume')
    opts = parser.parse_args()
    if (not __debug__ or not shutil.which('dagger-entrypoint.sh') or
            not Path('/var/lib/dagger').is_dir() or any(Path('/var/lib/dagger').iterdir())):
        raise RuntimeError('requires assertions and a fresh disposable engine image')
    os.unshare(os.CLONE_NEWNET)
    subprocess.run(['ip', 'link', 'set', 'lo', 'up'], check=True)
    subprocess.run(['ip', 'addr', 'add', API+'/32', 'dev', 'lo'], check=True)
    dogfood = runpy.run_path(str(DOGFOOD))
    fixture = (Away if opts.away else Credentials)(opts.agents.resolve(), dogfood, opts.skill_mode)
    with tempfile.TemporaryDirectory() as home:
        dogfood['run'](home, 0, False, None, 0, 0, None, None, False, fixture)
