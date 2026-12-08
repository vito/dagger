#!/bin/sh
# proto-journal harness helpers. Scratch experiment, not product code.
# Run inside `dagger run` (DAGGER_SESSION_PORT/TOKEN set) against a
# from-source engine whose debug server is http://dagger-engine:6060.
URL="http://127.0.0.1:${DAGGER_SESSION_PORT}/query"
DEBUG=http://dagger-engine:6060

# gq QUERY [VARS_JSON]: POST a GraphQL query to this session.
gq() {
  gq_v=${2:-}
  [ -n "$gq_v" ] || gq_v='{}'
  curl -sS -u "${DAGGER_SESSION_TOKEN}:" -H 'Content-Type: application/json' "$URL" \
    -d "$(jq -n --arg q "$1" --argjson v "$gq_v" '{query:$q, variables:$v}')"
}
# gqf QUERY VARS_FILE: same, variables read from a file (large checkpoints).
gqf() {
  jq -n --arg q "$1" --slurpfile v "$2" '{query:$q, variables:$v[0]}' >"$2.req"
  curl -sS -u "${DAGGER_SESSION_TOKEN}:" -H 'Content-Type: application/json' "$URL" -d @"$2.req"
}
snap() { curl -sS --max-time 300 "$DEBUG/debug/dagql/cache" -o "$1"; }
# busybox date has no %N: /proc/uptime has 10 ms resolution
now_ms() { awk '{printf "%d\n", $1*1000}' /proc/uptime; }
# heap LABEL: forced-GC HeapAlloc in bytes
heap() {
  curl -sS --max-time 300 "$DEBUG/debug/pprof/heap?gc=1" -o /dev/null
  curl -sS --max-time 60 "$DEBUG/debug/vars" | jq '.memstats.HeapAlloc'
}
# rid HANDLE_ID: the shared result id of a handle ID (proto field 2, varint)
rid() {
  echo "$1" | base64 -d | od -An -v -tu1 | tr -s ' \n' ' ' |
    awk '{v=0;s=1;for(i=4;i<=NF;i++){v+=($i%128)*s;s*=128;if($i<128)break}print v}'
}
CLOSURE='def closure($deps; $roots):
  {seen: ($roots | map({(tostring): true}) | add // {}), frontier: $roots}
  | until(.frontier | length == 0;
      . as $s
      | ([.frontier[] | ($deps[tostring] // [])[]] | unique | map(select($s.seen[tostring] | not))) as $next
      | {seen: (.seen + ($next | map({(tostring): true}) | add // {})), frontier: $next})
  | .seen | keys | map(tonumber);'
# closure_by_type SNAPSHOT RID...: "<total> Type=n ..." for the dependency
# closure of the given results.
closure_by_type() {
  f=$1; shift
  roots=$(printf '%s\n' "$@" | jq -s -c 'map(tonumber)')
  jq -r --argjson roots "$roots" "$CLOSURE"'
    (reduce .results[] as $r ({}; .[$r.shared_result_id|tostring] = ($r.explicit_dep_ids // []))) as $deps
    | (reduce .results[] as $r ({}; .[$r.shared_result_id|tostring] = ($r.type_name // "?"))) as $types
    | closure($deps; $roots) as $c
    | "\($c|length) " + ($c | map($types[tostring]) | group_by(.) | map("\(.[0])=\(length)") | join(" "))' "$f"
}
# session_counts SNAPSHOT: results per session + engine total
session_counts() {
  jq -r '"engine_results=\(.results|length) " + ([.session_results[] | "\(.session_id[0:8])=\(.shared_result_ids|length)"] | join(" "))' "$1"
}
# new_by_type BEFORE AFTER: results present in AFTER but not BEFORE, by type
new_by_type() {
  jq -r -n --slurpfile a "$1" --slurpfile b "$2" '
    ($a[0].results | map({(.shared_result_id|tostring): true}) | add // {}) as $old
    | [$b[0].results[] | select($old[.shared_result_id|tostring] | not)]
    | "\(length) " + (group_by(.type_name) | map("\(.[0].type_name)=\(length)") | join(" "))'
}
MSGQ='messages { role content { kind text callId toolName arguments errored } tokenUsage { totalTokens } }'
