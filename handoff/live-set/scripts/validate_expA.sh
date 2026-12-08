#!/bin/sh
# Validate the live-set closure computation on engine-session's EXP-A toy
# (expected: leaf closure = 29 results).
# Run as: dagger run sh /src/handoff/live-set/scripts/validate_expA.sh
set -eu
set -o pipefail
D=$(mktemp -d /tmp/expA.XXXXXX)
export D
trap 'touch "$D/stop"' EXIT
HERE=$(dirname "$0")
rid() { echo "$1" | base64 -d | od -An -v -tu1 | tr -s ' \n' ' ' | awk '{v=0;s=1;for(i=4;i<=NF;i++){v+=($i%128)*s;s*=128;if($i<128)break}print v}'; }
env -u DAGGER_SESSION_PORT -u DAGGER_SESSION_TOKEN -u _DAGGER_NESTED_CLIENT_ATTACHABLES -u _DAGGER_NESTED_CLIENT_ID \
  dagger -s run sh "$HERE/expA_inner.sh" > $D/a.log 2>&1 &
APID=$!
i=0; while [ ! -e $D/ready ] && [ $i -lt 900 ] && kill -0 $APID 2>/dev/null; do sleep 0.2; i=$((i+1)); done
[ -e $D/ready ] || { cut -c1-300 $D/a.log; echo "session A failed"; exit 1; }
LEAF_RID=$(rid "$(jq -r .leaf $D/ids.json)"); AGENT_RID=$(rid "$(jq -r .agent $D/ids.json)")
WS2_RID=$(rid "$(jq -r .ws2 $D/ids.json)"); C2_RID=$(rid "$(jq -r .c2 $D/ids.json)")
echo "leaf=$LEAF_RID agent=$AGENT_RID ws2=$WS2_RID c2=$C2_RID"
curl -sS http://dagger-engine:6060/debug/dagql/cache | jq -c -f "$HERE/compact.jq" > $D/c.json
SESS=$(jq -r --argjson l "$LEAF_RID" '.sess[] | select(.ids | index($l)) | .s' $D/c.json | head -1)
echo "[]" > $D/none.json
echo "-- leaf only (expect L1=29; L2 = closure(ws2,c2)+leaf = 13+1):"
jq -n --slurpfile c $D/c.json --slurpfile a $D/none.json --arg session "$SESS" --arg roots "$LEAF_RID" --arg label expA-leaf \
  -f "$HERE/analyze.jq" > "$D/measured.json"
jq -e --argjson w "$WS2_RID" --argjson c "$C2_RID" '.L1==29 and .L2==14 and ([.state_roots[].id]|sort)==([$w,$c]|sort) and (.by_type.L1|map({key:.t,value:.n})|from_entries)=={LLM:13,Workspace:6,Container:5,Directory:3,Changeset:2}' "$D/measured.json" >/dev/null
jq -c '{S,L1,L2,L2p,L2r,X,Xp,Xf,frac,state_roots,by_type:.by_type.L1}' "$D/measured.json"
echo "-- leaf + agent (/debug/agents roots):"
curl -sS http://dagger-engine:6060/debug/agents > $D/agents.json; jq -c . $D/agents.json
jq -n --slurpfile c $D/c.json --slurpfile a $D/agents.json --arg session "$SESS" --arg roots "" --arg label expA-agent \
  -f "$HERE/analyze.jq" | jq -c '{S, L1, L2, L2p, L2r, X, Xp, Xf, frac, agents, by_type_X: .by_type.X, Xp: .top_labels.Xp, Xf: .top_labels.Xf}'
touch $D/stop; wait $APID
