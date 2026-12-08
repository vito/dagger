#!/bin/sh
# proto-journal, session A of the state-kinds probe (kinds.sh is session B).
# Builds one state object per kind with K steps of history, binds each into a
# tiny conversation, checkpoints it re-materialized (b), and reports the
# closure of the original object vs the re-materialized one plus the notes.
# Scratch experiment, not product code.
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
D=${D:-/tmp/pk}
K=${K:-5}
say() { echo "[A] $*"; }
mkdir -p "$D"
ALP='container { from(address:"alpine:3.22")'

R=$(gq '{ moduleSource(refString:"'"$HERE"'/notes") { asModule { serve } } }')
say "serve notes: $(echo "$R" | cut -c1-200)"

# notes: module object (scalar + list + Directory + Container fields)
N=$(gq '{ notes { id } }' | jq -r .data.notes.id)
i=0; while [ $i -lt "$K" ]; do i=$((i+1))
  N=$(gq "{ node(id:\"$N\") { ... on Notes { add(text:\"n$i\") { id } } } }" | jq -r .data.node.add.id)
done
echo "$N" >"$D/obj.notes"
# secretctr: a container with a secret env var
S=$(gq "{ $ALP { withSecretVariable(name:\"TOKEN\", secret: \"$(gq '{ setSecret(name:"pj-token", plaintext:"s3cr3t-value") { id } }' | jq -r .data.setSecret.id)\") { withExec(args:[\"sh\",\"-c\",\"echo 0 > /state\"]) { id } } } } }" | jq -r .data.container.from.withSecretVariable.withExec.id)
i=0; while [ $i -lt "$K" ]; do i=$((i+1))
  S=$(gq "{ node(id:\"$S\") { ... on Container { withExec(args:[\"sh\",\"-c\",\"echo $i >> /state\"]) { id } } } }" | jq -r .data.node.withExec.id)
done
echo "$S" >"$D/obj.secretctr"
# svcctr: a container bound to a service
SVC=$(gq "{ $ALP { withExposedPort(port:80) { asService(args:[\"sh\",\"-c\",\"while true; do printf 'HTTP/1.0 200 OK\\\\r\\\\n\\\\r\\\\nhello-from-svc' | nc -l -p 80; done\"]) { id } } } } }" | jq -r .data.container.from.withExposedPort.asService.id)
V=$(gq "{ $ALP { withServiceBinding(alias:\"web\", service:\"$SVC\") { withExec(args:[\"sh\",\"-c\",\"echo 0 > /state\"]) { id } } } } }" | jq -r .data.container.from.withServiceBinding.withExec.id)
i=0; while [ $i -lt "$K" ]; do i=$((i+1))
  V=$(gq "{ node(id:\"$V\") { ... on Container { withExec(args:[\"sh\",\"-c\",\"echo $i >> /state\"]) { id } } } }" | jq -r .data.node.withExec.id)
done
echo "$V" >"$D/obj.svcctr"
# cachectr: a container with a cache volume mount and a directory mount
CV=$(gq "{ $ALP { withMountedCache(path:\"/cache\", cache: \"$(gq '{ cacheVolume(key:"pj-cache") { id } }' | jq -r .data.cacheVolume.id)\") { withMountedDirectory(path:\"/mnt\", source: \"$(gq '{ directory { withNewFile(path:"m.txt", contents:"mounted") { id } } }' | jq -r .data.directory.withNewFile.id)\") { withExec(args:[\"sh\",\"-c\",\"echo c >> /cache/c; echo 0 > /state\"]) { id } } } } } }" | jq -r .data.container.from.withMountedCache.withMountedDirectory.withExec.id)
i=0; while [ $i -lt "$K" ]; do i=$((i+1))
  CV=$(gq "{ node(id:\"$CV\") { ... on Container { withExec(args:[\"sh\",\"-c\",\"echo $i >> /state; echo $i >> /cache/c\"]) { id } } } }" | jq -r .data.node.withExec.id)
done
echo "$CV" >"$D/obj.cachectr"
# livews: the client's live workspace (ClientID = A's client) with overlay edits
say "live workspace in A: $(gq '{ currentWorkspace { address hostRead: file(path:"README.md") { size } } }' | jq -c '.data // .errors' | cut -c1-300)"
W=$(gq '{ currentWorkspace { id } }' | jq -r .data.currentWorkspace.id)
i=0; while [ $i -lt "$K" ]; do i=$((i+1))
  W=$(gq "{ node(id:\"$W\") { ... on Workspace { withNewFile(path:\"pj/live$i.txt\", contents:\"live $i\") { id } } } }" | jq -r .data.node.withNewFile.id)
done
echo "$W" >"$D/obj.livews"
# valuews: a directory-backed value workspace with overlay edits
VW=$(gq '{ directory { withNewFile(path:"README.md", contents:"base") { asWorkspace { id } } } }' | jq -r .data.directory.withNewFile.asWorkspace.id)
i=0; while [ $i -lt "$K" ]; do i=$((i+1))
  VW=$(gq "{ node(id:\"$VW\") { ... on Workspace { withNewFile(path:\"pj/v$i.txt\", contents:\"value $i\") { id } } } }" | jq -r .data.node.withNewFile.id)
done
echo "$VW" >"$D/obj.valuews"

for k in notes secretctr svcctr cachectr livews valuews; do
  O=$(cat "$D/obj.$k")
  [ -n "$O" ] && [ "$O" != null ] || { say "$k: build failed"; continue; }
  case $k in
  livews|valuews) BIND="withWorkspace(workspace:\"$O\")" ;;
  *) BIND="withTools(object:\"$O\")" ;;
  esac
  jq -n --arg k "$k" '{m: ("recording/" + ([{role:"USER",content:[{kind:"TEXT",text:"go"}]},
      {role:"ASSISTANT",content:[{kind:"TOOL_CALL",callId:"t1",toolName:"add",arguments:({text:"after"}|tojson)}]},
      {role:"USER",content:[{kind:"TOOL_RESULT",callId:"t1",text:"x"}]},
      {role:"ASSISTANT",content:[{kind:"TOOL_CALL",callId:"t2",toolName:"summary",arguments:"{}"}]},
      {role:"USER",content:[{kind:"TOOL_RESULT",callId:"t2",text:"x"}]},
      {role:"ASSISTANT",content:[{kind:"TEXT",text:"ok"}]}] | tojson | @base64))}' >"$D/model.$k.json"
  R=$(gqf "query(\$m: String!) { llm(model: \$m) { $BIND { id } } }" "$D/model.$k.json")
  L=$(echo "$R" | jq -r '.data.llm[] .id')
  gq "{ node(id:\"$L\") { ... on LLM { __checkpoint(rematerialize:true) } } }" | jq '{cp: .data.node.__checkpoint, err: .errors}' >"$D/cp.$k.json"
  if [ "$(jq -r .cp "$D/cp.$k.json")" = null ]; then say "$k: checkpoint failed: $(jq -c .err "$D/cp.$k.json" | cut -c1-500)"; continue; fi
  CP=$(jq -r .cp "$D/cp.$k.json")
  REF=$(echo "$CP" | jq -r 'if .workspace then .workspace.id else .tools[0].id end')
  MODE=$(echo "$CP" | jq -r 'if .workspace then .workspace.mode else .tools[0].mode end')
  echo "$REF" >"$D/ref.$k"
  snap "$D/k.json"
  echo "KIND $k original_closure $(closure_by_type "$D/k.json" "$(rid "$O")")"
  echo "KIND $k remat_mode=$MODE remat_closure $(closure_by_type "$D/k.json" "$(rid "$REF")")"
  echo "KIND $k notes $(echo "$CP" | jq -c '.notes // []')"
done
touch "$D/ready"
while [ ! -e "$D/stop" ]; do sleep 0.2; done
say "stopping"
