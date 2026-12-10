---
id: proto-journal/m4-correctness
kind: result
tags:
    - proto-journal
    - measured
    - m4
pin: false
supersedes: []
superseded_by: []
status: null
number: null
---

**M4 — correctness smoke, measured** (`run.sh`: all three migration variants at N=600; additional b runs at N=3 and 100; `kinds.sh` for module objects).

- **Messages equal**: sha256 of `messages { role content { kind text callId toolName arguments errored } tokenUsage { totalTokens } }` identical for the original leaf, reopened (a) and reopened (b) at every milestone (N=3/10/100/300/600 → 8/21/201/601/1202 messages), and again in B after A ended.
- **Further step works**: on the reopened conversation in B after A ended, `withPrompt("continue").loop` with the `recording/` model replays a turn of 4 tool calls on the bound container (`withExec`, `stdout`, `withExec`, `stdout`) → reply `continued`; the last tool result is `602\n600\ncontinued` = the re-materialized container really holds the 600-exec state and keeps stepping (state rebind via same-type return works on it). 150–190 ms at N=600, any variant.
- **Workspace readable**: `X.workspace.file("notes/f600.txt")` = `step 600` in B after A ended (all variants).
- **Agent migration**: `X.spawn(handle: H)` in B works for the reopened conversations exactly as for the leaf; `__agentReference(H)` in B → `IDLE`, snapshot lastReply `done`.
- **Module-object tools**: a reopened conversation bound to a re-materialized Dang `Notes` object ran a recorded loop calling `add` then `summary` → `6|after|6` (see proto-journal/rematerialize-kinds).
- `fidelity.sh` separately compared sorted full checkpoint JSON and the rendered transcript before and after reopening a 4-message fixture. Identical, including provider/model/low reasoning effort, disabled default + custom system prompt, AGENT origin (#2 replying to #1), signed thinking block, nested tool result, and nonzero token usage (26 total). Inline media, nonempty compositionOwner and live inference were not exercised.
