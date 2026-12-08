# Live-set analysis of one session in a compacted /debug/dagql/cache snapshot.
# jq -n --slurpfile c compact.json --slurpfile a agents.json \
#    --arg session "" --arg roots "" --arg label L -f analyze.jq
#
# S   = the session's owned results (session_results[].shared_result_ids)
# L1  = closure over explicit_dep_ids of each agent's runtime `last` LLM +
#       agent value (`self`) [+ seed], from /debug/agents (debug patch); or
#       $roots; or, with no agents, the newest LLM chain tip in S.
# L2  = {last} ∪ closure(non-LLM direct deps of last)  (current bound state)
# L2' = like L2 but an edge u->v is not followed when type(v)==type(u)
#       (cuts derivation history: ws_n -> ws_{n-1}, dir -> dir, obj -> obj)
# L2r = just the state roots themselves (+ the one LLM node): absolute floor
# X   = S - L1; Xp = X ∩ closure(all persisted-edge results) (survives the
#       session, prunable); Xf = X - Xp (freed outright at session end)
# Structural bytes ≈ 3072·R + 512·T(unique terms) + payload (internal-docs/
# cache_pruning.md "Structural Estimate"; class slots ignored).
def setof(xs): xs | map({(tostring): true}) | add // {};
def closure($deps; $roots):
  {seen: setof($roots), frontier: $roots}
  | until(.frontier | length == 0;
      . as $s
      | ([.frontier[] | ($deps[tostring] // [])[]] | unique | map(select($s.seen[tostring] | not))) as $next
      | {seen: (.seen + setof($next)), frontier: $next})
  | .seen | keys | map(tonumber);
# closure without same-type edges
def closure_cut($deps; $ty; $roots):
  {seen: setof($roots), frontier: $roots}
  | until(.frontier | length == 0;
      . as $s
      | ([.frontier[] as $u | ($deps[$u|tostring] // [])[] | select($ty[tostring] != $ty[$u|tostring])] | unique
         | map(select($s.seen[tostring] | not))) as $next
      | {seen: (.seen + setof($next)), frontier: $next})
  | .seen | keys | map(tonumber);

$c[0] as $C
| ($C.r | map({(.i|tostring): .}) | add // {}) as $R
| ($C.r | map({(.i|tostring): .d}) | add // {}) as $deps
| ($C.r | map({(.i|tostring): .t}) | add // {}) as $ty
| def lab($id): ($R[$id|tostring]) as $x
    | if $x == null then "?" else
      (if $x.rcv == 0 then "Query" else ($ty[$x.rcv|tostring] // "?") end) + "." + $x.f
      + (if $x.nth > 0 then "[n]" else "" end) + (if $x.syn != "" then "{" + $x.syn + "}" else "" end)
      + (if $x.mod != "" then " @" + $x.mod else "" end) end;
  def bytes($ids): ($ids | map($R[tostring]) | map(select(. != null))) as $xs
    | {n: ($xs|length), payload: ($xs | map(.pb) | add // 0),
       terms: ([$xs[].tm[]] | unique | length)}
    | . + {est_struct_kb: (((3072 * .n) + (512 * .terms) + .payload) / 1024 | floor),
           est_4p7_kb: ((4.7 * .n) | floor)};
  def bytype($ids): $ids | map($ty[tostring] // "?") | group_by(.) | map({t: .[0], n: length}) | sort_by(-.n);
  def bylabel($ids; $k): $ids | map(lab(.)) | group_by(.) | map({l: .[0], n: length}) | sort_by(-.n) | .[0:$k];
  # target session
  ([$a[0][]? | select((.agents | length) > 0)]) as $agsess
  | (if $session != "" then $session
     elif ($agsess | length) > 0 then $agsess[0].session_id
     else ($C.sess | max_by(.ids | length) | .s) end) as $sid
  | ($C.sess | map(select(.s == $sid)) | .[0].ids // []) as $S
  | setof($S) as $Sset
  | ([$a[0][]? | select(.session_id == $sid) | .agents[]]) as $agents
  # LLM chain tips in S (no LLM in S depends on them)
  | ([$S[] | select($ty[tostring] == "LLM")]) as $llms
  | (setof([$llms[] | ($deps[tostring] // [])[] ])) as $llmDepd
  | ([$llms[] | select($llmDepd[tostring] | not)]) as $tips
  | (if $roots != "" then ($roots | split(",") | map(tonumber))
     elif ($agents | length) > 0 then [$agents[] | .last_id, .self_id | select(. > 0)]
     else [$tips | max] end) as $L1roots
  | (if $roots != "" then [$L1roots[] | select($ty[tostring] == "LLM")]
     elif ($agents | length) > 0 then [$agents[] | .last_id | select(. > 0)]
     else [$tips | max] end) as $lasts
  | (($ARGS.named.bound_types // "") | split(",")) as $bt
  | ([$lasts[] | ($deps[tostring] // [])[] | select($ty[tostring] != "LLM") | select(($bt|length)==0 or (. as $id | $bt|index($ty[$id|tostring]))!=null)] | unique) as $stateRoots
  | closure($deps; $L1roots) as $L1all
  | ($L1all | map(select($Sset[tostring]))) as $L1
  | (closure($deps; $stateRoots) + $lasts | unique) as $L2all
  | ($L2all | map(select($Sset[tostring]))) as $L2
  | (closure_cut($deps; $ty; $stateRoots) + $lasts | unique | map(select($Sset[tostring]))) as $L2p
  | (($stateRoots + $lasts) | unique | map(select($Sset[tostring]))) as $L2r
  | setof($L1) as $L1set
  | ($S | map(select($L1set[tostring] | not))) as $X
  | closure($deps; [$C.r[] | select(.p) | .i]) as $Pall
  | setof($Pall) as $Pset
  | ($X | map(select($Pset[tostring]))) as $Xp
  | ($X | map(select($Pset[tostring] | not))) as $Xf
  | ($S | length) as $nS
  | def frac($x): if $nS == 0 then 0 else (($x|length) * 1000 / $nS | round) / 1000 end;
  {
    label: $label, session: $sid, engine_results: ($C.r | length),
    sessions: [$C.sess[] | {s: .s, n: (.ids | length)}],
    agents: [$agents[] | {name, state, self_id, seed_id, last_id, messages}],
    llm_tips_in_S: ($tips | length),
    roots_not_in_S: [$L1roots[] | select($Sset[tostring] | not)],
    llm_fields: ($llms | map($R[tostring].f) | group_by(.) | map({(.[0]): length}) | add // {}),
    state_root_types: ($stateRoots | map($ty[tostring]) | group_by(.) | map({(.[0]): length}) | add // {}),
    L1_roots: $L1roots, lasts: $lasts,
    state_roots: [$stateRoots[] | {id: ., t: $ty[tostring], l: lab(.)}],
    S: ($S|length), L1: ($L1|length), L1_outside_S: (($L1all|length) - ($L1|length)),
    L2: ($L2|length), L2p: ($L2p|length), L2r: ($L2r|length),
    X: ($X|length), Xp: ($Xp|length), Xf: ($Xf|length),
    frac: {L1: frac($L1), L2: frac($L2), L2p: frac($L2p), L2r: frac($L2r), X: frac($X), Xp: frac($Xp), Xf: frac($Xf)},
    bytes: {S: bytes($S), L1: bytes($L1), L2: bytes($L2), L2p: bytes($L2p), X: bytes($X), Xp: bytes($Xp), Xf: bytes($Xf)},
    S_persisted_edge: ([$S[] | select($R[tostring].p)] | length),
    by_type: {S: bytype($S), L1: bytype($L1), L2: bytype($L2), L2p: bytype($L2p), X: bytype($X), Xp: bytype($Xp), Xf: bytype($Xf)},
    top_labels: {L1: bylabel($L1; 15), L2: bylabel($L2; 15), Xp: bylabel($Xp; 25), Xf: bylabel($Xf; 25)},
    by_module_X: ($X | map($R[tostring].mod) | group_by(.) | map({m: .[0], n: length}) | sort_by(-.n) | .[0:10])
  }
  + (($ARGS.named.since // "") as $since | if $since != "" then ($since | tonumber) as $t
      | def new($ids): [$ids[] | select(. > $t)];
      {since: $t, new: {S: (new($S)|length), L1: (new($L1)|length), L2: (new($L2)|length), L2p: (new($L2p)|length),
                        X: (new($X)|length), Xp: (new($Xp)|length), Xf: (new($Xf)|length)},
       new_bytes: {S: bytes(new($S)), L1: bytes(new($L1)), X: bytes(new($X)), Xp: bytes(new($Xp)), Xf: bytes(new($Xf))},
       new_by_type: {L1: bytype(new($L1)), L2: bytype(new($L2)), Xp: bytype(new($Xp)), Xf: bytype(new($Xf))},
       new_labels: {L1: bylabel(new($L1); 20), Xp: bylabel(new($Xp); 30), Xf: bylabel(new($Xf); 30)},
       new_X_modules: (new($X) | map($R[tostring].mod) | group_by(.) | map({m: .[0], n: length}) | sort_by(-.n) | .[0:10])}
    else {} end)
  + (if ($ARGS.named.withids // "") == "1" then {sets: {S: $S, L1: $L1, L2: $L2, Xp: $Xp, Xf: $Xf}} else {} end)
