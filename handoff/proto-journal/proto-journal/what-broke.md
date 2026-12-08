---
id: proto-journal/what-broke
kind: note
tags:
    - proto-journal
    - limits
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**Limits that matter to the decision.** The measured result is bounded *live dependency rows after session rotation and pruning*, for the exercised state shapes. It is not bounded heap in the original session, total retained bytes, or snapshot layers. The opened value still contains the full transcript and stores the JSON as a call argument. Repeated opens/appends in a single long-lived session remain session-owned. Real tool-bound graphs can contain old conversations (an Agent/LLM nested in a tool, or a workspace whose source itself came from an agent); falling back to their handles can reintroduce the whole chain. A large module closure is shared only if the module revision stays fixed.

Static review of the two throwaway code commits (not production fixes):
- The rematerializer copies evaluated state, not a portable archive of content. Disk/snapshot leases, rootfs parents, and cache volumes have lifetimes distinct from dagql rows. Repeated snapshot opens racing a synthetic-frame cache hit or construction failure may leave a ref unreleased. Absent scratch rootfs is not handled. Git bases remain by reference, possibly history-sized. Lazy bindings can be forced during save. Preserve inherited session resource requirements on detached values before any shared-engine use; testing a container with an explicit secret binding is not coverage for indirect requirements. **Private, trusted, disposable engine only.**
- MCP server definitions are encoded as service handles but reopened LLMs don't declare these service dependencies in `AttachDependencyResults`: a server ref can dangle; this isn't working MCP session migration. Skills, expertise, service relaunch with external processes, socket rebinding, agent-to-agent references, Git-backed workspace edits, remote engines and real model inference were not tested end to end. One simple service definition *was* restarted successfully on the destination (kinds table).
- `Notes` shows that fields and nested object values can be rebuilt; it isn't a generic serializer. Type-aware reconstruction, private strings that resemble IDs, collection-base semantics, cyclic refs and different defining module revisions need more work. The collection base is dropped, not preserved. The prototype doesn't validate an untrusted checkpoint schema or enforce journal ACLs.
- Session handoff succeeds if B claims the state while A still holds it. Once both release, JSON-only state handles need the journal anchor or another owner. A prune removed an idle journal's last anchor and open failed. Reusing the persisted-edge slot for multiple journals can share a single edge by accident. The JSONL writer assumes one writer; no locking, crash-tail recovery, transactional anchor replacement, retention policy or per-agent authorization. It scans prior lines on every append; small deltas on disk do not imply small CPU or allocations. Full encoded checkpoints are still built and installed as new LLM values before anchoring.
- No mailbox, in-flight step, runtime subscriptions or wait-for graph migrated. `spawn(handle:)` creates a different session-local runtime. No complete CLI/cloud trace-restore timing; recipe replay isolates the engine part. No proof of durability through engine restart on the same volume. No measurement of snapshot disk usage or RSS; forced-GC Go HeapAlloc is not either. The direct-heap comparison includes verification-induced dagql results, unlike the earlier DangEval baseline.

**Next useful test**: a production-like module toolset (including subagent handles), with a quiescent writer rotated several times, measuring heap and snapshot/disk retention over repeated cycles; keep pure transcript comparison off the measured engine path. Require a journal-specific state owner, preservation of resource requirements, and cold recoverable content refs before treating this as persistence.
