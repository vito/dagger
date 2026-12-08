#!/bin/sh
# Session B for the rotation measurement: load the finished conversation's
# leaf by its handle ID (taking B's own ownership edge on it and so on its
# dependency closure), then hold the session open until $D/stopB.
set -u
D=${D:-/tmp/recwork}
URL="http://127.0.0.1:${DAGGER_SESSION_PORT}/query"
LEAF=$(cat $D/leaf.id)
jq -n --arg q "{ node(id: \"$LEAF\") { ... on LLM { lastReply } } }" '{query:$q}' > $D/qb.json
curl -fsS -u "${DAGGER_SESSION_TOKEN}:" -H 'Content-Type: application/json' "$URL" -d @$D/qb.json -o $D/b-response.json || exit 1
jq -e '(.errors|not) and .data.node.lastReply=="done"' $D/b-response.json >/dev/null || exit 1
echo '[B] verified leaf lastReply=done'
touch $D/readyB
while [ ! -e $D/stopB ]; do sleep 0.5; done
