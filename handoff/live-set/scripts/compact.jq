# Reduce /debug/dagql/cache to what the live-set analysis needs.
# Run: curl .../debug/dagql/cache | jq -c -f compact.jq
{
  sess: [.session_results[]? | {s: .session_id, ids: .shared_result_ids}],
  r: [.results[] | {
    i: .shared_result_id,
    t: (.type_name // "?"),
    f: (.result_call.field // ""),
    k: (.result_call.kind // ""),
    syn: (.result_call.syntheticOp // ""),
    nth: (.result_call.nth // 0),
    rcv: (.result_call.receiver.resultID // 0),
    mod: (.result_call.module.name // ""),
    d: (.explicit_dep_ids // []),
    p: (.has_persisted_edge // false),
    pu: (.persisted_edge_unpruneable // false),
    pb: (.payload_bytes // 0),
    tm: (.associated_term_ids // []),
    own: .incoming_ownership_count,
    desc: ((.description // "") | .[0:100])
  }]
}
