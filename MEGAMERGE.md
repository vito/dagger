# Local megamerge branch

Last rebuilt: 2026-12-12.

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

Local `megamerge` is based on freshly fetched `origin/main` at `e15e7930b8208d1b1c9c725380a0066c4c5f5531`. **31 tracked PRs are open and merged locally; 72 are inherited from upstream.** This rebuild adds #15488 (opt-in prompt queue for headless sessions) at `ca3ac6c0b365520bd2fb24d98c3fb1cd7be3e97c` and refreshes #15479 to `7dfa1189dabb36817c164f4550c73881c1f58463`, including cross-session conversation data reads. The base and first 29 retained heads were unchanged, so their integration prefix was reused through #15480; #15479 and #15488 were merged afterward. All retained states and heads were refreshed. `origin` is `dagger/dagger`; `vito` is the fork.

The previous tip `c12110afea624c64ab612cf83ce2e45236034b8b` is preserved at `backup/megamerge-before-rebuild-20261212-101307`. Tracked `dagger.lock` edits and untracked `dang.toml` and `prompt.dang` were preserved byte-for-byte. Original contents and the patch were saved outside the checkout at `/tmp/megamerge-20261212-101305`. All 95 existing stashes were preserved. Local `main` remains at `9f15293b2d3960d9eeee567d2e50bd60dcf0df80`. No upstream PR or source branch was changed, and nothing was pushed. The fork's `megamerge` remains the handoff publication destination when explicitly requested.

## Historical foundation

This branch originally started as `upstream/main` with #14345 merged fast-forward. The original foundation is preserved at `backup/main-before-megamerge-20261004` (`fb1ca4d899c27040e9e28b16340a276d9924bb50`). The integration branch was later renamed `megamerge`. #14479 corrects the original request for #11479.

The twelve-layer engine telemetry stack supersedes #14345; its older terminal disk cache, primary-output spool, and archive implementation are not separately merged. Closed #14715 is replaced by #15154. The local “use artifact agents/editor” override remains dropped.

## Dropped PR

[#15163](https://github.com/dagger/dagger/pull/15163) is closed and was explicitly dropped from the merge set. Its former head `efcfc7a313d6dac37690e60b27bd18745ada7d94` is not an ancestor of this rebuild. The retained approval stack now starts with #15172 against main; #15169 and #15171 are inherited. Current host-secret and hostless-client behavior comes from the refreshed stack; the old #15163 integration was not reapplied.

## Open upstream PRs merged locally

Rows are in merge order. #15297 extends #14393 at the top of the approval/prompt stack. GitHub state, titles, bases, and heads were refreshed for this rebuild and open heads were rechecked after integration.

| PR | Title | Head branch | PR base | Included head | Local merge |
| --- | --- | --- | --- | --- | --- |
| [#14545](https://github.com/dagger/dagger/pull/14545) | workspace: cap captured bundles, drop the split-and-rejoin | `vito/cap-capture-bundles` | `main` | `78d02073a740498671cd357c3dfc561ffcd7b8d7` | `b6842f570921` |
| [#15172](https://github.com/dagger/dagger/pull/15172) | engine: ask before agents read host secrets | `approval-secrets` | `main` | `037b1a614cc00503641da2adf72361e73d86b8ad` | `67c082d41879` |
| [#15173](https://github.com/dagger/dagger/pull/15173) | core: ask before using the user's Git identity | `approval-git-identity` | `approval-secrets` | `3c841f8d424edcb0502cabbe02b8c37562116c95` | `36279cfad1eb` |
| [#15174](https://github.com/dagger/dagger/pull/15174) | idtui: desktop notifications for approvals and turn ends | `tui-notifications` | `approval-git-identity` | `5de7dbd06e92a50ff66a99da07bb41d949834bf9` | `416760918796` |
| [#15175](https://github.com/dagger/dagger/pull/15175) | engine: only prompt for default-branch pushes | `push-default-branch-only` | `tui-notifications` | `effe6f74361a07e2abed448ba867876f7a05fd2d` | `04c6ad7adbad` |
| [#15178](https://github.com/dagger/dagger/pull/15178) | engine: route every engine prompt through the prompt broker | `prompt-broker` | `push-default-branch-only` | `fe6f1573a8e7054d2538da8a09e5f3f6cfc5ca3d` | `9b9f55eb4dc3` |
| [#15179](https://github.com/dagger/dagger/pull/15179) | core: add Query.prompt | `prompt-api` | `prompt-broker` | `135fffc4acc10ba44612f893808be7d7d8b1a3ed` | `6c182e5bd754` |
| [#14393](https://github.com/dagger/dagger/pull/14393) | engine: ask nested CLIs that own their host | `vito/nested-cli-prompts` | `prompt-api` | `c15c7545a25d6a6a8cfc9a84918b3408c72fc075` | `f54b83a2cc57` |
| [#15244](https://github.com/dagger/dagger/pull/15244) | core: glob workspace trees without a select | `workspace-glob-memory` | `main` | `8b86656053ced843d7bd18e6ec2ab8a6ec706d3f` | `c9b69905737a` |
| [#15245](https://github.com/dagger/dagger/pull/15245) | core: bound search results and memory | `search-safeguards` | `main` | `919623586705eb3a6948f21a38f837b0aa1c843f` | `180d929c5821` |
| [#15271](https://github.com/dagger/dagger/pull/15271) | TUI: interleave agent logs; scope agent-local spans to their tab | `tui-interleave-agent-logs` | `main` | `8b9ac2f3d67c82394d51e5f862bfdcd434b260ef` | `f94b5e3bfb51` |
| [#15297](https://github.com/dagger/dagger/pull/15297) | engine: ask the owner before agents reach host sockets, ports, SSH keys | `approval-host-sockets` | `vito/nested-cli-prompts` | `901e09639c80bd7a20a87ee41b6f643c1bc3a383` | `d84f446f6c22` |
| [#15295](https://github.com/dagger/dagger/pull/15295) | telemetry: deliver call payloads of untraced calls | `untraced-call-payloads` | `main` | `5c5d7239615db0b15caea9f554a7a6db1b57d41a` | `a119c51e2775` |
| [#15292](https://github.com/dagger/dagger/pull/15292) | idtui: distinguish tests awaiting attribution | `fix-folded-test-attribution-15293` | `main` | `17f58408221e8d6c7d947d376397b823aa87462d` | `80cd9425cd18` |
| [#15291](https://github.com/dagger/dagger/pull/15291) | engine: bound live span query frames by encoded size | `fix/live-span-query-frame-bytes-e4fa1f2` | `main` | `e4fa1f24b83bea6e4519ff0e2725b2b5545efd4d` | `af232d6990e1` |
| [#15282](https://github.com/dagger/dagger/pull/15282) | core: record request-scoped provider usage | `feat/request-scoped-llm-usage` | `main` | `3b0800fbd3edfff58fdbd10118c1d188fa0d2492` | `b616e15bffba` |
| [#15322](https://github.com/dagger/dagger/pull/15322) | dagui: credit late parents without per-span walks | `dagui-late-parent-walks` | `fix-folded-test-attribution-15293` | `50a9963af50a523522c086acb01a8a616a8d16ac` | `6a44dacd8969` |
| [#15324](https://github.com/dagger/dagger/pull/15324) | dagui: invalidate scoped test views by ancestry | `dagui-scoped-test-view-invalidation` | `main` | `853b510b493d2c403efbff8ba8281ebe537dbe9d` | `0774d5b54fc7` |
| [#15320](https://github.com/dagger/dagger/pull/15320) | agent: close the engine session while idle | `agent-idle-disconnect` | `main` | `d9900882c2416cf19fec2194dbac236137452fb8` | `a9da04c5c5d4` |
| [#15340](https://github.com/dagger/dagger/pull/15340) | core: bump impersonated Claude Code to 2.1.337 | `vito/bump-claude-code-2.1.337` | `main` | `ea907a3b8503f5fb0d14130c67d102c23e6ab255` | `21ae3eaa92cf` |
| [#15345](https://github.com/dagger/dagger/pull/15345) | dagui: keep roll-up counts off install sites; budget row waits and fold fills | `dagui-additive-rollups` | `dagui-late-parent-walks` | `8211e08558325652e7974353958319288c295269` | `52c34046256c` |
| [#15294](https://github.com/dagger/dagger/pull/15294) | core: attribute a check's function to its check | `check-run-attribution` | `main` | `25b048a6d8b4d796c73ac04a8ae423a426ec217f` | `f7ea57d2bb0d` |
| [#15300](https://github.com/dagger/dagger/pull/15300) | idtui: golden coverage for check and generate | `golden-high-level-commands` | `check-run-attribution` | `1cefca7f25bfa36a31253ba233db9e4c33bdb42a` | `96c5aac17415` |
| [#15257](https://github.com/dagger/dagger/pull/15257) | dagui: share DAG-address and collection table model with Cloud | `dagui-dag-address` | `golden-high-level-commands` | `81eb7ac61a24206e2fdf59dd9c7e7bd266f763db` | `487926355897` |
| [#15303](https://github.com/dagger/dagger/pull/15303) | idtui: show what each generator changed | `generate-changes` | `dagui-dag-address` | `5e518c364652db70eb253d2622a871406393f63a` | `68fb81bf91d3` |
| [#15304](https://github.com/dagger/dagger/pull/15304) | idtui: suggest reruns with the CLI's own flags | `rerun-cli-flags` | `generate-changes` | `867459fcaedc3f8ba0b374b486c3d6b535799080` | `fcd66af72cff` |
| [#15306](https://github.com/dagger/dagger/pull/15306) | idtui: render list elements as indexes | `tui-list-indexes` | `rerun-cli-flags` | `661cf591baee4a8fda7432e5458c394ab801d64c` | `59e03bda1ba6` |
| [#15307](https://github.com/dagger/dagger/pull/15307) | dagui: collapse same-shape sibling calls | `same-shape-collapse` | `tui-list-indexes` | `4cdd6ac6925a6cdf4cc149ba1d401a65d53e9f04` | `84d1d7f9deed` |
| [#15480](https://github.com/dagger/dagger/pull/15480) | agent: keep sessions' memory bounded and resume without replay | `agent-session-retention` | `approval-host-sockets` | `28f5e59126ce150e500afebcb8a1632ea8cafd2a` | `bf2dc54cc248` |
| [#15479](https://github.com/dagger/dagger/pull/15479) | agents: look up live agents across sessions (Query.agent) | `agent-cross-session-lookup` | `main` | `7dfa1189dabb36817c164f4550c73881c1f58463` | `f375242d1033` |
| [#15488](https://github.com/dagger/dagger/pull/15488) | engine: serve an opt-in prompt queue for headless sessions | `prompt-queue` | `agent-session-retention` | `ca3ac6c0b365520bd2fb24d98c3fb1cd7be3e97c` | `376a709998b6` |

## Integration resolutions

- #15488 against #15320: retain both `ArchiveContinuationToken` and `PromptQueue` in `Client.clientMetadata()`. Nested request metadata still clears `PromptQueue`; the queue routes remain alongside existing archive/session handlers.
- Refreshed #15479: preserve its new foreign-snapshot error guidance and call `rt.ComposedSnapshot(ctx)` in both the schema snapshot resolver and the new `AgentRuntimes.Conversation` reader. The latter arrived with the old no-argument signature and needed adaptation to #15480. The `core/agent.go` resolution was reused only after both input blobs matched the previous merge exactly.

- Retained build correction (`2e19d86a75`): `prepareCheckRerunCommands` must pass `ws` as the third argument to `commandArtifactTargets`. Upstream added the workspace parameter; the #15304 call site retained the older signature. All other call sites already pass their workspace. This correction was inspected and whitespace-checked without running builds or tests.

- #15245: retain upstream's `layercopy` import in `core/schema/workspace.go`, dropping the telemetry import whose uses the PR removes.
- #15271: keep inline approval state alongside interleaved-log state, and both terminal focus/status listeners alongside `logs.markTimes`. Preserve the interleaved log contributions to `topGapCounts`.
- #15295: retain `hostedRequest(tracedRequest(req))` before caller recipe/read-scope contexts and nested-client ownership metadata. The prior resolution in `engine/engineutil/executor_spec.go` was reused only after both conflict input blobs matched exactly.
- #15320: preserve lineage helpers and `agentAncestryGaps` alongside parked-session helpers and `parkedSessions`; keep resume/exit callbacks alongside idle-disconnect options and the parker. Preserve telemetry continuation headers with encoded-size span frame limits, and both `goneReason` and `goneInView` in the fold. Four previous file resolutions were reused after exact comparison of both inputs; the DB fields and shell handler were combined against the current source.
- #15257 against upstream's matrix-address changes: preserve matrix labels through `surfacedArtifactLabel` before applying compact legacy-address labels. Keep trace-based CI reruns for matrix groups, CI-only early-return behavior, failed-generator reruns, and the additive rerun hook. Preserve shell-safe quoting. Keep current matrix documentation and integration expectations instead of restoring old path-based output. The shared `dagui.ParseAddress` now reads matrix fragments and their dimensions, so collection tables do not treat the fragment and all its keys as one path.
- #15303: keep upstream's ordered `startGate` and group lifecycle around artifact jobs. Release the slot before the generator's `onEvaluated` callback. Thread that callback through upstream's extracted `runArtifactItems` helper; direct non-generator callers pass nil. Retain `dagaddress.SpanLabel` and the existing outer group wrapper, avoiding duplicate group completion.
- #15304: keep both interrupt and rerun callbacks in `configureProgressOptions`. Upstream replaced the old listing implementation, so keep the current matrix listing code and adapt `newRerunTable` to `readListedArtifacts`. Exact matrix identities map to commands produced by the current `artifactCLIArguments`; matrix commands use links, as the current CLI listing does. Retain workspace/module options and the legacy matcher for legacy identities. Read staleness paths through the current artifact reader. Keep shell-safe quoting for fallback commands and current matrix golden expectations. This replaces the obsolete `listedArtifactRows`, `prepareArtifactOutput`, and `readArtifactListPaths` dependencies from the PR.
- #15480 merged cleanly. Its reachable-agent filtering is in `executeRestoreGraph`, also called by #15320's idle rejoin, so the combined branch applies that filtering on both ordinary restore and idle reconnect.
- #15479 against #15480: use the same detached owner context for `rt.home` and `rt.retainCtx`. Preserve the cross-session snapshot ownership check, then call the updated `rt.ComposedSnapshot(ctx)` API. The engine's shared agent index and the retention/result-scope plumbing are both retained.
- Local focus fix `7bdabfd4ec`: after the lazy call-history fetch in `focusAgentThen`, retry across `fe.agentRosterOrder()`, not just visible `fe.agentRosterEntries()`. This adaptation is still needed even with #14997 inherited from upstream. Former fix `6e81e9fa61f218556ac03ef00b79ed223f5fde13` was cherry-picked after inspecting the current source.
- Local matrix compatibility follow-up `ab9867830f` records the shared address-parser adaptation and updated generator rerun fixture expectations. Reapply the behavior, not necessarily the commit, if future rebases still need it.

The rebased approval stack already carries the earlier resource-lifetime, owner-secret, workspace identification, and nested CLI import resolutions. Preserve `FunctionCall.borrowed`/`RequireSessionResourcesOf` with owner-secret tracking and `functionCallReturnError` with `declineOwnerSecretReuse`. Keep `identifyModuleSourceResults(identifyWorkspaceResults(...))` around workspace registration. No old whole-file resolutions were copied over changed inputs.

The wrapped test-log correction is inherited: `TestView.renderTestSummaryLogs` uses `tv.TraceCommand` and `traceLogsHintTarget(entry.span)`. Do not reintroduce `tv.TraceID` or `cloudLogsHintTarget`, or blindly cherry-pick historical fix `6e0eedfe0dbda6df0dd325f43c56176c9175226e`.

## Current additions and retained fixes

- #15488 adds `dagger session --prompt-queue`, authenticated HTTP list/answer endpoints and an SSE prompt stream. Prompts wait for an answer or caller cancellation. Nested clients cannot opt in. Persistent approval storage is the queue consumer's responsibility; the engine treats a forever answer as a session grant.
- Refreshed #15479 adds `Agent.messages`, `transcript`, `lastReply`, and `tokenUsage` for data-only reads across sessions, while snapshot/seed and conversation edits remain owner-only. Cached object-returning reads key on the committed conversation digest and recheck liveness.

- #15480 adds releasable result ownership scopes, detached committed conversations, retained agent state and live cache saves, bounded install spans, and restore without replay when retained state is available. Its persisted-cache schema is version 28: the first engine start on this build cold-starts the old local dagql cache once. The in-flight step and mailbox are not crash-persisted. Scope/retention behavior has not been run locally in this rebuild.
- #15479 adds experimental checked `Query.agent(handle:)` lookup across sessions, an engine-wide live-agent index, and incarnation-pinned references. Turns execute in the owning session. Cross-session snapshot/seed and conversation edits remain unsupported; agents retain the lifetime of their owning session. The handle is the capability, as documented by the PR.
- #15320 retains the session context while connected and ends it after close, avoiding the earlier misleading SSH-identity discovery error. Idle reconnect continues the telemetry store/archive, preserving cursors and on-demand reads; nested and pinned clients do not park. #15174's terminal status/resume callbacks remain integrated.
- #15322, #15324, and #15345 retain the late-parent ancestry, scoped test-view invalidation, and bounded rollup/fold processing changes. #15340 retains the Claude Code 2.1.337 impersonation update.
- The seven-layer check/TUI stack remains in dependency order: attribution (#15294), golden coverage (#15300), shared address/collection model (#15257), generator changes (#15303), rerun commands (#15304), list indexes (#15306), and same-shape sibling collapse (#15307). Interactive human views collapse siblings; printed and agent reports retain individual rows. Its old CLI assumptions needed the matrix adaptations above.
- The approval/prompt stack includes owner-secret and Git identity approval, terminal notifications, default-branch push policy, a unified prompt broker, Query.prompt, nested CLI prompt ownership, and host socket/port/SSH-key approval. #15163 remains explicitly dropped.
- #14545, #15244, and #15245 retain bundle capture, workspace glob, and search bounds. #15271 retains interleaved logs and agent-tab scoping. #15295 supplies untraced call payloads; #15292 preserves pending attribution; #15291 bounds span frames; #15282 records provider usage.
- The twelve-layer telemetry stack, streaming tool arguments, bounded log deduplication, roster lineage, approval grants, and inline approvals now come from upstream. The old artifact-editor override and superseded diagnostics commit remain excluded.
- The former `./hack/dev` builder-pin workaround is retired. Upstream contains the Go SDK linker-quoting fix. Do not restore the old `8aba399bd27ba46ab51eb9011e9a75a1c85f338a` overrides.

## PRs inherited from upstream

The merge commits of these 72 tracked PRs are ancestors of the recorded base.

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
| [#14997](https://github.com/dagger/dagger/pull/14997) | Tidy the agent roster: lineage for nested clients, focus-relative strip | `477f1a5b6600` |
| [#15169](https://github.com/dagger/dagger/pull/15169) | engine: scoped approval grants (once/session/forever) | `9c8187cc6e00` |
| [#15171](https://github.com/dagger/dagger/pull/15171) | idtui: inline approvals under the asking tool call | `099af6647927` |

## Validation and limits

Verified that the fetched upstream base and all 31 captured open PR heads are ancestors of the result, each head as the second parent of its own local merge. All 72 inherited PR merge commits are ancestors of the base. The unchanged first 29 integrations were reused, then the changed/new heads were merged with the resolutions above. Open PR states and heads were rechecked after integration. The focus, matrix compatibility, and workspace-argument fixes were reapplied and inspected.

The dropped #14345 head (`9cdc9a698c4ad5dde180b4f1fded158374837de2`), #14715 head (`8be12a16bfac965cc1ec0ee58c108b29caf9d87f`), and #15163 head (`efcfc7a313d6dac37690e60b27bd18745ada7d94`) are outside the result's ancestry, as are diagnostics `598c401a54` and artifact-editor overrides `2806c8cdf7`/`30f276b6ec`.

Source inspection checked the conflict resolutions, artifact evaluation callback callers, snapshot signature, owner-context composition, focus/approval hooks, session-context lifetime, and restore entry point. Changed files contain no conflict markers or duplicate top-level Go function names (excluding `init`). Resolved Go files were formatted. Four unchanged #15480 files have pre-existing `gofmt` findings: `core/integration/engine_agent_ownership_test.go`, `core/llm_persist.go`, `dagql/cache_debug.go`, and `dagql/cache_persistence_contracts.go`; their bytes match the captured PR head. Whitespace checks pass apart from the retained golden output's blank EOF line and generated TypeScript client's trailing spaces. The known golden file is unchanged from #15307. Golden fixtures were not regenerated.

Local tracked edits, untracked files, and existing stashes were preserved, and local `main` is unchanged. No builds, tests, full lint suite, or CI polling were run, per the dogfooding preference. These source checks do not establish compilation or runtime correctness. Nothing was pushed.
