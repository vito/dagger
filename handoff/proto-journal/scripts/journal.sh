#!/bin/sh
# proto-journal stretch: the append-only per-agent journal on engine disk.
#   dagger run sh /src/handoff/proto-journal/scripts/journal.sh
# Session A builds STEPS steps (build.sh) and appends to the agent's journal
# every JEVERY steps (LLM.__journal, re-materialized state, anchored). This
# session holds NOTHING while A runs. A ends; then this session opens the
# journal (Query.__llmFromJournal), checks it and steps it. Then a prune, and
# a third session opens the journal again. Scratch experiment.
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
export D=/tmp/pjj
rm -rf "$D"; mkdir -p "$D"
export STEPS=${STEPS:-600} MILESTONES="" CEVERY=${CEVERY:-1} TOOL=withExec TAG=${TAG:-pjj$$}
export JOURNAL=${JOURNAL:-pjj$$} JEVERY=${JEVERY:-1} JREPORT=${JREPORT:-"1 10 100 300 600"}
own="env -u DAGGER_SESSION_PORT -u DAGGER_SESSION_TOKEN -u _DAGGER_NESTED_CLIENT_ATTACHABLES -u _DAGGER_NESTED_CLIENT_ID -u TRACEPARENT -u TRACESTATE"
for v in $(env | sed -n 's/^\(OTEL_[A-Za-z0-9_]*\)=.*/\1/p'); do own="$own -u $v"; done

echo '{ engine { localCache { prune } } }' | $own dagger api query --no-load-module >/dev/null 2>&1
sleep 5
echo "HEAP h0 $(heap)"
$own dagger -s run sh "$HERE/build.sh" >"$D/a.log" 2>&1 &
APID=$!
while [ ! -e "$D/ready" ] && kill -0 $APID 2>/dev/null; do sleep 1; done
grep '^\[A\]' "$D/a.log" | cut -c1-400
[ -e "$D/ready" ] || { echo "session A failed"; tail -n 30 "$D/a.log" | cut -c1-400; exit 1; }
HL=$(jq -r .msgHash "$D/ids.json"); H=$(jq -r .handle "$D/ids.json")
ANCHOR=$(jq -r .anchor "$D/journal.last")
snap "$D/s1.json"; echo "S1 A live, this session holds nothing: $(session_counts "$D/s1.json")"
touch "$D/stop"; wait $APID; echo "A exited rc=$?"
sleep 15
snap "$D/s2.json"; echo "S2 A ended, no session holds anything: $(session_counts "$D/s2.json")"
echo "J closure(anchor) $(closure_by_type "$D/s2.json" "$(rid "$ANCHOR")")"
jq -r '.results | group_by(.type_name) | map("\(.[0].type_name)=\(length)") | join(" ")' "$D/s2.json" | sed 's/^/J engine_by_type /'
echo "HEAP h2_A_ended $(heap)"

t=$(now_ms)
R=$(gq "{ __llmFromJournal(handle:\"$JOURNAL\") { id } }")
X=$(echo "$R" | jq -r .data.__llmFromJournal.id)
echo "J open_from_journal ms=$(( $(now_ms) - t )) path=$([ "$X" = "$ANCHOR" ] && echo anchor-handle || echo checkpoint) $(echo "$R" | jq -c 'if .errors then .errors else "ok" end' | cut -c1-300)"
HX=$(gq "{ node(id:\"$X\") { ... on LLM { $MSGQ } } }" | jq -c .data.node | sha256sum | cut -c1-16)
echo "J messages_equal=$([ "$HX" = "$HL" ] && echo yes || echo NO)"
echo "J workspace_read $(gq "{ node(id:\"$X\") { ... on LLM { workspace { file(path:\"notes/f$STEPS.txt\") { contents } } } } }" | jq -c '.data.node.workspace.file.contents // .errors' | cut -c1-200)"
echo "J respawn $(gq "{ node(id:\"$X\") { ... on LLM { spawn(handle:\"$H\", name:\"pj\") } } }" | jq -c '.data // .errors' | cut -c1-200)"
R=$(gq "{ node(id:\"$X\") { ... on LLM { withPrompt(prompt:\"continue\") { loop { lastReply id } } } } }")
echo "J further_step $(echo "$R" | jq -c '{reply: .data.node.withPrompt.loop.lastReply, err: (.errors // null | tostring | .[0:300])}')"
Y=$(echo "$R" | jq -r .data.node.withPrompt.loop.id)
echo "J tool_results $(gq "{ node(id:\"$Y\") { ... on LLM { messages { role content { kind text } } } } }" | jq -c '[.data.node.messages[-9:][] | select(.role=="USER") | .content[] | .text]' | cut -c1-300)"
# journal the continued conversation too (delta of the new turn)
echo "J append_after_step $(gq "{ node(id:\"$Y\") { ... on LLM { __journal(handle:\"$JOURNAL\") } } }" | jq -c '.data.node.__journal | fromjson | del(.anchor)' | cut -c1-300)"

echo "JOURNAL=$JOURNAL (run journal_after.sh with it once this session has ended)"
echo "== done"
