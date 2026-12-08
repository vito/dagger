#!/bin/sh
# memory-cake CLI workload (fixtures/cli/workload.sh) for the thin-client
# prototype: the same spangen stream, and the same drain wait for the normal
# CLI. A thin CLI (DAGGER_AGENT_THIN=1) never receives the spans, so with
# THIN=1 the wait is skipped: the exec returning means the engine has
# stored them, and there is nothing for the CLI to drain.
set -eu

SPANS=${SPANS:-300000}
BATCH=${BATCH:-512}
INTERVAL=${INTERVAL:-150ms}
EXPORTS=${EXPORTS:-100}
SERIES=${SERIES:-200}
GAUGES=${GAUGES:-8}
METRIC_INTERVAL=${METRIC_INTERVAL:-1s}
LOG_LINES=${LOG_LINES:-3}
DRAIN_TIMEOUT=${DRAIN_TIMEOUT:-900}
THIN=${THIN:-}

dagger -c "container |
  from alpine:3.20 |
  with-env-variable CAKE_NONCE '${CAKE_NONCE:-}' |
  with-env-variable SPANS $SPANS |
  with-env-variable BATCH $BATCH |
  with-env-variable INTERVAL $INTERVAL |
  with-env-variable EXPORTS $EXPORTS |
  with-env-variable SERIES $SERIES |
  with-env-variable GAUGES $GAUGES |
  with-env-variable METRIC_INTERVAL $METRIC_INTERVAL |
  with-env-variable LOG_LINES $LOG_LINES |
  with-file /usr/local/bin/spangen \$(host | file /usr/local/bin/spangen) |
  with-exec spangen |
  stdout"

# Record the engine's heap and store state at the end of the workload, for
# M3 (does a non-reading main client change the engine side?).
curl -sf --max-time 60 http://dagger-engine:6060/debug/vars -o /out/engine-live-vars.json || true
echo "engine HeapAlloc $(jq '.memstats.HeapAlloc' /out/engine-live-vars.json 2>/dev/null) HeapInuse $(jq '.memstats.HeapInuse' /out/engine-live-vars.json 2>/dev/null)"

if [ -n "$THIN" ]; then
  echo "thin CLI: nothing to drain"
  curl -sf --max-time 120 "http://$CAKE_CONSOLE/spans" | wc -l | sed 's/^/console spans: /'
  exit 0
fi

waited=0
until curl -sf --max-time 120 "http://$CAKE_CONSOLE/spans?q=spangen-session" |
  grep -Eq '^[0-9a-f]+ +ok +spangen-session$'; do
  if [ "$waited" -ge "$DRAIN_TIMEOUT" ]; then
    echo "spangen-session not finished in the CLI after ${waited}s" >&2
    exit 1
  fi
  sleep 5
  waited=$((waited + 5))
done
echo "CLI drained ${waited}s after the exec"
curl -sf --max-time 60 http://dagger-engine:6060/debug/vars -o /out/engine-drained-vars.json || true
echo "engine after drain HeapAlloc $(jq '.memstats.HeapAlloc' /out/engine-drained-vars.json 2>/dev/null) HeapInuse $(jq '.memstats.HeapInuse' /out/engine-drained-vars.json 2>/dev/null)"
