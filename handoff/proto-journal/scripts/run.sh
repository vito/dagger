#!/bin/sh
# proto-journal driver = session B. Scratch experiment, not product code.
# Run against the engine-lab engine:
#   dagger run sh /src/handoff/proto-journal/scripts/run.sh
# env: VARIANT=leaf|a|b (what B holds), STEPS, MILESTONES, CEVERY, TOOL.
# 1. prune + baseline heap; 2. session A builds the conversation (build.sh,
# which also prints M1); 3. B opens/loads X per VARIANT (M3 timing) and
# spawns the agent under A's handle; 4. A ends; counts + heap (M2);
# 5. M4 smoke on X; 6. recipe replay timing (M3, last: it adds results).
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
export D=/tmp/pj
rm -rf "$D"; mkdir -p "$D"
VARIANT=${VARIANT:-a}
export STEPS=${STEPS:-10} MILESTONES=${MILESTONES:-${STEPS:-10}} CEVERY=${CEVERY:-1} TOOL=${TOOL:-withExec} TAG=${TAG:-pj$$}
own="env -u DAGGER_SESSION_PORT -u DAGGER_SESSION_TOKEN -u _DAGGER_NESTED_CLIENT_ATTACHABLES -u _DAGGER_NESTED_CLIENT_ID -u TRACEPARENT -u TRACESTATE"
for v in $(env | sed -n 's/^\(OTEL_[A-Za-z0-9_]*\)=.*/\1/p'); do own="$own -u $v"; done

echo "== prune + baseline"
echo '{ engine { localCache { prune } } }' | $own dagger api query --no-load-module >/dev/null 2>&1 || echo "prune failed"
sleep 5
snap "$D/s0.json"; echo "S0 $(session_counts "$D/s0.json")"
echo "HEAP h0 $(heap)"

echo "== session A: STEPS=$STEPS MILESTONES=$MILESTONES CEVERY=$CEVERY"
$own dagger -s run sh "$HERE/build.sh" >"$D/a.log" 2>&1 &
APID=$!
i=0; while [ ! -e "$D/ready" ] && kill -0 $APID 2>/dev/null; do sleep 1; i=$((i+1)); done
grep '^\[A\]\|^M1' "$D/a.log" | cut -c1-600
[ -e "$D/ready" ] || { echo "session A failed"; tail -n 30 "$D/a.log" | cut -c1-400; exit 1; }
LEAF=$(jq -r .leaf "$D/ids.json"); H=$(jq -r .handle "$D/ids.json"); HL=$(jq -r .msgHash "$D/ids.json")

echo "== B takes X (VARIANT=$VARIANT)"
snap "$D/s1pre.json"
SESS_A=$(jq -r --argjson l "$(rid "$LEAF")" '.session_results[] | select(.shared_result_ids | index($l)) | .session_id' "$D/s1pre.json" | head -n1)
echo "HEAP h1_A_live_before_B $(heap)"
# An equivalent JSON string with trailing whitespace has a distinct call key:
# avoid the warm root created in A during the M1 comparison.
if [ "${COLD_OPEN:-0}" = 1 ] && [ "$VARIANT" != leaf ]; then
  jq '.cp += " "' "$D/cp$VARIANT.$STEPS.json" > "$D/unseen.json"
  cp "$D/unseen.json" "$D/cp$VARIANT.$STEPS.json"
fi
t=$(now_ms)
case $VARIANT in
leaf)
  X=$(gq "{ node(id:\"$LEAF\") { ... on LLM { id } } }" | jq -r .data.node.id) ;;
a|b)
  R=$(gqf 'query($cp: String!) { __llmFromCheckpoint(checkpoint: $cp) { id } }' "$D/cp$VARIANT.$STEPS.json")
  X=$(echo "$R" | jq -r .data.__llmFromCheckpoint.id) ;;
esac
echo "M3 open_in_B variant=$VARIANT ms=$(( $(now_ms) - t )) X=$(echo "$X" | cut -c1-40)"
[ "$X" != null ] || { echo "B failed to take X"; touch "$D/stop"; exit 1; }
R=$(gq "{ node(id:\"$X\") { ... on LLM { spawn(handle:\"$H\", name:\"pj\") } } }")
AGB=$(echo "$R" | jq -r .data.node.spawn)
echo "spawned in B: $(echo "$R" | cut -c1-200)"
snap "$D/s1.json"; echo "S1 $(session_counts "$D/s1.json")"
echo "M3 created_by_open+spawn $(new_by_type "$D/s1pre.json" "$D/s1.json")"
echo "HEAP h1_A_live_B_holds_X $(heap)"

echo "== end session A"
touch "$D/stop"; wait $APID; echo "A exited rc=$?"
i=0; while curl -sS "$DEBUG/debug/client-lifecycle" | grep -q "\"session_id\": \"$SESS_A\"" && [ $i -lt 150 ]; do sleep 0.2; i=$((i+1)); done
sleep 15
snap "$D/s2.json"; echo "S2 $(session_counts "$D/s2.json")"
echo "HEAP h2_A_ended_15s $(heap)"
XR=$(rid "$X")
echo "M2 variant=$VARIANT closure(X) $(closure_by_type "$D/s2.json" "$XR")"
BOWN=$(jq -r --arg a "$SESS_A" '[.session_results[] | select(.session_id != $a) | .shared_result_ids[]] | unique | length' "$D/s2.json")
echo "M2 variant=$VARIANT engine_results=$(jq '.results|length' "$D/s2.json") persisted=$(jq '[.results[]|select(.has_persisted_edge)]|length' "$D/s2.json") B_owned=$BOWN"
jq -r '.results | group_by(.type_name) | map("\(.[0].type_name)=\(length)") | join(" ")' "$D/s2.json" | sed 's/^/M2 engine_by_type /'
jq -r --arg a "$SESS_A" '([.session_results[] | select(.session_id != $a) | .shared_result_ids[]] | map({(tostring): true}) | add // {}) as $B
  | [.results[] | select($B[.shared_result_id|tostring])] | group_by(.type_name) | map("\(.[0].type_name)=\(length)") | join(" ")' "$D/s2.json" | sed 's/^/M2 B_owned_by_type /'
echo "== prune (cuts persisted edges outside every live session's closure)"
echo '{ engine { localCache { prune } } }' | $own dagger api query --no-load-module >/dev/null 2>&1 || echo "prune failed"
sleep 5
snap "$D/s2p.json"; echo "S2p $(session_counts "$D/s2p.json")"
echo "HEAP h2p_after_prune $(heap)"
sleep "${EXTRA_SETTLE:-75}"
echo "HEAP h2p_after_extra_${EXTRA_SETTLE:-75}s $(heap)"
jq -r '.results | group_by(.type_name) | map("\(.[0].type_name)=\(length)") | join(" ")' "$D/s2p.json" | sed 's/^/M2 after_prune_engine_by_type /'

echo "== M4 smoke on X (A gone)"
HX=$(gq "{ node(id:\"$X\") { ... on LLM { $MSGQ } } }" | jq -c .data.node | sha256sum | cut -c1-16)
echo "M4 messages_equal=$([ "$HX" = "$HL" ] && echo yes || echo NO) leaf=$HL X=$HX"
echo "M4 workspace_read $(gq "{ node(id:\"$X\") { ... on LLM { workspace { file(path:\"notes/f$STEPS.txt\") { contents } } } } }" | jq -c '.data.node.workspace.file.contents // .errors' | cut -c1-300)"
echo "M4 agent_in_B $(gq "{ __agentReference(handle:\"$H\") { name state snapshot { lastReply } } }" | jq -c '.data // .errors' | cut -c1-300)"
t=$(now_ms)
R=$(gq "{ node(id:\"$X\") { ... on LLM { withPrompt(prompt:\"continue\") { loop { lastReply id } } } } }")
echo "M4 further_step ms=$(( $(now_ms) - t )) $(echo "$R" | jq -c '{reply: .data.node.withPrompt.loop.lastReply, err: (.errors // null | tostring | .[0:600])}')"
snap "$D/s3.json"; echo "S3 after_step $(session_counts "$D/s3.json")"
Y=$(echo "$R" | jq -r .data.node.withPrompt.loop.id)
echo "M4 tool_results $(gq "{ node(id:\"$Y\") { ... on LLM { messages { role content { kind text } } } } }" | jq -c '[.data.node.messages[-9:][] | select(.role=="USER") | .content[] | .text]' | cut -c1-400)"

echo "== M3 recipe replay in B (A gone; LLM results collected, persisted ones may hit)"
jq -Rs '{id: rtrimstr("\n")}' <"$D/recipe.id" >"$D/recipe.json"
t=$(now_ms)
R=$(gqf 'query($id: ID!) { node(id: $id) { ... on LLM { lastReply } } }' "$D/recipe.json")
echo "M3 recipe_replay ms=$(( $(now_ms) - t )) recipe_bytes=$(wc -c <"$D/recipe.id") $(echo "$R" | jq -c '{reply: .data.node.lastReply, err: (.errors // null | tostring | .[0:300])}')"
snap "$D/s4.json"; echo "S4 after_replay $(session_counts "$D/s4.json")"
echo "M3 created_by_replay $(new_by_type "$D/s3.json" "$D/s4.json")"
# the same, for the step on X (S2p..S3 includes the messages hash query)
echo "M4 created_by_step+msgquery $(new_by_type "$D/s2p.json" "$D/s3.json")"
echo "== done"
