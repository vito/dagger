#!/bin/sh
# Live-set checkpoint against the engine-lab engine.
# Run as: dagger run sh /src/handoff/live-set/scripts/checkpoint.sh LABEL [SESSION] [ROOTS]
# (the `dagger run` session itself owns ~0 results; the target session is the
#  one holding agent runtimes, else SESSION, else the largest session.)
set -eu
set -o pipefail # engine-lab's BusyBox ash
LABEL=${1:-cp}
SESSION=${2:-}
ROOTS=${3:-}
DBG=${DBG:-http://dagger-engine:6060}
HERE=$(dirname "$0")
D=/tmp/liveset; mkdir -p $D
curl -fsS "$DBG/debug/agents" -o $D/agents.json
curl -fsS "$DBG/debug/dagql/cache" | jq -c -f "$HERE/compact.jq" > $D/c.json
curl -fsS "$DBG/debug/pprof/heap?gc=1" -o /dev/null
curl -fsS "$DBG/debug/vars" | jq -c '{heap_alloc_mb: (.memstats.HeapAlloc/1048576*10|round/10), heap_objects: .memstats.HeapObjects}' > $D/vars.json
curl -fsS "$DBG/debug/client-lifecycle" | jq -c '{records, runtimes, sessions: [.sessions[] | {s: .session_id, records, runtimes}]}' > $D/lc.json
SINCE=${4:-}
jq -n --slurpfile c $D/c.json --slurpfile a $D/agents.json --arg session "$SESSION" --arg roots "$ROOTS" --arg label "$LABEL" \
  --arg bound_types "${BOUND_TYPES:-}" --arg since "$SINCE" -f "$HERE/analyze.jq" > $D/out.json
if [ -n "$SINCE" ]; then
  echo "NEW $(jq -c '.new' $D/out.json)"
  for s in S L1 X Xp Xf; do echo "NEWBYTES_$s $(jq -c --arg s $s '.new_bytes[$s]' $D/out.json)"; done
  for s in L1 L2 Xp Xf; do echo "NEWTYPE_$s $(jq -c --arg s $s '.new_by_type[$s][0:16] | map("\(.t)=\(.n)") | join(" ")' $D/out.json)"; done
  for s in L1 Xp Xf; do echo "NEWLAB_$s $(jq -c --arg s $s '.new_labels[$s] | map("\(.l)=\(.n)") | join(" ")' $D/out.json)"; done
  echo "NEWXMOD $(jq -c '.new_X_modules | map("\(.m)=\(.n)") | join(" ")' $D/out.json)"
fi
echo "VARS $(cat $D/vars.json)"
echo "LIFECYCLE $(cat $D/lc.json)"
echo "SUMMARY $(jq -c '{label, session, engine_results, S, L1, L1_outside_S, L2, L2p, L2r, X, Xp, Xf, S_persisted_edge, llm_tips_in_S, roots_not_in_S}' $D/out.json)"
echo "FRAC $(jq -c '.frac' $D/out.json)"
echo "LLMFIELDS $(jq -c '.llm_fields' $D/out.json)"
echo "AGENTS $(jq -c '.agents' $D/out.json)"
echo "STATEROOTTYPES $(jq -c '.state_root_types' $D/out.json)"
for s in S L1 L2 L2p X Xp Xf; do
  echo "BYTES_$s $(jq -c --arg s $s '.bytes[$s]' $D/out.json)"
done
for s in S L1 L2 L2p X Xp Xf; do
  echo "BYTYPE_$s $(jq -c --arg s $s '.by_type[$s][0:14] | map("\(.t)=\(.n)") | join(" ")' $D/out.json)"
done
for s in L1 L2 Xp Xf; do
  echo "TOP_$s $(jq -c --arg s $s '.top_labels[$s][0:18] | map("\(.l)=\(.n)") | join(" ")' $D/out.json)"
done
echo "XMODULES $(jq -c '.by_module_X | map("\(.m)=\(.n)") | join(" ")' $D/out.json)"
echo "SESSIONS $(jq -c '.sessions' $D/out.json)"
