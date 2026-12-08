#!/bin/sh
# proto-journal, session A: build an N-step conversation from the selectors
# LLM.step records (withResponse, withToolResult, withTools on a state change,
# withWorkspace on an edit), with per-step tool-call exhaust, then checkpoint
# it. Scratch experiment, not product code. Started by run.sh under its own
# `dagger run` (= its own engine session).
#
# Per step i:
#   exhaust  directory.withNewFile(x.txt, unique).file(x.txt).contents
#   ws_i     ws_{i-1}.withNewFile(notes/f<i>.txt)        (an agent edit)
#   c_i      c_{i-1}.withExec(echo i >> /state)          (a state-returning tool call; every CEVERY steps)
#   L        L.withResponse([TOOL_CALL]).withToolResult.withTools(c_i).withWorkspace(ws_i)
# At each milestone k in MILESTONES: checkpoint the leaf both ways, open both
# checkpoints, and report the dependency closures (M1) and message equality.
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
D=${D:-/tmp/pj}
STEPS=${STEPS:-10}
MILESTONES=${MILESTONES:-$STEPS}
CEVERY=${CEVERY:-1}
TAG=${TAG:-pj}
say() { echo "[A] $*"; }
mkdir -p "$D"

# The recording a further step on the reopened conversation replays: the N
# steps, the final reply, then a continuation (prompt "continue" -> a tool
# call on the bound container -> "continued").
TOOL=${TOOL:-withExec}
jq -cn --arg tag "$TAG" --argjson n "$STEPS" --arg tool "$TOOL" '
  [ {role:"USER", content:[{kind:"TEXT", text:("run " + $tag)}]} ]
  + [ range(1; $n + 1) as $i | (
      {role:"ASSISTANT", content:[{kind:"TOOL_CALL", callId:("c\($i)"), toolName:"withExec", arguments:"{}"}]},
      {role:"USER", content:[{kind:"TOOL_RESULT", callId:("c\($i)"), text:("ok \($i)")}]}) ]
  + [ {role:"ASSISTANT", content:[{kind:"TEXT", text:"done"}]},
      {role:"USER", content:[{kind:"TEXT", text:"continue"}]},
      {role:"ASSISTANT", content:[{kind:"TOOL_CALL", callId:"k1", toolName:$tool, arguments:({args:["sh","-c","echo continued >> /state"]}|tojson)}]},
      {role:"USER", content:[{kind:"TOOL_RESULT", callId:"k1", text:"x"}]},
      {role:"ASSISTANT", content:[{kind:"TOOL_CALL", callId:"k2", toolName:"stdout", arguments:"{}"}]},
      {role:"USER", content:[{kind:"TOOL_RESULT", callId:"k2", text:"x"}]},
      {role:"ASSISTANT", content:[{kind:"TOOL_CALL", callId:"k3", toolName:$tool, arguments:({args:["sh","-c","wc -l < /state; tail -n 2 /state"]}|tojson)}]},
      {role:"USER", content:[{kind:"TOOL_RESULT", callId:"k3", text:"x"}]},
      {role:"ASSISTANT", content:[{kind:"TOOL_CALL", callId:"k4", toolName:"stdout", arguments:"{}"}]},
      {role:"USER", content:[{kind:"TOOL_RESULT", callId:"k4", text:"x"}]},
      {role:"ASSISTANT", content:[{kind:"TEXT", text:"continued"}]} ]' | base64 | tr -d '\n' >"$D/recording.b64"
# (via stdin: a long recording exceeds the 128 KiB per-argument limit)
jq -Rs '{m: ("recording/" + rtrimstr("\n"))}' <"$D/recording.b64" >"$D/model.json"

T0=$(now_ms)
R=$(gq '{ directory { withNewFile(path:"README.md", contents:"base") { asWorkspace { id } } } }')
WS=$(echo "$R" | jq -r '.data.directory.withNewFile.asWorkspace.id')
R=$(gq "{ container { from(address:\"alpine:3.22\") { withEnvVariable(name:\"PJ\", value:\"$TAG\") { withExec(args:[\"sh\",\"-c\",\"echo 0 > /state\"]) { sync } } } } }")
C=$(echo "$R" | jq -r '.data.container.from.withEnvVariable.withExec.sync')
[ "$WS" != null ] && [ "$C" != null ] || { say "setup failed: $R"; exit 1; }
R=$(gqf "query(\$m: String!) { llm(model: \$m) { withWorkspace(workspace:\"$WS\") { withTools(object:\"$C\") { withPrompt(prompt:\"run $TAG\") { id } } } } }" "$D/model.json")
L=$(echo "$R" | jq -r '.data.llm.withWorkspace.withTools.withPrompt.id')
[ "$L" != null ] || { say "llm failed: $R"; exit 1; }

: >"$D/m1.txt"
i=0
while [ $i -lt "$STEPS" ]; do
  i=$((i + 1))
  CQ=""
  if [ $((i % CEVERY)) -eq 0 ]; then
    CQ="c: node(id:\"$C\") { ... on Container { withExec(args:[\"sh\",\"-c\",\"echo $i >> /state\"]) { sync } } }"
  fi
  R=$(gq "{ ex: directory { withNewFile(path:\"x.txt\", contents:\"$TAG-$i\") { file(path:\"x.txt\") { contents } } }
           ws: node(id:\"$WS\") { ... on Workspace { withNewFile(path:\"notes/f$i.txt\", contents:\"step $i\") { id } } }
           $CQ }")
  NWS=$(echo "$R" | jq -r '.data.ws.withNewFile.id')
  [ "$NWS" != null ] || { say "step $i state failed: $(echo "$R" | cut -c1-400)"; exit 1; }
  WS=$NWS
  TOOLS=""
  if [ -n "$CQ" ]; then
    C=$(echo "$R" | jq -r '.data.c.withExec.sync')
    TOOLS="withTools(object:\"$C\") {"
  fi
  CLOSE=""; [ -n "$TOOLS" ] && CLOSE="}"
  R=$(gq "{ node(id:\"$L\") { ... on LLM { withResponse(content:[{kind:TOOL_CALL,callId:\"c$i\",toolName:\"withExec\",arguments:\"{}\"}]) { withToolResult(callId:\"c$i\", content:\"ok $i\", errored:false) { $TOOLS withWorkspace(workspace:\"$WS\") { id } $CLOSE } } } } }")
  if [ -n "$TOOLS" ]; then
    NL=$(echo "$R" | jq -r '.data.node.withResponse.withToolResult.withTools.withWorkspace.id')
  else
    NL=$(echo "$R" | jq -r '.data.node.withResponse.withToolResult.withWorkspace.id')
  fi
  [ "$NL" != null ] || { say "step $i llm failed: $(echo "$R" | cut -c1-400)"; exit 1; }
  L=$NL
  if [ "$i" -eq "$STEPS" ]; then
    R=$(gq "{ node(id:\"$L\") { ... on LLM { withResponse(content:[{kind:TEXT,text:\"done\"}]) { id } } } }")
    L=$(echo "$R" | jq -r '.data.node.withResponse.id')
  fi
  if [ -n "${JOURNAL:-}" ] && { [ $((i % ${JEVERY:-1})) -eq 0 ] || [ "$i" -eq "$STEPS" ]; }; then
    t=$(now_ms)
    R=$(gq "{ node(id:\"$L\") { ... on LLM { __journal(handle:\"$JOURNAL\") } } }")
    J=$(echo "$R" | jq -r '.data.node.__journal')
    [ "$J" != null ] || { say "journal $i failed: $(echo "$R" | cut -c1-500)"; exit 1; }
    case " ${JREPORT:-} " in *" $i "*) say "journal step $i ms=$(( $(now_ms) - t )) $(echo "$J" | jq -c 'del(.anchor)')" ;; esac
    echo "$J" >"$D/journal.last"
  fi
  case " $MILESTONES " in *" $i "*) ;; *) continue ;; esac

  # ---- milestone: checkpoint + open, both variants (M1)
  say "milestone $i built in $(( $(now_ms) - T0 )) ms"
  for v in a b; do
    rem=false; [ $v = b ] && rem=true
    t=$(now_ms)
    gq "{ node(id:\"$L\") { ... on LLM { __checkpoint(rematerialize:$rem) } } }" | jq '{cp: .data.node.__checkpoint, err: .errors}' >"$D/cp$v.$i.json"
    tw=$(( $(now_ms) - t ))
    if [ "$(jq -r .cp "$D/cp$v.$i.json")" = null ]; then say "checkpoint $v failed: $(jq -c .err "$D/cp$v.$i.json" | cut -c1-600)"; exit 1; fi
    t=$(now_ms)
    R=$(gqf 'query($cp: String!) { __llmFromCheckpoint(checkpoint: $cp) { id } }' "$D/cp$v.$i.json")
    to=$(( $(now_ms) - t ))
    RID=$(echo "$R" | jq -r '.data.__llmFromCheckpoint.id')
    [ "$RID" != null ] || { say "open $v failed: $(echo "$R" | cut -c1-600)"; exit 1; }
    echo "$RID" >"$D/r$v.$i.id"
    say "checkpoint($v) step $i: write ${tw}ms open ${to}ms bytes=$(jq -r .cp "$D/cp$v.$i.json" | wc -c) notes=$(jq -r .cp "$D/cp$v.$i.json" | jq -c '.notes // []')"
  done
  # message equality (M4 part 1)
  HL=$(gq "{ node(id:\"$L\") { ... on LLM { $MSGQ } } }" | jq -c .data.node | sha256sum | cut -c1-16)
  HA=$(gq "{ node(id:\"$(cat "$D/ra.$i.id")\") { ... on LLM { $MSGQ } } }" | jq -c .data.node | sha256sum | cut -c1-16)
  HB=$(gq "{ node(id:\"$(cat "$D/rb.$i.id")\") { ... on LLM { $MSGQ } } }" | jq -c .data.node | sha256sum | cut -c1-16)
  NM=$(gq "{ node(id:\"$L\") { ... on LLM { messages { role } } } }" | jq '.data.node.messages | length')
  say "messages step $i: n=$NM leaf=$HL reopened_a=$HA reopened_b=$HB"
  snap "$D/m1.$i.json"
  LR=$(rid "$L"); AR=$(rid "$(cat "$D/ra.$i.id")"); BR=$(rid "$(cat "$D/rb.$i.id")")
  echo "M1 steps=$i leaf    $(closure_by_type "$D/m1.$i.json" "$LR")" | tee -a "$D/m1.txt"
  echo "M1 steps=$i reopenA $(closure_by_type "$D/m1.$i.json" "$AR")" | tee -a "$D/m1.txt"
  echo "M1 steps=$i reopenB $(closure_by_type "$D/m1.$i.json" "$BR")" | tee -a "$D/m1.txt"
  echo "M1 steps=$i state-now(ws_i+c_i) $(closure_by_type "$D/m1.$i.json" "$(rid "$WS")" "$(rid "$C")")" | tee -a "$D/m1.txt"
  rm -f "$D/m1.$i.json"
done

R=$(gq "{ node(id:\"$L\") { ... on LLM { spawn(name:\"pj\") } } }")
AG=$(echo "$R" | jq -r '.data.node.spawn')
H=$(gq "{ node(id:\"$AG\") { ... on Agent { handle } } }" | jq -r '.data.node.handle')
RECIPE=$(gq "{ node(id:\"$L\") { ... on LLM { __recipe } } }" | jq -r '.data.node.__recipe')
echo "$RECIPE" >"$D/recipe.id"
HL=$(gq "{ node(id:\"$L\") { ... on LLM { $MSGQ } } }" | jq -c .data.node | sha256sum | cut -c1-16)
jq -n --arg leaf "$L" --arg handle "$H" --arg ws "$WS" --arg c "$C" --arg hl "$HL" --arg n "$STEPS" \
  '{leaf:$leaf, handle:$handle, ws:$ws, c:$c, msgHash:$hl, steps:$n}' >"$D/ids.json"
say "built $STEPS steps in $(( $(now_ms) - T0 )) ms; recipe bytes=${#RECIPE}; handle=$H"
touch "$D/ready"
while [ ! -e "$D/stop" ]; do sleep 0.2; done
say "stopping"
