#!/bin/sh
# Recorded-LLM live-set workload driver. Not product code.
# Run as: dagger run sh /src/handoff/live-set/scripts/recwork.sh MODE STEPS [INTERVAL]
# Session A = recwork_inner.sh, an independent top-level session (cwd = a tiny
# Go project, its currentWorkspace). Takes a live-set checkpoint every
# INTERVAL seconds while the recorded loop runs and one at the end (A open).
# Then the rotation experiment: session B (holdleaf.sh) loads the final LLM
# by handle; A closes (B holds L1); then B closes. Heap (after forced GC) and
# surviving results are sampled at each stage.
set -u
MODE=${1:-floor}; STEPS=${2:-200}; INTERVAL=${3:-45}
HERE=$(cd "$(dirname "$0")" && pwd)
DBG=http://dagger-engine:6060
D=$(mktemp -d /tmp/recwork.XXXXXX) || exit 1
printf 'RESULT_DIR=%s\n' "$D"
P=$D/proj; mkdir -p "$P" || exit 1
trap 'touch "$D/stop" "$D/stopB"' EXIT
cat > $P/go.mod <<'EOF'
module example.com/proj

go 1.22
EOF
cat > $P/proj.go <<'EOF'
package proj

func Add(a, b int) int { return a + b }
EOF
cat > $P/proj_test.go <<'EOF'
package proj

import "testing"

func TestAdd(t *testing.T) {
	if Add(2, 3) != 5 {
		t.Fatal("bad")
	}
}
EOF
(cd $P && git init -q .)  # without a repo, currentWorkspace's directory("/") is empty
OWN="env -u DAGGER_SESSION_PORT -u DAGGER_SESSION_TOKEN -u _DAGGER_NESTED_CLIENT_ATTACHABLES -u _DAGGER_NESTED_CLIENT_ID -u TRACEPARENT"

heap() { curl -sS "$DBG/debug/pprof/heap?gc=1" -o /dev/null; curl -sS "$DBG/debug/vars" | jq -c '(.memstats.HeapAlloc/1048576*10|round/10)'; }
records() { curl -sS "$DBG/debug/client-lifecycle" | jq -c '.records'; }
analyze() { # LABEL [withids]
  curl -sS "$DBG/debug/agents" -o $D/agents.json
  curl -sS "$DBG/debug/dagql/cache" | jq -c -f "$HERE/compact.jq" > $D/c.json
  H=$(heap); LC=$(records)
  jq -n --slurpfile c $D/c.json --slurpfile a $D/agents.json --arg session "${SESS:-}" --arg roots "${ROOT:-}" --arg label "$1" \
    --arg withids "${2:-}" --arg since "${SINCE:-}" -f "$HERE/analyze.jq" > $D/$1.json
  echo "CP $1 heap_mb=$H records=$LC $(jq -c '{session, S, L1, L2, L2p, L2r, X, Xp, Xf, Sp: .S_persisted_edge, steps: .llm_fields.withResponse, tr: .llm_fields.withToolResult, ws: .llm_fields.withWorkspace, tools: .llm_fields.withTools, lasts, sr: .state_root_types}' $D/$1.json)"
  echo "FR $1 $(jq -c '.frac' $D/$1.json)"
  echo "KB $1 $(jq -c '.bytes | map_values({n, kb: .est_struct_kb, pl: .payload})' $D/$1.json)"
}
survivors() { # LABEL: which of end's sets are still in the cache
  curl -sS "$DBG/debug/dagql/cache" | jq -c -f "$HERE/compact.jq" > $D/after.json
  jq -n --slurpfile e $D/end.json --slurpfile a $D/after.json '
    ($a[0].r | map({(.i|tostring): true}) | add // {}) as $alive
    | $e[0].sets as $s
    | def split($ids): {n: ($ids|length), alive: ($ids | map(select($alive[tostring])) | length)};
    {engine_results: ($a[0].r|length), sessions: [$a[0].sess[] | {s, n: (.ids|length)}],
     S: split($s.S), L1: split($s.L1), L2: split($s.L2), Xp: split($s.Xp), Xf: split($s.Xf)}' | tr -d '\n' | sed "s/^/SURVIVE $1 /"; echo
}
gone() { i=0; while curl -sS $DBG/debug/client-lifecycle | grep -q "\"session_id\": \"$1\"" && [ $i -lt 300 ]; do sleep 0.2; i=$((i+1)); done; }

echo "BASE heap_mb=$(heap) records=$(records) engine_results=$(curl -sS "$DBG/debug/dagql/egraph" | jq '.results|length')"
SINCE=$(curl -sS "$DBG/debug/dagql/egraph" | jq '[.results[].shared_result_id] | max // 0')
cd $P
$OWN SINCE=$SINCE MODE=$MODE STEPS=$STEPS TAG="$MODE$(date +%s)" D=$D dagger -s run sh "$HERE/recwork_inner.sh" > $D/inner.log 2>&1 &
IPID=$!
i=0; while [ ! -e $D/started ] && [ $i -lt 1500 ] && kill -0 $IPID 2>/dev/null; do sleep 0.2; i=$((i+1)); done
grep '^\[inner\]' $D/inner.log | cut -c1-400
[ -e $D/started ] || { tail -20 $D/inner.log | cut -c1-300; echo "inner failed"; exit 1; }
T0=$(date +%s); n=0
while [ ! -e $D/done ]; do
  if ! kill -0 $IPID 2>/dev/null; then tail -c 1500 $D/inner.log; exit 1; fi
  if [ "${GATED:-0}" = 1 ]; then sleep 1; continue; fi
  sleep "$INTERVAL"; [ -e $D/done ] && break
  n=$((n+1)); analyze "cp$n"; echo "   t=$(( $(date +%s) - T0 ))s"
done
echo "loop finished after $(( $(date +%s) - T0 ))s"
grep '^\[inner\] loop' $D/inner.log | cut -c1-300
if [ "${GATED:-0}" = 1 ]; then
  cp "$D/sample/out" "$D/end.json" || exit 1
else
  ROOT=$(base64 -d < "$D/leaf.id" | od -An -v -tu1 | awk 'NR==1{s=1;for(i=4;i<=NF;i++){v+=($i%128)*s;s*=128;if($i<128)break}print v}')
  SESS=$(curl -fsS "$DBG/debug/dagql/cache" | jq -er --argjson n "$ROOT" '.session_results[] | select(.shared_result_ids | index($n)) | .session_id') || exit 1
  analyze end 1
fi
echo "NEW $(jq -c '.new' $D/end.json)"
for s in S L1 X Xp Xf; do echo "NEWBYTES_$s $(jq -c --arg s $s '.new_bytes[$s] | {n, kb: .est_struct_kb, pl: .payload}' $D/end.json)"; done
for s in L1 L2 Xp Xf; do echo "NEWTYPE_$s $(jq -c --arg s $s '.new_by_type[$s][0:16] | map("\(.t)=\(.n)") | join(" ")' $D/end.json)"; done
for s in L1 Xp Xf; do echo "NEWLAB_$s $(jq -c --arg s $s '.new_labels[$s] | map("\(.l)=\(.n)") | join(" ")' $D/end.json)"; done
SESS=$(jq -r .session $D/end.json)
[ -s $D/leaf.id ] || { echo "no leaf id"; touch $D/stop; wait $IPID; exit 1; }
# --- rotation: B loads the leaf by handle
$OWN D=$D dagger -s run sh "$HERE/holdleaf.sh" > $D/b.log 2>&1 &
BPID=$!
i=0; while [ ! -e $D/readyB ] && [ $i -lt 600 ] && kill -0 $BPID 2>/dev/null; do sleep 0.2; i=$((i+1)); done
[ -e "$D/readyB" ] || { echo 'B did not verify leaf; aborting' >&2; exit 1; }
cut -c1-200 $D/b.log | grep '\[B\]'
echo "A+B heap_mb=$(heap) records=$(records)"
touch $D/stop; wait $IPID; gone "$SESS"; sleep 30
echo "B_ONLY+30s heap_mb=$(heap) records=$(records)"
survivors B_ONLY
sleep 60
echo "B_ONLY+90s heap_mb=$(heap)"
SESSB=$(curl -sS "$DBG/debug/dagql/cache" | jq -r '[.session_results[] | {s: .session_id, n: (.shared_result_ids|length)}] | max_by(.n) | .s')
touch $D/stopB; wait $BPID; gone "$SESSB"; sleep 30
echo "NONE+30s heap_mb=$(heap) records=$(records)"
survivors NONE
sleep 60
echo "NONE+90s heap_mb=$(heap)"
