#!/bin/sh
# proto-journal stretch, part 2: with NO session alive, open the journal
# written by journal.sh from a fresh session (C1); then prune from another
# session and open it again (C2). Scratch experiment.
#   JOURNAL=<handle> dagger run sh /src/handoff/proto-journal/scripts/journal_after.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
D=/tmp/pja; rm -rf "$D"; mkdir -p "$D"
STEPS=${STEPS:-600}
own="env -u DAGGER_SESSION_PORT -u DAGGER_SESSION_TOKEN -u _DAGGER_NESTED_CLIENT_ATTACHABLES -u _DAGGER_NESTED_CLIENT_ID -u TRACEPARENT -u TRACESTATE"
for v in $(env | sed -n 's/^\(OTEL_[A-Za-z0-9_]*\)=.*/\1/p'); do own="$own -u $v"; done
snap "$D/s0.json"; echo "S0 (only this session, which holds nothing): $(session_counts "$D/s0.json")"
echo "HEAP h0 $(heap)"
cat >"$D/c.sh" <<EOF
. "$HERE/lib.sh"
echo "C open_from_journal \$(gq '{ __llmFromJournal(handle:"$JOURNAL") { lastReply workspace { file(path:"notes/f$STEPS.txt") { contents } } } }' | jq -c '.data // .errors' | cut -c1-300)"
EOF
$own dagger -s run sh "$D/c.sh" 2>&1 | grep '^C ' | sed 's/^C /C1 /'
echo '{ engine { localCache { prune } } }' | $own dagger api query --no-load-module >/dev/null 2>&1
sleep 5
snap "$D/s1.json"; echo "S1 after prune: $(session_counts "$D/s1.json")"
echo "HEAP h1 $(heap)"
$own dagger -s run sh "$D/c.sh" 2>&1 | grep '^C ' | sed 's/^C /C2 /'
echo "== done"
