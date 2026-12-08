#!/bin/sh
# Recorded-LLM agent session (one engine session of its own, cwd = its
# workspace). Started by recwork.sh. Not product code.
#   MODE=floor  memory-evidence's floor: llm.withPrompt.loop, every step one
#               DangEval making directory.withNewFile -> file -> contents.
#   MODE=heavy  llm.withWorkspace(currentWorkspace).withTools(goCli).withPrompt
#               .loop, every step one DangEval that (a) writes a new Workspace
#               version (ws = ws.withNewFile), (b) calls the go-cli module's
#               go(ws, ["test","./..."]) (module function call: a Changeset,
#               a withExec of `go test` in golang:1.27), (c) runs an alpine
#               withExec and reads its stdout.
set -u
MODE=${MODE:-floor}; STEPS=${STEPS:-200}; TAG=${TAG:-w}
D=${D:-/tmp/recwork}
URL="http://127.0.0.1:${DAGGER_SESSION_PORT}/query"
gq() { jq -n --arg q "$1" '{query:$q}' > $D/q.json; curl -sS -u "${DAGGER_SESSION_TOKEN}:" -H 'Content-Type: application/json' "$URL" -d @$D/q.json; }

if [ "$MODE" = heavy ]; then
  R=$(gq '{ moduleSource(refString: "/src/.dagger/modules/go-cli") { asModule { serve } } }'); echo "[inner] serve: $(echo "$R" | cut -c1-300)"
  R=$(gq '{ currentWorkspace { id } goCli { id } }'); echo "[inner] ids: $(echo "$R" | cut -c1-300)"
  WS=$(echo "$R" | jq -r .data.currentWorkspace.id); GC=$(echo "$R" | jq -r .data.goCli.id)
  SNIP='let w2 = ws.withNewFile("notes/n@I@.txt", "step @T@ @I@")
let ch = goCli.go(w2, ["test", "./..."])
let out = container.from("alpine:3.22").withExec(["sh", "-c", "echo @T@-@I@; ls /etc | wc -l"]).stdout
ws = w2
[out] + ch.addedPaths'
else
  SNIP='directory.withNewFile("f.txt", "@T@-@I@-0").file("f.txt").contents'
fi

jq -cn --arg tag "$TAG" --argjson n "$STEPS" --arg snip "$SNIP" '
  [ {role: "USER", content: [{kind: "TEXT", text: ("run " + $tag)}]} ]
  + [ range(0; $n) as $i | (
      {role: "ASSISTANT", content: [{kind: "TOOL_CALL", callId: ("c" + ($i | tostring)), toolName: "DangEval",
        arguments: ({source: ($snip | gsub("@I@"; ($i|tostring)) | gsub("@T@"; $tag))} | tojson)}]},
      {role: "USER", content: [{kind: "TOOL_RESULT", callId: ("c" + ($i | tostring)), text: "x"}]}
    ) ]
  + [ {role: "ASSISTANT", content: [{kind: "TEXT", text: "done"}]} ]' > $D/rec.json
echo "[inner] first snippet: $(jq -r '.[1].content[0].arguments' $D/rec.json | cut -c1-400)"
# (model string via a file: it exceeds the 128 KiB single-argv limit)
{ printf 'recording/'; base64 < $D/rec.json | tr -d '\n'; } > $D/model.txt
echo "[inner] model string: $(wc -c < $D/model.txt) bytes"
if [ "$MODE" = heavy ]; then
  Q='query($m: String!, $p: String!, $ws: ID!, $gc: ID!) { llm(model: $m) { withWorkspace(workspace: $ws) { withTools(object: $gc) { withPrompt(prompt: $p) { loop { id lastReply } } } } } }'
  jq -n --arg q "$Q" --rawfile m $D/model.txt --arg p "run $TAG" --arg ws "$WS" --arg gc "$GC" '{query:$q, variables:{m:$m, p:$p, ws:$ws, gc:$gc}}' > $D/loop.json
else
  Q='query($m: String!, $p: String!) { llm(model: $m) { withPrompt(prompt: $p) { loop { id lastReply } } } }'
  jq -n --arg q "$Q" --rawfile m $D/model.txt --arg p "run $TAG" '{query:$q, variables:{m:$m, p:$p}}' > $D/loop.json
fi
touch $D/started
if [ "${GATED:-0}" = 1 ]; then
  # Stop exactly at step boundaries. A public step returns the committed LLM
  # handle; the observer only reads debug HTTP (no DAG queries to inspect it).
  HERE=$(dirname "$0")
  jq '.query |= sub("loop \\{ id lastReply \\}"; "id")' $D/loop.json > $D/q.json
  curl -fsS -u "${DAGGER_SESSION_TOKEN}:" -H 'Content-Type: application/json' "$URL" -d @$D/q.json > $D/o.json || exit 1
  L=$(jq -er '.. | objects | .id? // empty' $D/o.json) || exit 1
  k=0
  while :; do
    rid=$(printf %s "$L" | base64 -d | od -An -v -tu1 | awk 'NR==1 {s=1;for(i=4;i<=NF;i++){v+=($i%128)*s;s*=128;if($i<128)break}print v}')
    DBG=http://dagger-engine:6060; T=$D/sample; mkdir -p $T
    curl -fsS "$DBG/debug/dagql/cache" -o $T/raw && jq -c -f "$HERE/compact.jq" $T/raw > $T/c || exit 1
    sid=$(jq -er --argjson n "$rid" '.sess[] | select(.ids | index($n)) | .s' $T/c) || exit 1
    echo '[]' > $T/a
    jq -n --slurpfile c $T/c --slurpfile a $T/a --arg session "$sid" --arg roots "$rid" --arg label "$k" --arg since "${SINCE:-}" --arg withids 1 --arg bound_types 'Workspace,GoCli' -f "$HERE/analyze.jq" > $T/out || exit 1
    h=$(curl -fsS "$DBG/debug/gc" -o /dev/null && curl -fsS "$DBG/debug/vars" | jq '.memstats.HeapAlloc') || exit 1
    lc=$(curl -fsS "$DBG/debug/client-lifecycle" | jq -er --arg s "$sid" '.sessions[]|select(.session_id==$s)|.records') || exit 1
    jq -c --argjson h "$h" --argjson lc "$lc" '{k:.label, heap:$h, rec:$lc, lasts, state_roots, S,L1,L2,L2p,L2r,X,Xp,Xf,frac,structKiB:(.bytes|map_values(.est_struct_kb))}' $T/out >> $D/rows
    if [ $k -eq $((STEPS+1)) ]; then
      jq -c '.by_type | map_values(map("\(.t)=\(.n)")|join(" "))' $T/out > $D/finaltypes
      jq -c '.top_labels | {Xp,Xf}' $T/out > $D/finalfields
      break
    fi
    chunk=$((STEPS-k)); [ $chunk -gt 25 ] && chunk=25; [ $chunk -eq 0 ] && chunk=1
    inside='id'; [ $k -eq "$STEPS" ] && inside='id lastReply'
    j=0; while [ $j -lt $chunk ]; do inside="step { $inside }"; j=$((j+1)); done
    gq "{ node(id:\"$L\") { ... on LLM { $inside } } }" > $D/loop.out
    L=$(jq -er '.. | objects | .id? // empty' $D/loop.out) || { cut -c1-300 $D/loop.out; exit 1; }
    k=$((k+chunk))
  done
  jq -e '.. | objects | select(.lastReply? == "done")' $D/loop.out >/dev/null || exit 1
else
curl -sS -u "${DAGGER_SESSION_TOKEN}:" -H 'Content-Type: application/json' "$URL" -d @$D/loop.json > $D/loop.out
fi
echo "[inner] loop: $(cut -c1-600 $D/loop.out)"
jq -r '.. | objects | select(has("lastReply")) | .id' $D/loop.out | head -1 > $D/leaf.id
touch $D/done
while [ ! -e $D/stop ]; do sleep 0.5; done
echo "[inner] stopping"
