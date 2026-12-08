#!/bin/sh
# Copy of handoff/engine-session/scripts/expA_inner.sh (engine-session's EXP-A
# toy, session A), used to validate the live-set closure computation.
set -u
D=${D:?temporary directory from validate_expA.sh}
URL="http://127.0.0.1:${DAGGER_SESSION_PORT}/query"
gq() { curl -sS -u "${DAGGER_SESSION_TOKEN}:" -H 'Content-Type: application/json' "$URL" -d "$(jq -n --arg q "$1" '{query:$q}')"; }
say() { echo "[A] $*"; }
ALP='container { from(address:"alpine:3.22") { withEnvVariable(name:"EXP", value:"a")'

R=$(gq '{ currentWorkspace { id } }'); say "ws0 $R"; WS0=$(echo "$R" | jq -r '.data.currentWorkspace.id')
R=$(gq '{ currentWorkspace { withNewFile(path:"notes/a.txt", contents:"alpha") { id } } }'); say "ws1 $R"; WS1=$(echo "$R" | jq -r '.data.currentWorkspace.withNewFile.id')
R=$(gq '{ currentWorkspace { withNewFile(path:"notes/a.txt", contents:"alpha") { withNewFile(path:"notes/b.txt", contents:"beta") { id } } } }'); say "ws2 $R"; WS2=$(echo "$R" | jq -r '.data.currentWorkspace.withNewFile.withNewFile.id')

R=$(gq "{ $ALP { sync } } } }"); say "c0 $R"; C0=$(echo "$R" | jq -r '.data.container.from.withEnvVariable.sync')
R=$(gq "{ $ALP { withExec(args:[\"sh\",\"-c\",\"echo step1 > /state\"]) { sync } } } } }"); say "c1 $R"; C1=$(echo "$R" | jq -r '.data.container.from.withEnvVariable.withExec.sync')
R=$(gq "{ $ALP { withExec(args:[\"sh\",\"-c\",\"echo step1 > /state\"]) { withExec(args:[\"sh\",\"-c\",\"echo step2 >> /state\"]) { sync } } } } } }"); say "c2 $R"; C2=$(echo "$R" | jq -r '.data.container.from.withEnvVariable.withExec.withExec.sync')

for i in 1 2 3 4 5; do
  gq "{ $ALP { withExec(args:[\"sh\",\"-c\",\"echo exhaust$i; ls -la / > /ex$i; date +%N >> /ex$i\"]) { stdout dir: directory(path:\"/etc\") { entries } f: file(path:\"/ex$i\") { contents size } } } } } }" | head -c 200; echo
  gq "{ directory { withNewFile(path:\"ex$i/x.txt\", contents:\"exhaust $i\") { withNewDirectory(path:\"ex$i/d\") { entries(path:\"ex$i\") digest } } } }" | head -c 200; echo
done

R=$(gq "{ llm(model:\"claude-sonnet-4-5\") { withWorkspace(workspace:\"$WS0\") { withTools(object:\"$C0\") { withPrompt(prompt:\"do the thing\") { id } } } } }"); say "l0 $R"
L0=$(echo "$R" | jq -r '.data.llm.withWorkspace.withTools.withPrompt.id')
R=$(gq "{ node(id:\"$L0\") { ... on LLM { withResponse(content:[{kind:TEXT,text:\"I will run a tool\"},{kind:TOOL_CALL,callId:\"c1\",toolName:\"withExec\",arguments:\"{\\\"args\\\":[\\\"sh\\\"]}\"}]) { withToolResult(callId:\"c1\", content:\"ok: step1\", errored:false) { withTools(object:\"$C1\") { withWorkspace(workspace:\"$WS1\") { id } } } } } } }"); say "l1 $R"
L1=$(echo "$R" | jq -r '.data.node.withResponse.withToolResult.withTools.withWorkspace.id')
R=$(gq "{ node(id:\"$L1\") { ... on LLM { withResponse(content:[{kind:TOOL_CALL,callId:\"c2\",toolName:\"withExec\",arguments:\"{\\\"args\\\":[\\\"sh\\\"]}\"}]) { withToolResult(callId:\"c2\", content:\"ok: step2\", errored:false) { withTools(object:\"$C2\") { withWorkspace(workspace:\"$WS2\") { withResponse(content:[{kind:TEXT,text:\"all done\"}]) { id } } } } } } } }"); say "l2 $R"
LEAF=$(echo "$R" | jq -r '.data.node.withResponse.withToolResult.withTools.withWorkspace.withResponse.id')

R=$(gq "{ node(id:\"$LEAF\") { ... on LLM { spawn(name:\"exp-agent\") } } }"); say "spawn $R"
AGENT=$(echo "$R" | jq -r '.data.node.spawn')

jq -n --arg leaf "$LEAF" --arg agent "$AGENT" --arg ws2 "$WS2" --arg c2 "$C2" '{leaf:$leaf, agent:$agent, ws2:$ws2, c2:$c2}' > $D/ids.json
touch $D/ready
say "ready; holding session open"
while [ ! -e $D/stop ]; do sleep 0.2; done
