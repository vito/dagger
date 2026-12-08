#!/bin/sh
# Probe what currentWorkspace resolves to for a client started in /tmp/proj.
set -u
mkdir -p /tmp/proj && cd /tmp/proj
[ -f go.mod ] || printf 'module example.com/proj\n\ngo 1.22\n' > go.mod
[ "${MARK:-}" = toml ] && touch dagger.toml
[ "${MARK:-}" = git ] && { git init -q . 2>/dev/null || echo "no git"; }
cat > /tmp/probe_inner.sh <<'EOF'
URL="http://127.0.0.1:${DAGGER_SESSION_PORT}/query"
jq -n --arg q '{ currentWorkspace { address directory(path: "/") { entries } } }' '{query:$q}' > /tmp/pq.json
curl -sS -u "${DAGGER_SESSION_TOKEN}:" -H 'Content-Type: application/json' "$URL" -d @/tmp/pq.json | cut -c1-600; echo
EOF
env -u DAGGER_SESSION_PORT -u DAGGER_SESSION_TOKEN -u _DAGGER_NESTED_CLIENT_ATTACHABLES -u _DAGGER_NESTED_CLIENT_ID -u TRACEPARENT \
  dagger -s run sh /tmp/probe_inner.sh
