#!/bin/sh
# Heap attribution without `go tool pprof`: fetch /debug/pprof/heap?debug=1
# (after a forced GC) and aggregate in-use bytes by function, counted once
# per sampled stack ("cum"), plus by leaf-most frame in core/dagql/engine
# ("first repo frame"). Values are the profile's raw in-use bytes; read them
# as shares of the total. Not product code.
# Run as: dagger run sh /src/handoff/live-set/scripts/heapagg.sh [TOP]
TOP=${1:-40}
DBG=${DBG:-http://dagger-engine:6060}
curl -sS "$DBG/debug/pprof/heap?gc=1" -o /dev/null
curl -sS "$DBG/debug/pprof/heap?debug=1" > /tmp/heap.txt
echo "HEAPALLOC_MB $(curl -sS $DBG/debug/vars | jq '.memstats.HeapAlloc/1048576|floor')"
awk -v top="$TOP" '
function flush() {
  if (bytes > 0) {
    total += bytes
    delete seen
    firstrepo = ""
    for (i = 1; i <= nf; i++) {
      f = fn[i]
      if (!(f in seen)) { cum[f] += bytes; seen[f] = 1 }
      if (firstrepo == "" && f ~ /dagger\/dagger\/(core|dagql|engine)/) firstrepo = f
    }
    if (firstrepo == "") firstrepo = "(no core/dagql/engine frame) " fn[1]
    flat[firstrepo] += bytes
  }
  bytes = 0; nf = 0
}
/^heap profile:/ { if (match($0, /heap\/[0-9]+/)) rate = substr($0, RSTART + 5, RLENGTH - 5) / 2; next }
/^[0-9]+: [0-9]+ \[/ {
  flush(); objs = $1 + 0; raw = $2 + 0
  # unsample like pprof: scale by 1/(1-exp(-avg/rate))
  if (objs > 0 && rate > 0) { avg = raw / objs; bytes = raw / (1 - exp(-avg / rate)) } else bytes = raw
  next }
/^#\t0x/ { nf++; g = $3; sub(/\+0x[0-9a-f]+$/, "", g); fn[nf] = g; next }
/^# runtime.MemStats/ { flush(); exit }
END {
  flush()
  printf "TOTAL_INUSE_UNSAMPLED_MB %.1f (rate %d)\n", total / 1048576, rate
  for (f in cum) { printf "CUM %6.2f%% %7.1fMB %s\n", 100 * cum[f] / total, cum[f] / 1048576, f }
  for (f in flat) { printf "REPO %6.2f%% %7.1fMB %s\n", 100 * flat[f] / total, flat[f] / 1048576, f }
}' /tmp/heap.txt > /tmp/heapagg.txt
grep TOTAL /tmp/heapagg.txt
grep '^CUM' /tmp/heapagg.txt | sort -k2 -rn | grep -E 'dagger/dagger|dagger/otel|telemetry|clientdb' | head -"$TOP" | cut -c1-200
echo "---- by first core/dagql/engine frame"
grep '^REPO' /tmp/heapagg.txt | sort -k2 -rn | head -"$TOP" | cut -c1-200
