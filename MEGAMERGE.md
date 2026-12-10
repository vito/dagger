# Local megamerge branch

Last rebuilt: 2026-12-07. Local commits added on top without a rebuild: 2026-12-10 (see **Local commits on top**).

## Handoff: what “recreate” means

This file is the durable handoff for another agent or machine. A request to “read MEGAMERGE.md and recreate” means: rebuild the local `megamerge` branch from the latest upstream main and the latest retained PR heads, resolve integration conflicts, preserve local work, and update this file. The tables and status statements below are a snapshot from the last rebuild, not current GitHub status. Refresh them before acting. Do not reset to the recorded base or pin to the recorded PR SHAs unless explicitly asked to reproduce that historical snapshot.

Standing preferences:

- Skip builds, tests, full lint suites, and CI polling. The user dogfoods. Lightweight source inspection, `gofmt` on resolutions, `git diff --check`, and ancestry checks are appropriate; report their limits honestly.
- Work locally. Do not push, merge or close PRs on GitHub, rebase their source branches, or move local `main` as part of a recreate.
- Preserve tracked edits, staged changes, untracked files, and existing stashes. Never assume the current machine has the same dirty files listed below. Back up the existing integration branch before replacing it.
- Keep the explicitly dropped changes out: #14345, #14715 (replaced by #15154), #15163, and the local “use artifact agents/editor” override. Do not resurrect the superseded temporary diagnostics commit `598c401a54`; use the current telemetry PR heads.

### Rebuild procedure

1. Inspect the current checkout, remotes, repository instructions, and this file. Locate upstream by URL (`github.com/dagger/dagger`), not just remote name; on the original machine it is `origin`, and `vito` is the fork. Save this document outside the branch being rebuilt and create a timestamped backup ref if a local megamerge exists. An isolated detached worktree is convenient for keeping local edits untouched while integrating.
2. Fetch upstream `main`. Refresh GitHub state, title, head SHA, head branch, and base branch for the PRs in the **Open upstream PRs merged locally** table. Add any newly requested PRs; deduplicate by PR number. The inherited table is history, not a request to merge those PR heads again. Respect explicit exclusions even if their PR state later changes.
3. For each retained open PR, fetch `refs/pull/<number>/head` from upstream to a separate local ref and verify the fetched SHA matches the refreshed metadata. If a PR merged upstream, confirm its merge commit is in the new base and move it to the inherited table. If it closed without merging, inspect its replacement/context rather than silently equating closed with merged or automatically dropping requested work; seek clarification if its intended replacement cannot be established. #15163 is already explicitly dropped.
4. Start from the freshly fetched upstream base and merge retained heads in table order, adjusting for changed PR dependencies. Use separate local merge commits (`git merge --no-ff`) so the included heads remain auditable. Resolve conflicts using the integration notes below and current code. Do not merge the old megamerge wholesale, which would reintroduce dropped or superseded heads. Reusing an unchanged prefix of prior integration commits is fine only when both the upstream base and all heads in that prefix are identical. Otherwise rebuild that portion. Do not reuse entire resolved files across changed inputs without inspecting the differences.
5. Reconcile the **Integration resolutions** and local-only fixes against the resulting source, including clean auto-merges. Check for duplicated helpers and old API references. In particular, preserve the wrapped test-log trace-hint correction documented below even if no Git conflict occurs. Do not blindly cherry-pick old fixes that upstream already includes. A clean merge is not evidence that the code compiles.
6. Verify that the new base and every included head are ancestors of the result. Check the applicable dropped-head exclusions, whitespace, conflict markers, and the source around resolutions. Follow the no-build/no-test preference. Commit only integration changes and this document, with project commit conventions and sign-off. Preserve existing local modifications separately. Switch the local checkout to the completed `megamerge` without overwriting those modifications, and verify they survived; leave local `main` unchanged.
7. Rewrite this document to describe the finished branch: current base, merge order, PR titles and exact heads, local merge commits, inherited/dropped PRs, new resolutions, backup ref, preserved local edits, and actual verification. Keep these handoff instructions and the historical foundation. Report the result and any limitations; do not push.

### Moving between machines

Copy the **latest version of this file** to the new machine, or transfer a Git branch/bundle containing it. The handoff branch is `megamerge` on `vito/dagger`; fetch it explicitly rather than using an older local remote-tracking ref. A clone of upstream `dagger/dagger` alone will not contain this integration document. GitHub access and an authenticated `gh` CLI are needed to refresh PR metadata and fetch heads.

The recorded local merge SHAs and backup refs are useful only if their Git objects were transferred. They are not prerequisites: a fresh clone can reconstruct from upstream PR refs and these notes. No `/tmp/megamerge-*` scripts, JSON state files, previous chat, or local rerere cache are required. Reconstruct the workflow from this document; do not depend on those temporary artifacts.

Uncommitted files are not transported by this document or by pushing a branch. If the working changes listed below are wanted on the other machine, transfer them separately. Their preservation here does not make them part of megamerge or a prerequisite for rebuilding it.

## Current state

Local `megamerge` is based on freshly fetched `origin/main` at `3f7c7fb77215c62040489101b3d9e3c5e42b4f92` (including upstream remote-cache PR #15273). Thirty-one tracked PRs remain open and are merged locally; 69 tracked PRs are inherited from upstream. This update adds the seven-layer stack #15294 → #15300 → #15257 → #15303 → #15304 → #15306 → #15307. The base and all 24 previously retained PR heads were unchanged, so their existing integration commits and local fixes were retained. #15320 remains at `7505676670af3fdeacd67a99665888570125e206`, and #15345 at `8211e08558325652e7974353958319288c295269`. The full approval/prompt stack and session-context lifetime fix remain included; the twelve-layer telemetry stack, #15250, and #15283 remain inherited. `origin` is `dagger/dagger`; `vito` is the fork.

The previous branch is preserved at `backup/megamerge-before-rebuild-20261207-153122` (`cf7beeaf58963f9ad13d75953e1eac3a57c8ecfc`). Tracked edits to `dagger.lock` and `dagql/idtui/zoomed_logs_test.go`, and untracked `dagql/idtui/background_check_repro_test.go`, `hack/repro-background-check-lag.sh`, `dang.toml`, and `prompt.dang` were preserved byte-for-byte. Original local contents and patch were saved outside the checkout at `/tmp/megamerge-20261207-153119`. All 92 existing stashes were preserved. Local `main` remains at `9f15293b2d3960d9eeee567d2e50bd60dcf0df80`. No upstream PR or source branch was changed, and nothing was pushed. The fork's `megamerge` remains the handoff publication destination when explicitly requested.

## Local commits on top: agent sessions prototype

Added 2026-12-10, without a rebuild: the base, the 31 PR heads and their local merges above are unchanged. The agent-sessions prototype sits on top of megamerge's previous tip `1b3cdb693b00cbe2408a0729f1ff2890fe3c3345` as a linear run of ordinary commits, not as a merged PR head: it was developed against megamerge, not against `main`, so there is no upstream PR to record yet.

```
upstream main 3f7c7fb772
  + 31 PR heads, one --no-ff merge each         <-- megamerge as rebuilt 2026-12-07 (tip 1b3cdb6)
  + 0cff10e to 711c957  43 commits              <-- memory + resume; alone: vito/dagger tmp/agent-sessions
  + 3bc6566 to bcad759   5 commits              <-- module identity across workspace edits
  + this section                                <-- vito/dagger tmp/agent-sessions-module-identity
```

- What it is: engine memory released during a long `dagger agent` session (owner scopes for cache result ownership, per-step release, a committed conversation detached from its history, request-scope headers the TUI uses, workspace modules released with their memo, a larger per-entry prune estimate), resume that finds the conversation in the cache instead of replaying it and survives a killed engine process (`LLM` saved with the store, retained results saved while running, an `internal/fastbolt` redo journal), and modules shared across the versions of a Git value workspace.
- Deploy the engine and the CLI together (`hack/dev`): an older CLI sends none of the request-scope headers.
- The persistence schema version is still megamerge's (`27`), on purpose, although these commits add to what a store holds (an `LLM` payload family, held dependencies in the saved envelope, a second store for retained results): moving between megamerge and this engine on the same state resets nothing. An engine without these commits may fail to read what this one saved; clear its state by hand if it does. Raise the version when these become PRs against `main`.
- Engine switches (environment, restart needed): `_DAGGER_NO_SCOPED_RELEASE=1`, `_DAGGER_NO_CONVERSATION_DETACH=1`, `_EXPERIMENTAL_DAGGER_CRASH_RECOVERY_TOKEN=` (empty: no journal, no crash recovery). The module-identity change has no switch: to go without it, use `tmp/agent-sessions` (711c957).
- At the next recreate: these commits are not a PR head, so the rebuild procedure does not carry them. Either replay them onto the rebuilt branch (`git rebase --onto <new megamerge> 1b3cdb6 <this tip>`, or cherry-pick the range) and expect conflicts in `dagql/`, `core/` and `engine/server/` if the base moved there, or first split them into PRs against `main` and record those in the table like any other. Drop this section once they are PR heads.
- Not validated here: no build or test was run when recording this. The tests named in the commits were run by the agents that wrote them, against megamerge `1b3cdb6`.

## Historical foundation

This branch originally started as `upstream/main` with #14345 merged fast-forward. The original foundation is preserved at `backup/main-before-megamerge-20261004` (`fb1ca4d899c27040e9e28b16340a276d9924bb50`). The integration branch was later renamed `megamerge`. #14479 corrects the original request for #11479.

The twelve-layer engine telemetry stack supersedes #14345; its older terminal disk cache, primary-output spool, and archive implementation are not separately merged. Closed #14715 is replaced by #15154. The local “use artifact agents/editor” override remains dropped.

## Dropped PR

[#15163](https://github.com/dagger/dagger/pull/15163) is closed and was explicitly dropped from the merge set. Its former head `efcfc7a313d6dac37690e60b27bd18745ada7d94` is not an ancestor of this rebuild. The approval stack now starts with #15169 against main. Current host-secret and hostless-client behavior comes from the refreshed stack; the old #15163 integration was not reapplied.

## Open upstream PRs merged locally

Rows are in merge order. #15297 extends #14393 at the top of the approval/prompt stack. GitHub state, titles, bases, and heads were refreshed for this rebuild and open heads were rechecked after integration.

| PR | Title | Head branch | PR base | Included head | Local merge |
| --- | --- | --- | --- | --- | --- |
| [#14545](https://github.com/dagger/dagger/pull/14545) | workspace: cap captured bundles, drop the split-and-rejoin | `vito/cap-capture-bundles` | `main` | `78d02073a740498671cd357c3dfc561ffcd7b8d7` | `1f2a5b348e94` |
| [#14997](https://github.com/dagger/dagger/pull/14997) | Tidy the agent roster: lineage for nested clients, focus-relative strip | `agent-roster-lineage` | `main` | `2795597fa65dbf5032dd3106f064792482cd6768` | `cd4aa9028ffa` |
| [#15169](https://github.com/dagger/dagger/pull/15169) | engine: scoped approval grants (once/session/forever) | `approval-grants` | `main` | `2e1b432fac1eb2f399aa36aa1fdb56a7f6ae00ad` | `4316edd7983f` |
| [#15171](https://github.com/dagger/dagger/pull/15171) | idtui: inline approvals under the asking tool call | `approval-inline-tui` | `approval-grants` | `ffd6271292d4ded16f69ff142191bc94a6517143` | `e2493e4dfe60` |
| [#15172](https://github.com/dagger/dagger/pull/15172) | engine: ask before agents read host secrets | `approval-secrets` | `approval-inline-tui` | `ef5ff9350d465a39bde89b41add92d0f2461c7dc` | `356081815e75` |
| [#15173](https://github.com/dagger/dagger/pull/15173) | core: ask before using the user's Git identity | `approval-git-identity` | `approval-secrets` | `6cf6e339d23b177d10b6b7baeab7d986ce7fd672` | `5f788e591265` |
| [#15174](https://github.com/dagger/dagger/pull/15174) | idtui: desktop notifications for approvals and turn ends | `tui-notifications` | `approval-git-identity` | `ce39043407b52f10e723654fbe606f6c955da77f` | `048388fe7270` |
| [#15175](https://github.com/dagger/dagger/pull/15175) | engine: only prompt for default-branch pushes | `push-default-branch-only` | `tui-notifications` | `f9caf97c3b1cb9aa04b5b09eab709b0d157e2eed` | `ac6f14738981` |
| [#15178](https://github.com/dagger/dagger/pull/15178) | engine: route every engine prompt through the prompt broker | `prompt-broker` | `push-default-branch-only` | `105e34a1f1d4fe193957e29c842e12df92a0cf4b` | `8ec31fb7c991` |
| [#15179](https://github.com/dagger/dagger/pull/15179) | core: add Query.prompt | `prompt-api` | `prompt-broker` | `667cfd528ff0edb34269ed9e43af6f016ed3fc18` | `17cae46c8c3c` |
| [#14393](https://github.com/dagger/dagger/pull/14393) | engine: ask nested CLIs that own their host | `vito/nested-cli-prompts` | `prompt-api` | `0d0d08b77fc9e304ff8fe72f1332e9e99cc782d3` | `c8e54eede81c` |
| [#15244](https://github.com/dagger/dagger/pull/15244) | core: glob workspace trees without a select | `workspace-glob-memory` | `main` | `8b86656053ced843d7bd18e6ec2ab8a6ec706d3f` | `66220321f364` |
| [#15245](https://github.com/dagger/dagger/pull/15245) | core: bound search results and memory | `search-safeguards` | `main` | `919623586705eb3a6948f21a38f837b0aa1c843f` | `4f5aebdaadfc` |
| [#15271](https://github.com/dagger/dagger/pull/15271) | TUI: interleave agent logs; scope agent-local spans to their tab | `tui-interleave-agent-logs` | `main` | `8b9ac2f3d67c82394d51e5f862bfdcd434b260ef` | `1063bc29bafa` |
| [#15297](https://github.com/dagger/dagger/pull/15297) | engine: ask the owner before agents reach host sockets, ports, SSH keys | `approval-host-sockets` | `vito/nested-cli-prompts` | `4f986a49e2ff2c007aaf19c02c1807231fbc8470` | `4579afc20d5b` |
| [#15295](https://github.com/dagger/dagger/pull/15295) | telemetry: deliver call payloads of untraced calls | `untraced-call-payloads` | `main` | `5c5d7239615db0b15caea9f554a7a6db1b57d41a` | `468c093e685a` |
| [#15292](https://github.com/dagger/dagger/pull/15292) | idtui: distinguish tests awaiting attribution | `fix-folded-test-attribution-15293` | `main` | `17f58408221e8d6c7d947d376397b823aa87462d` | `049be2cc3e44` |
| [#15291](https://github.com/dagger/dagger/pull/15291) | engine: bound live span query frames by encoded size | `fix/live-span-query-frame-bytes-e4fa1f2` | `main` | `e4fa1f24b83bea6e4519ff0e2725b2b5545efd4d` | `8a53512be266` |
| [#15282](https://github.com/dagger/dagger/pull/15282) | core: record request-scoped provider usage | `feat/request-scoped-llm-usage` | `main` | `3b0800fbd3edfff58fdbd10118c1d188fa0d2492` | `59d39c92de4d` |
| [#15322](https://github.com/dagger/dagger/pull/15322) | dagui: credit late parents without per-span walks | `dagui-late-parent-walks` | `fix-folded-test-attribution-15293` | `50a9963af50a523522c086acb01a8a616a8d16ac` | `fe59497b440e` |
| [#15324](https://github.com/dagger/dagger/pull/15324) | dagui: invalidate scoped test views by ancestry | `dagui-scoped-test-view-invalidation` | `main` | `853b510b493d2c403efbff8ba8281ebe537dbe9d` | `e422583df047` |
| [#15320](https://github.com/dagger/dagger/pull/15320) | agent: close the engine session while idle | `agent-idle-disconnect` | `main` | `7505676670af3fdeacd67a99665888570125e206` | `18ed58447388` |
| [#15340](https://github.com/dagger/dagger/pull/15340) | core: bump impersonated Claude Code to 2.1.337 | `vito/bump-claude-code-2.1.337` | `main` | `1b5fb2bd3fbb6121c40a8a3748dafdaea21db928` | `35de7b76c777` |
| [#15345](https://github.com/dagger/dagger/pull/15345) | dagui: keep roll-up counts off install sites; budget row waits and fold fills | `dagui-additive-rollups` | `dagui-late-parent-walks` | `8211e08558325652e7974353958319288c295269` | `8c04ee2a2150` |
| [#15294](https://github.com/dagger/dagger/pull/15294) | core: attribute a check's function to its check | `check-run-attribution` | `main` | `25b048a6d8b4d796c73ac04a8ae423a426ec217f` | `24d5a584fbaf` |
| [#15300](https://github.com/dagger/dagger/pull/15300) | idtui: golden coverage for check and generate | `golden-high-level-commands` | `check-run-attribution` | `1cefca7f25bfa36a31253ba233db9e4c33bdb42a` | `3fd4267115b3` |
| [#15257](https://github.com/dagger/dagger/pull/15257) | dagui: share DAG-address and collection table model with Cloud | `dagui-dag-address` | `golden-high-level-commands` | `81eb7ac61a24206e2fdf59dd9c7e7bd266f763db` | `a0bf1735113b` |
| [#15303](https://github.com/dagger/dagger/pull/15303) | idtui: show what each generator changed | `generate-changes` | `dagui-dag-address` | `5e518c364652db70eb253d2622a871406393f63a` | `5bb3d864a67c` |
| [#15304](https://github.com/dagger/dagger/pull/15304) | idtui: suggest reruns with the CLI's own flags | `rerun-cli-flags` | `generate-changes` | `867459fcaedc3f8ba0b374b486c3d6b535799080` | `9abb8374a560` |
| [#15306](https://github.com/dagger/dagger/pull/15306) | idtui: render list elements as indexes | `tui-list-indexes` | `rerun-cli-flags` | `661cf591baee4a8fda7432e5458c394ab801d64c` | `2478acde0d7e` |
| [#15307](https://github.com/dagger/dagger/pull/15307) | dagui: collapse same-shape sibling calls | `same-shape-collapse` | `tui-list-indexes` | `4cdd6ac6925a6cdf4cc149ba1d401a65d53e9f04` | `8de03b856151` |

## Integration resolutions

- #15304 conflicts with existing interrupt setup in `internal/cmd/dagger/main.go`. In `configureProgressOptions`, retain both `opts.OnInterrupt = func() { interrupts.interrupt() }` and `opts.RerunCommand = rerunCommands.lookup`. The other six newly added stack layers merged cleanly.

- #14997 against landed Dang tools: preserve agent lineage, inert attachables, and caller agent identity in client scope snapshots, metadata reconstruction, cloning, and delegation. Both conflict inputs for `engine/client_scope.go` were identical to the prior rebuild, so its inspected resolution was reused.
- #15171 against #14997: combine inline approval indicators with the focus-relative roster. Include approval generation in memoization and bubble hidden agents' pending approvals to the nearest visible ancestor's needs-you count.
- #15172 carries the resource-lifetime and function-error resolution in its rebased PR head. Against the remote-cache base, retain upstream `FunctionCall.CallerRecipe` and `ReadScope` helpers alongside `MarkOwnerSecretRead` and `OwnerSecretRead`. Preserve the combined behavior: retain both `FunctionCall.borrowed` and `FunctionCall.ownerSecretRead` with their respective helpers and imports. Keep upstream `functionCallReturnError` alongside `declineOwnerSecretReuse`; error origin handling and secret-derived cache restrictions serve separate purposes. Preserve the new module-process call-digest handling.
- #14393 carries the CLI test import resolution in its rebased PR head. Its new nested-attachables capability marker conflicted with upstream interrupt endpoint constants in `engine/consts.go`; preserve both groups. Keep both the `log/slog` alias and `os/exec` imports in `internal/cmd/dagger/engine_test.go`.
- Retained local-only fix `6e81e9fa61f218556ac03ef00b79ed223f5fde13` (formerly `a4fc627922ab314a9fc7eda2b752eebe06a4b1b0`): in `focusAgentThen`, the call-history fetch callback must retry against `fe.agentRosterOrder()`, not `fe.agentRosterEntries()`. Upstream's lazy recipe fetch auto-merges cleanly with #14997, but searching only visible tabs silently loses requests to focus hidden agents reached by cycling or ID. Reapply this adaptation when rebuilding if the source still needs it.
- Now inherited from #14474/#14464 and telemetry: nested tool output, ReadTrace transcript summaries and transcript-view pointers, hidden sub-agent conversations, on-demand TUI log reads, and the single `subAgentConversationPointer` helper. These no longer require local merge resolutions.
- Now inherited from #15182: streaming tool arguments, framed-rollup width fitting alongside `TraceCommand`, unloaded-log search and reflow coverage, and the wrapped test-log API correction. In `dagql/idtui/frontend_tests.go`, `TestView.renderTestSummaryLogs` calls `errorWindowLines(out, rows, indent, tv.TraceCommand, traceLogsHintTarget(entry.span))` in its `final && wrap` branch. Do not reintroduce stale `tv.TraceID` or `cloudLogsHintTarget` references or blindly cherry-pick historical fix `6e0eedfe0dbda6df0dd325f43c56176c9175226e`.
- Inherited from telemetry: sequential full archive replay without an index alongside indexed reads; checkpoint recovery and conversation salvage alongside ReadTrace transcripts; bounded row-ID deduplication with replay-warning state and placement-aware filtering. These were not reapplied from old integration commits.

- #15271 against the approval/notification stack: keep both pending-approval state and interleaved-log state in the frontend, plus the terminal-focus and program-status listeners and primary-log timestamp setup. The log segments contribute to `topGapCounts`, preserving approval row positions.

- #15174 user-config documentation: retain upstream’s stop-timeout section alongside the PR’s desktop-notification, agent program-status, and terminal-restart resume sections. Frontend resolutions retain upstream’s graceful/forced interrupt handling alongside approvals and interleaved logs.

- #15320 against #14997: retain both the agent-lineage helpers (`linkAgentParents`, `agentParent`, `noteAgentAncestry`) and the parked-session helpers (`SetSessionParked`, `newerAgentRecord`) in `dagql/dagui/agents.go`. Keep both `agentAncestryGaps` and `parkedSessions` in `DB`. The automatically merged session code retains nested-client prompt ownership and agent-scoped log/span attribution.

- #15320 against the expanded #15174: keep both `resumable`/`exited` callbacks and the engine/idle-disconnect settings in `interactivePromptModeOpts`. Install the resume callback and start the parker independently. Keep `exitRequested`/`afterPrompt` alongside the parker and reconnect helpers in `shellCallHandler`. Preserve `DB.LiveTraceID` and `DB.SessionTitle` for terminal status reporting while retaining agent lineage and parking helpers.
- Formatting-only follow-up `4ad2d3a05ceae2e1eb2eb5372dc411c8c99e0679` aligns frontend fields after the automatic merge of resume and parking state.

- #15173 against the remote-cache base: preserve `identifyModuleSourceResults(identifyWorkspaceResults(...))` around workspace field registration while retaining version-gated Git identity documentation and fields.
- #15295 against the remote-cache base: apply `hostedRequest(tracedRequest(req))` before adding caller recipe and read-scope contexts. Keep nested-client ownership metadata and the resulting request when dispatching to the handler.
- Refreshed #15320 against #15291: use `record.setLiveTelemetryHeaders` to advertise continuation while retaining `writeSpanQueryFrames` and encoded-size bounds. In `liveFold`, keep both `goneReason` and upstream `goneInView`, preserving the reason for store loss and event-loop ordering of earlier fill callbacks.

## Current additions and retained fixes

- The seven-layer stack adds check function attribution (#15294), golden coverage for check/generate (#15300), shared DAG-address and collection table models (#15257), per-generator change display (#15303), rerun suggestions using CLI flags (#15304), list element indexes (#15306), and collapsing same-shape sibling calls (#15307). Each layer is included as a separate local merge in dependency order. Collapse is enabled for the interactive human TUI; printed and agent reports retain individual rows. Upstream golden output is preserved, including the trailing blank line in `dagql/idtui/testdata/TestTelemetry/TestGolden/sdks/dang/check-list-cli`.

- #15345 (stacked on #15322) keeps roll-up counts off lazy evaluation install sites while retaining failure, cancellation, and pending propagation. Row-wait invalidation and fold-fill ingestion now respect time budgets. Its latest `8211e0855832` commit finds an evaluated call without scanning, using blocker install-site indexing. It merged cleanly with the retained test-attribution, scoped test-view, and interleaved-log changes. No live-session performance measurement was performed here.

- #15340 updates `core/llm_anthropic.go` to impersonate Claude Code 2.1.337 for subscription OAuth requests. It merged cleanly.
- Refreshed #15174 adds OSC 7501 agent status and OSC 7577 terminal-restart resume reporting. Its rebased dependent approval/prompt PR heads are included in the table above.


- #15320 now includes `16c779bd44d5` (`agent: keep the session context while connected`). The previous head canceled the host services' context immediately after connecting, which could make workspace snapshot SSH discovery fail with the misleading “OpenSSH is required” error. The session now retains its context after `Connect` returns and ends it after session close; cancellation of the caller only bounds the connection attempt. The upstream regression tests for context survival and connection cancellation are included but were not run locally.

- #15324 invalidates scoped test views by ancestry and refreshes status-only aggregates in place. It merged cleanly with #15292 and #15322.
- #15320 closes idle agent engine sessions after `--idle-disconnect` (default 15 minutes) and reconnects on input, restoring agents under the same trace. Its refreshed implementation continues the previous telemetry store and archive across segments, retaining cursors and enabling folding and on-demand span/log/archive reads across reconnects. Resumed sessions can now park too. Nested clients, pinned client IDs, and engines without store-continuation support do not park. A fresh-store fallback makes earlier unread telemetry unavailable; exiting while parked skips final reads. These replace the earlier full-telemetry and single-segment limitations. No runtime validation was performed in this integration.


- #15322 (based on #15292) credits late parents without repeating per-span ancestry walks, reusing walk scratch space and memoizing ancestor reachability. It merged cleanly with the roster, folded-test attribution, and interleaved-log integrations.

- The refreshed stack includes lease-bound Git push authorization, the prompt API version gate at `v1.0.0-beta.31`, and SSH-agent authorization that returns the owner checkout remote for restored hostless calls. These come from the current PR heads.

- #15283 is now inherited from upstream: Catwalk v3, provider model defaults, reasoning metadata, and Responses transport handling. Do not separately merge its old head.
- Retained additions: #15297 adds host socket, port, and SSH-agent approval atop #14393; #15295 delivers untraced call payloads and parents bare nested queries; #15292 labels tests awaiting attribution; #15291 bounds live span query frames by encoded size; #15282 records request-scoped provider usage.
- #15295 preserves the nested-client prompt integration: the handler uses `hostedRequest(tracedRequest(req))` and retains nested-client ownership metadata. #15282 integrates with the provider models already landed through #15283.

- #15250 is now inherited from upstream, including folded-span search and opt-in DB update tracking. Its PR head is not separately merged.
- #15271 interleaves primary-span logs with the agent conversation and scopes agent-owned spans to the focused tab (including its workers). Its exact head and local merge are recorded above.
- #15244 (core: glob workspace trees without a select) and refreshed #15245 (core: bound search results and memory, now with updated API documentation) merged cleanly against the refreshed base and approval stack.
- The former `./hack/dev` builder-pin workaround is retired. Upstream now uses `dagger/go@v0.5.0` (`262b66dc9683ed6c2bcd55a8f5b85eff62b1c152`) in configuration and generated clients. GitHub ancestry confirms this release contains the linker-quoting fix from [dagger/go#107](https://github.com/dagger/go/pull/107), merged as `c40d1b4e410657d7cf3a04f358566263c2904cef`. The five local override files were checked to contain only the known pin substitutions, then replaced by upstream versions. Do not restore the old `8aba399bd27ba46ab51eb9011e9a75a1c85f338a` overrides. No dev build was run.
- #15202 (core: dedupe and bound schema builder memos) is now inherited from upstream; its old head is not separately merged.
- #14393 has been reworked as “engine: ask nested CLIs that own their host” and now depends on `prompt-api` (#15179). Its latest head was merged after the refreshed approval/prompt stack, replacing the earlier standalone nested-CLI prompt integration.
- #15178 routes every engine prompt through the prompt broker; #15179 adds Query.prompt. The approval stack includes scoped grants, inline approvals, secret-access and Git identity approval, desktop notifications, and default-branch push policy. It remains based away from explicitly dropped #15163.
- #14545 retains its unused-import and core SDK fixture fixes; #14997 retains its roster complexity cleanup. The full telemetry implementation and streaming-tool-argument support come from the upstream base.

## PRs inherited from upstream

The merge commits of these 69 tracked PRs are ancestors of the recorded base.

| PR | Title | Upstream merge |
| --- | --- | --- |
| [#14167](https://github.com/dagger/dagger/pull/14167) | fix(git): hold mirror locks only to copy objects out | `e119a8df8133` |
| [#14400](https://github.com/dagger/dagger/pull/14400) | perf(git): commit remote workspaces natively | `a34d69b2fcae` |
| [#14401](https://github.com/dagger/dagger/pull/14401) | perf(git): reuse approved host history on demand | `913c0faee9ff` |
| [#14427](https://github.com/dagger/dagger/pull/14427) | fix(workspace): handle SSH module source URLs | `228637c644f3` |
| [#14433](https://github.com/dagger/dagger/pull/14433) | fix(git): resolve missing refs through the upstream | `e2af618b27b8` |
| [#14448](https://github.com/dagger/dagger/pull/14448) | fix(git): keep plumbing output out of span logs | `30b6955ebc62` |
| [#14460](https://github.com/dagger/dagger/pull/14460) | mcp: record tool changesets as workspace patches | `f72cf717cb05` |
| [#14463](https://github.com/dagger/dagger/pull/14463) | core/llm: map effort to thinking budget on Haiku | `6425d070f895` |
| [#14465](https://github.com/dagger/dagger/pull/14465) | llm: send configuration once, in client metadata | `cf29e0e02e86` |
| [#14466](https://github.com/dagger/dagger/pull/14466) | core: apply, diff and merge changesets by their layers | `18504114ce90` |
| [#14473](https://github.com/dagger/dagger/pull/14473) | core: record tool state field-wise, not as its producing call | `b51271016844` |
| [#14479](https://github.com/dagger/dagger/pull/14479) | agent: fix subagent compact/branch and OTLP crash | `e9f9a3781044` |
| [#14488](https://github.com/dagger/dagger/pull/14488) | fix(core): let agents read private git URLs | `16155cdcae4b` |
| [#14498](https://github.com/dagger/dagger/pull/14498) | core/mcp: lift list-of-object tool args | `3fc43ec342d4` |
| [#14500](https://github.com/dagger/dagger/pull/14500) | core/mcp: run continuations in written position | `2228177a1c3d` |
| [#14504](https://github.com/dagger/dagger/pull/14504) | engine: don't log redirected withExec stdout/stderr | `69ac0c250395` |
| [#14514](https://github.com/dagger/dagger/pull/14514) | fix(core): resume agent sessions from private SSH checkouts | `33c6a589eae4` |
| [#14516](https://github.com/dagger/dagger/pull/14516) | workspace: carry user config in snapshots, add Workspace.withUserConfig | `2520b10e5a32` |
| [#14530](https://github.com/dagger/dagger/pull/14530) | workspace: prepare SSH auth for export destination | `0c586690122c` |
| [#14531](https://github.com/dagger/dagger/pull/14531) | workspace: freeze Git workspaces as-is, bound embedded patches | `d84226110e84` |
| [#14541](https://github.com/dagger/dagger/pull/14541) | archive: tolerate a single oversized row | `91111cb8ff7f` |
| [#14542](https://github.com/dagger/dagger/pull/14542) | core: make workspace mounts writable | `ca60691bf322` |
| [#14546](https://github.com/dagger/dagger/pull/14546) | engine: keep handler error status codes; let nested clients read archives | `529efc519917` |
| [#14548](https://github.com/dagger/dagger/pull/14548) | tui console: salvage agents from broken traces | `a0a9b1f54b31` |
| [#14550](https://github.com/dagger/dagger/pull/14550) | idtui: stop live updates from scaling with session size | `55096f78e775` |
| [#14576](https://github.com/dagger/dagger/pull/14576) | core: speed up workspace git checkouts, pulls and merges | `1659c5690daa` |
| [#14618](https://github.com/dagger/dagger/pull/14618) | idtui: keep the render loop responsive on huge traces | `ca1912936ced` |
| [#14620](https://github.com/dagger/dagger/pull/14620) | dagui: cut span memory by more than half | `90f71a27c627` |
| [#14633](https://github.com/dagger/dagger/pull/14633) | dagui: place RowsView spans by local rules, not walk order | `0e3dd62eb490` |
| [#14634](https://github.com/dagger/dagger/pull/14634) | dagui: build only the trees a view shows; drop pacing | `f9d7e23a3272` |
| [#14637](https://github.com/dagger/dagger/pull/14637) | agents: compose expertise with owning identity | `6c28af7993e2` |
| [#14703](https://github.com/dagger/dagger/pull/14703) | Print the patch when a generator's /stale check fails | `ef5b22d62674` |
| [#14712](https://github.com/dagger/dagger/pull/14712) | git: add GitCommit.treeSHA and diff changes with diff-tree | `18d51f8291ea` |
| [#14716](https://github.com/dagger/dagger/pull/14716) | idtui: render markdown with glamour v2 | `62ea36621aaf` |
| [#14719](https://github.com/dagger/dagger/pull/14719) | idtui: skip agent roster rebuild when unchanged | `0ba7c4c7c291` |
| [#14739](https://github.com/dagger/dagger/pull/14739) | dagui: scope test views via the ancestry index | `49065f5de3d0` |
| [#14891](https://github.com/dagger/dagger/pull/14891) | core: name modules by version, GraphQL-style field casing | `7e9eaacc376e` |
| [#14895](https://github.com/dagger/dagger/pull/14895) | core: rename the core API to GraphQL casing | `7e9eaacc376e` |
| [#14902](https://github.com/dagger/dagger/pull/14902) | core: version entrypoint modules via dang.toml | `7e9eaacc376e` |
| [#14930](https://github.com/dagger/dagger/pull/14930) | engine: send Cloud metrics with delta temporality | `49caafb5af34` |
| [#14958](https://github.com/dagger/dagger/pull/14958) | core: version Dang modules via dang.toml, one Dang library | `7e9eaacc376e` |
| [#14959](https://github.com/dagger/dagger/pull/14959) | core: add clientVersion to client schemas | `7e9eaacc376e` |
| [#14996](https://github.com/dagger/dagger/pull/14996) | core: add ModuleSource.naming for SDK codegen | `7e9eaacc376e` |
| [#15053](https://github.com/dagger/dagger/pull/15053) | agent: integrate provider setup and fix model switching | `a45241b20a5e` |
| [#15058](https://github.com/dagger/dagger/pull/15058) | agent: handle slash commands outside prompt queues | `a45241b20a5e` |
| [#15080](https://github.com/dagger/dagger/pull/15080) | Fresh `dagger check -l` of dagger/dagger in under 5 s: per-package Go builds, a pre-warmed engine cache, and faster module loading and check planning | `99773d51b765` |
| [#15100](https://github.com/dagger/dagger/pull/15100) | cli: fix memory, duplicate logs and dropped collector spans; fix two dagger check reports | `ce1dcebcd55a` |
| [#15128](https://github.com/dagger/dagger/pull/15128) | dang: bump vito/dang to v2.4.1 | `057dd6458b5c` |
| [#15138](https://github.com/dagger/dagger/pull/15138) | git: fetch to expand short SHAs, and record the full SHA | `917e4e2ba87d` |
| [#15156](https://github.com/dagger/dagger/pull/15156) | llm: add DangCheck and DangEval builtin tools | `2a385e9049da` |
| [#15164](https://github.com/dagger/dagger/pull/15164) | Render Dang tool calls as code in dagger agent | `2a385e9049da` |
| [#14793](https://github.com/dagger/dagger/pull/14793) | telemetry: engine store and Cloud as equivalent trace sources | `d8e43b54632d` |
| [#14794](https://github.com/dagger/dagger/pull/14794) | telemetry: retain every session's telemetry by trace | `d8e43b54632d` |
| [#14795](https://github.com/dagger/dagger/pull/14795) | telemetry: lazy historical log display for agent -r | `d8e43b54632d` |
| [#14796](https://github.com/dagger/dagger/pull/14796) | telemetry: on-demand live log reads, presence push, search | `d8e43b54632d` |
| [#14797](https://github.com/dagger/dagger/pull/14797) | telemetry: hand the CLI's own telemetry to the engine; engine alone publishes to Cloud | `d8e43b54632d` |
| [#14798](https://github.com/dagger/dagger/pull/14798) | telemetry: live TUI reads log bodies on demand | `d8e43b54632d` |
| [#14799](https://github.com/dagger/dagger/pull/14799) | telemetry: settle live log exit with the barrier; interruptible reads | `d8e43b54632d` |
| [#14800](https://github.com/dagger/dagger/pull/14800) | telemetry: bound TUI log memory, page and search unloaded logs | `d8e43b54632d` |
| [#15019](https://github.com/dagger/dagger/pull/15019) | telemetry: resume agents without backfilling history | `d8e43b54632d` |
| [#15023](https://github.com/dagger/dagger/pull/15023) | telemetry: read one-shot log queries by index | `d8e43b54632d` |
| [#15154](https://github.com/dagger/dagger/pull/15154) | core: read agent transcripts with ReadTrace | `d8e43b54632d` |
| [#15184](https://github.com/dagger/dagger/pull/15184) | telemetry: dedupe live log rows by row ID | `d8e43b54632d` |
| [#14474](https://github.com/dagger/dagger/pull/14474) | core/mcp: keep nested output in tool results | `00223de1e824` |
| [#14464](https://github.com/dagger/dagger/pull/14464) | core/mcp: keep sub-agent chats out of tool results | `35dc8331966f` |
| [#15182](https://github.com/dagger/dagger/pull/15182) | idtui: render tool calls while args stream | `ff79c03d26e1` |
| [#15202](https://github.com/dagger/dagger/pull/15202) | core: dedupe and bound schema builder memos | `195e4ff7bae2` |
| [#15250](https://github.com/dagger/dagger/pull/15250) | dagui: fold spans the CLI never renders | `e13e9a4fe3cd` |
| [#15283](https://github.com/dagger/dagger/pull/15283) | llm: refresh Catwalk and provider models | `ba6b630b0bfb` |


## Validation and limits

Verified that the fetched base and all 31 captured open PR heads are ancestors of the branch, with each head recorded as the second parent of its own local merge commit. All 69 inherited PR merge commits are ancestors of the base. The unchanged base and 24 existing heads allowed retaining the previous integration prefix, including the hidden-agent focus fix and frontend formatting follow-up. All seven new heads form the recorded dependency chain. Only #15304 required a conflict resolution, combining rerun-command and interrupt callbacks. Open PR states and heads were rechecked after integration.

Checked that the dropped heads of #14345 (`9cdc9a698c4ad5dde180b4f1fded158374837de2`), #14715 (`8be12a16bfac965cc1ec0ee58c108b29caf9d87f`), and #15163 (`efcfc7a313d6dac37690e60b27bd18745ada7d94`) remain outside the result's ancestry. The superseded diagnostics commit `598c401a54` and known artifact-editor overrides `2806c8cdf7` and `30f276b6ec` are also absent.

Git whitespace checks passed except for the upstream golden output's trailing blank line noted above, verified byte-for-byte against the stack head and deliberately retained. Files changed from the base contain no conflict markers or duplicate top-level Go function names within a file (excluding legal repeated `init` declarations). The new resolution was formatted and inspected; prior focus, approval, session-lifetime, and wrapped-log adaptations remain present. Local edits were reapplied byte-for-byte, local `main` is unchanged, and all existing stashes are intact.

No builds, tests, full lint suite, or CI polling were run, per the dogfooding preference. These source checks do not establish compilation or runtime correctness. Nothing was pushed.
