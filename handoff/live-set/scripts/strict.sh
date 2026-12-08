#!/bin/sh
# Strict state checkpoint for the repository's configured toolset, in an
# independent observer container (requires curl + jq). No agent DAG queries.
set -eu
: "${DBG:?engine debug endpoint}"
cd "$(dirname "$0")"
BOUND_TYPES='Workspace,Committer,Context,Contributor,Editor,EngineLab,GoCli,McpLab,Reviewer,SdlDiff,Staff,StaffPeers,TuiQa'
export BOUND_TYPES
sh checkpoint.sh "$1" >&2
D=/tmp/liveset
jq -n --slurpfile m $D/out.json --slurpfile v $D/vars.json --slurpfile lc $D/lc.json '$m[0] as $m | $m + {heap_MiB:$v[0].heap_alloc_mb,records:($lc[0].sessions[]|select(.s==$m.session)|.records)}'
