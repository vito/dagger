---
id: proto-journal/design
kind: fact
tags:
    - proto-journal
    - design
    - code
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**Prototype API (throwaway; dagger/dagger megamerge @1b3cdb6 + proto commits).** Code: `core/llm_checkpoint.go`, `core/rematerialize.go`, fields in `core/schema/llm.go`.

- `LLM.__checkpoint(rematerialize: Boolean = false): String!` (DoNotCache) — JSON `proto-journal/v1`: **data** = messages (role, content blocks incl. tool calls/results/thinking signatures/media, tokenUsage, origin, compositionOwner), model, provider, reasoningEffort, disableDefaultSystemPrompt, maxSteps, ownerAgentHandle; **references** (encoded handle IDs) = bound workspace, each bound tool object (+ except/owner/version as data), skill directories (+ owner), expertise entries, MCP server Services. With `rematerialize:true` each state ref is first replaced by a copy without its derivation chain (see proto-journal/rematerialize-kinds) attached to the calling session.
- `Query.__llmFromCheckpoint(checkpoint: String!): LLM!` — builds a fresh `*core.LLM` (newMCP, loads each ref by handle, recomputes each binding's definingSchema from `obj.RecipeID` → `srv.ObjectTypeAndServerForID` exactly like `withTools`' eager path). The result's call frame is `Query.__llmFromCheckpoint(checkpoint:"<json>")` — no receiver, no ID args — so its deps are only what `LLM.AttachDependencyResults` declares (workspace, bound objects + their modules, skill dirs, expertise). Bound tools are always EAGER (a lazy binding would not be a dep and could dangle).
- `LLM.__recipe: String!` — encoded recipe ID, only to time a replay (M3).
- Dropped on purpose: endpoint memo (per-session), MCP per-step scratch (selfLLM/continuation/stateChanged/readSkills), standalone/scopeBase (dagger mcp only); ComposingExpertise (empty at a step boundary; noted if not).
- Why handles and not recipes for refs: a handle loads on any session of the same engine with no re-execution while some owner keeps the result alive; a recipe would replay. Consequence: the checkpoint is only openable while something (a session edge, a persisted edge, a dependency edge) holds the referenced results — it is NOT a self-sufficient on-disk artifact (see proto-journal/what-broke).
