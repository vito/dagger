#!/bin/sh
# proto-journal state-kinds probe, session B. Scratch experiment.
#   dagger run sh /src/handoff/proto-journal/scripts/kinds.sh
# Session A (kinds_a.sh) builds one state object per kind and checkpoints a
# conversation bound to it, re-materialized. B opens every checkpoint, A ends,
# then B uses each re-materialized object directly and (for the module
# object) through a recorded tool-calling loop on the reopened conversation.
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
export D=/tmp/pk K=${K:-5}
rm -rf "$D"; mkdir -p "$D"
own="env -u DAGGER_SESSION_PORT -u DAGGER_SESSION_TOKEN -u _DAGGER_NESTED_CLIENT_ATTACHABLES -u _DAGGER_NESTED_CLIENT_ID -u TRACEPARENT -u TRACESTATE"
for v in $(env | sed -n 's/^\(OTEL_[A-Za-z0-9_]*\)=.*/\1/p'); do own="$own -u $v"; done
KINDS="notes secretctr svcctr cachectr livews valuews"

$own dagger -s run sh "$HERE/kinds_a.sh" >"$D/a.log" 2>&1 &
APID=$!
while [ ! -e "$D/ready" ] && kill -0 $APID 2>/dev/null; do sleep 1; done
grep '^\[A\]\|^KIND' "$D/a.log" | cut -c1-700
[ -e "$D/ready" ] || { echo "session A failed"; tail -n 30 "$D/a.log" | cut -c1-400; exit 1; }

gq '{ moduleSource(refString:"'"$HERE"'/notes") { asModule { serve } } }' >/dev/null
for k in $KINDS; do
  [ -s "$D/cp.$k.json" ] || continue
  R=$(gqf 'query($cp: String!) { __llmFromCheckpoint(checkpoint: $cp) { id } }' "$D/cp.$k.json")
  echo "$R" | jq -r '.data.__llmFromCheckpoint.id' >"$D/x.$k"
  echo "OPEN $k $(echo "$R" | jq -c 'if .errors then .errors else "ok" end' | cut -c1-400)"
  if [ $k = secretctr ] && [ "$(cat "$D/x.$k")" = null ]; then
    # re-bind the secret in B (same name + plaintext), then open again
    gq '{ setSecret(name:"pj-token", plaintext:"s3cr3t-value") { id } }' >/dev/null
    R=$(gqf 'query($cp: String!) { __llmFromCheckpoint(checkpoint: $cp) { id } }' "$D/cp.$k.json")
    echo "$R" | jq -r '.data.__llmFromCheckpoint.id' >"$D/x.$k"
    echo "OPEN $k after B's own setSecret: $(echo "$R" | jq -c 'if .errors then .errors else "ok" end' | cut -c1-400)"
  fi
  # B also loads the re-materialized ref directly (an edge of its own)
  gq "{ node(id:\"$(cat "$D/ref.$k")\") { id } }" >/dev/null
done

touch "$D/stop"; wait $APID; echo "A exited rc=$?"
sleep 15
use() { echo "USE $1 $(gq "$2" | jq -c '.data // .errors' | cut -c1-500)"; }
REF() { cat "$D/ref.$1"; }
use notes "{ node(id:\"$(REF notes)\") { ... on Notes { count tags summary next: add(text:\"inB\") { count summary } } } }"
use secretctr "{ node(id:\"$(REF secretctr)\") { ... on Container { withExec(args:[\"sh\",\"-c\",\"printf %s \\\"\$TOKEN\\\" | wc -c; tail -n1 /state\"]) { stdout } } } }"
use svcctr "{ node(id:\"$(REF svcctr)\") { ... on Container { withExec(args:[\"sh\",\"-c\",\"wget -qO- http://web; tail -n1 /state\"]) { stdout } } } }"
use cachectr "{ node(id:\"$(REF cachectr)\") { ... on Container { withExec(args:[\"sh\",\"-c\",\"wc -l < /cache/c; cat /mnt/m.txt; tail -n1 /state\"]) { stdout } } } }"
use livews "{ node(id:\"$(REF livews)\") { ... on Workspace { overlay: file(path:\"pj/live$K.txt\") { contents } } } }"
use livews-host "{ node(id:\"$(REF livews)\") { ... on Workspace { host: file(path:\"README.md\") { size } } } }"
use valuews "{ node(id:\"$(REF valuews)\") { ... on Workspace { overlay: file(path:\"pj/v$K.txt\") { contents } base: file(path:\"README.md\") { contents } } } }"
X=$(cat "$D/x.notes")
R=$(gq "{ node(id:\"$X\") { ... on LLM { withPrompt(prompt:\"go\") { loop { lastReply id } } } } }")
echo "LOOP notes $(echo "$R" | jq -c '{reply: .data.node.withPrompt.loop.lastReply, err: (.errors // null | tostring | .[0:500])}')"
Y=$(echo "$R" | jq -r .data.node.withPrompt.loop.id)
echo "LOOP notes tool_results $(gq "{ node(id:\"$Y\") { ... on LLM { messages { role content { kind text } } } } }" | jq -c '[.data.node.messages[] | select(.role=="USER") | .content[] | .text]' | cut -c1-400)"
snap "$D/end.json"
echo "END B closure(notes conversation) $(closure_by_type "$D/end.json" "$(rid "$X")")"
echo "== done"
