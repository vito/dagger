# Local megamerge branch

Last rebuilt: 2026-12-17.

## Handoff: what “recreate” means

This file is the durable handoff for another agent or machine. A request to “read MEGAMERGE.md and recreate” means: rebuild the local `megamerge` branch from the latest upstream main and the latest retained PR heads, resolve integration conflicts, preserve local work, and update this file. The tables and status statements below are a snapshot from the last rebuild, not current GitHub status. Refresh them before acting. Do not reset to the recorded base or pin to the recorded PR SHAs unless explicitly asked to reproduce that historical snapshot.

Standing preferences:

- Skip builds, tests, full lint suites, and CI polling. The user dogfoods. Lightweight source inspection, `gofmt` on resolutions, `git diff --check`, and ancestry checks are appropriate; report their limits honestly.
- Work locally. Do not push, merge or close PRs on GitHub, rebase their source branches, or move local `main` as part of a recreate.
- Preserve tracked edits, staged changes, untracked files, and existing stashes. Never assume the current machine has the same dirty files listed below. Back up the existing integration branch before replacing it.
- Keep the explicitly dropped changes out: #14345, #14715 (replaced by #15154), #15163, #15304, and the local “use artifact agents/editor” override. Do not resurrect the superseded temporary diagnostics commit `598c401a54`; use the current telemetry PR heads.

### Rebuild procedure

1. Inspect the current checkout, remotes, repository instructions, and this file. Locate upstream by URL (`github.com/dagger/dagger`), not just remote name; on the original machine it is `origin`, and `vito` is the fork. Save this document outside the branch being rebuilt and create a timestamped backup ref if a local megamerge exists. An isolated detached worktree is convenient for keeping local edits untouched while integrating.
2. Fetch upstream `main`. Refresh GitHub state, title, head SHA, head branch, and base branch for the PRs in the **Open upstream PRs merged locally** table. Add any newly requested PRs; deduplicate by PR number. The inherited table is history, not a request to merge those PR heads again. Respect explicit exclusions even if their PR state later changes.
3. For each retained open PR, fetch `refs/pull/<number>/head` from upstream to a separate local ref and verify the fetched SHA matches the refreshed metadata. If a PR merged upstream, confirm its merge commit is in the new base and move it to the inherited table. If it closed without merging, inspect its replacement/context rather than silently equating closed with merged or automatically dropping requested work; seek clarification if its intended replacement cannot be established. #15163 and #15304 are explicitly dropped.
4. Start from the freshly fetched upstream base and merge retained heads in table order, adjusting for changed PR dependencies. Use separate local merge commits (`git merge --no-ff`) so the included heads remain auditable. Resolve conflicts using the integration notes below and current code. Do not merge the old megamerge wholesale, which would reintroduce dropped or superseded heads. Reusing an unchanged prefix of prior integration commits is fine only when both the upstream base and all heads in that prefix are identical. Otherwise rebuild that portion. Do not reuse entire resolved files across changed inputs without inspecting the differences.
5. Reconcile the **Integration resolutions** and local-only fixes against the resulting source, including clean auto-merges. Check for duplicated helpers and old API references. In particular, preserve the wrapped test-log trace-hint correction documented below even if no Git conflict occurs. Do not blindly cherry-pick old fixes that upstream already includes. A clean merge is not evidence that the code compiles.
6. Verify that the new base and every included head are ancestors of the result. Check the applicable dropped-head exclusions, whitespace, conflict markers, and the source around resolutions. Follow the no-build/no-test preference. Commit only integration changes and this document, with project commit conventions and sign-off. Preserve existing local modifications separately. Switch the local checkout to the completed `megamerge` without overwriting those modifications, and verify they survived; leave local `main` unchanged.
7. Rewrite this document to describe the finished branch: current base, merge order, PR titles and exact heads, local merge commits, inherited/dropped PRs, new resolutions, backup ref, preserved local edits, and actual verification. Keep these handoff instructions and the historical foundation. Report the result and any limitations; do not push.

### Moving between machines

Copy the **latest version of this file** to the new machine, or transfer a Git branch/bundle containing it. The handoff branch is `megamerge` on `vito/dagger`; fetch it explicitly rather than using an older local remote-tracking ref. A clone of upstream `dagger/dagger` alone will not contain this integration document. GitHub access and an authenticated `gh` CLI are needed to refresh PR metadata and fetch heads.

The recorded local merge SHAs and backup refs are useful only if their Git objects were transferred. They are not prerequisites: a fresh clone can reconstruct from upstream PR refs and these notes. No `/tmp/megamerge-*` scripts, JSON state files, previous chat, or local rerere cache are required. Reconstruct the workflow from this document; do not depend on those temporary artifacts.

Uncommitted files are not transported by this document or by pushing a branch. If the working changes listed below are wanted on the other machine, transfer them separately. Their preservation here does not make them part of megamerge or a prerequisite for rebuilding it.

## Current state

Local `megamerge` is rebuilt from freshly fetched `origin/main` at `6ffb511546f1ecca2ddb655ae64a4d65de3d8867`. **21 tracked PRs are open and merged locally; 83 are inherited from upstream.** #15304 is closed and explicitly excluded. No other tracked PR changed to merged since the previous rebuild. All retained heads were refreshed; the check/UI branches and #15480 have new commits. #15306 and #15307 no longer contain the dropped #15304 head. `origin` is `dagger/dagger`; `vito` is the fork.

The previous tip `42336de1e1abe80775781586d36155ddf845ec54` is preserved at `backup/megamerge-before-rebuild-20261217-232200`. Local `dagger.lock` additions were preserved alongside the new upstream entries; untracked `dang.toml` and `prompt.dang` were preserved byte-for-byte. Original contents and the patch were saved outside the checkout at `/tmp/megamerge-20261217-232157`. All 95 existing stashes were preserved. Local `main` remains at `9f15293b2d3960d9eeee567d2e50bd60dcf0df80`. No upstream PR or source branch was changed, and nothing was pushed. The fork's `megamerge` remains the handoff publication destination when explicitly requested.

The combined persisted-cache schema is **29**: upstream and #15480 independently used 28 for incompatible changes. Starting this engine against a previous version-28 store resets that persisted cache; retained state in that store cannot be resumed from it. This integration format must be reconciled again on future upstream schema bumps.

## Historical foundation

This branch originally started as `upstream/main` with #14345 merged fast-forward. The original foundation is preserved at `backup/main-before-megamerge-20261004` (`fb1ca4d899c27040e9e28b16340a276d9924bb50`). The integration branch was later renamed `megamerge`. #14479 corrects the original request for #11479.

The twelve-layer engine telemetry stack supersedes #14345; its older terminal disk cache, primary-output spool, and archive implementation are not separately merged. Closed #14715 is replaced by #15154. The local “use artifact agents/editor” override remains dropped.

## Dropped PRs

[#15163](https://github.com/dagger/dagger/pull/15163) is closed and was explicitly dropped from the merge set. Its former head `efcfc7a313d6dac37690e60b27bd18745ada7d94` is not an ancestor of this rebuild. The approval/prompt stack through #15297 is now inherited from upstream. Current host-secret and hostless-client behavior comes from upstream; the old #15163 integration was not reapplied.

[#15304](https://github.com/dagger/dagger/pull/15304) (rerun suggestions using CLI flags) is closed and was explicitly dropped on 2026-12-17. Its head `867459fcaedc3f8ba0b374b486c3d6b535799080` is not an ancestor of this rebuild or any retained PR head. The refreshed #15306/#15307 branches no longer depend on it. Do not restore its rerun-command integration fixes.

## Open upstream PRs merged locally

Rows are in merge order. States, titles, bases, and heads were refreshed and rechecked after integration. #15500 follows #15320. The retained check/UI branches follow their current dependencies; #15257 and #15306 now base directly on main.

| PR | Title | Head branch | PR base | Included head | Local merge |
| --- | --- | --- | --- | --- | --- |
| [#14545](https://github.com/dagger/dagger/pull/14545) | workspace: cap captured bundles, drop the split-and-rejoin | `vito/cap-capture-bundles` | `main` | `78d02073a740498671cd357c3dfc561ffcd7b8d7` | `4fef4a305179` |
| [#15244](https://github.com/dagger/dagger/pull/15244) | core: glob workspace trees without a select | `workspace-glob-memory` | `main` | `8b86656053ced843d7bd18e6ec2ab8a6ec706d3f` | `2f5fbf7642fe` |
| [#15271](https://github.com/dagger/dagger/pull/15271) | TUI: interleave agent logs; scope agent-local spans to their tab | `tui-interleave-agent-logs` | `main` | `8b9ac2f3d67c82394d51e5f862bfdcd434b260ef` | `519a41f0102f` |
| [#15295](https://github.com/dagger/dagger/pull/15295) | telemetry: deliver call payloads of untraced calls | `untraced-call-payloads` | `main` | `e7022aaaee5c8cf3fe6cdb941c97a47b78e82b43` | `ad5af4cd0bb2` |
| [#15292](https://github.com/dagger/dagger/pull/15292) | idtui: distinguish tests awaiting attribution | `fix-folded-test-attribution-15293` | `main` | `17f58408221e8d6c7d947d376397b823aa87462d` | `7b3bdf200b6d` |
| [#15291](https://github.com/dagger/dagger/pull/15291) | engine: bound live span query frames by encoded size | `fix/live-span-query-frame-bytes-e4fa1f2` | `main` | `e4fa1f24b83bea6e4519ff0e2725b2b5545efd4d` | `b3db8f589886` |
| [#15282](https://github.com/dagger/dagger/pull/15282) | core: record request-scoped provider usage | `feat/request-scoped-llm-usage` | `main` | `3b0800fbd3edfff58fdbd10118c1d188fa0d2492` | `b30f5e125383` |
| [#15322](https://github.com/dagger/dagger/pull/15322) | dagui: credit late parents without per-span walks | `dagui-late-parent-walks` | `fix-folded-test-attribution-15293` | `50a9963af50a523522c086acb01a8a616a8d16ac` | `af5e943cd712` |
| [#15324](https://github.com/dagger/dagger/pull/15324) | dagui: invalidate scoped test views by ancestry | `dagui-scoped-test-view-invalidation` | `main` | `853b510b493d2c403efbff8ba8281ebe537dbe9d` | `e24792a5c96a` |
| [#15320](https://github.com/dagger/dagger/pull/15320) | agent: close the engine session while idle | `agent-idle-disconnect` | `main` | `d9900882c2416cf19fec2194dbac236137452fb8` | `869119071fe6` |
| [#15340](https://github.com/dagger/dagger/pull/15340) | core: bump impersonated Claude Code to 2.1.337 | `vito/bump-claude-code-2.1.337` | `main` | `ea907a3b8503f5fb0d14130c67d102c23e6ab255` | `4b1aefc3b648` |
| [#15345](https://github.com/dagger/dagger/pull/15345) | dagui: keep roll-up counts off install sites; budget row waits and fold fills | `dagui-additive-rollups` | `dagui-late-parent-walks` | `8211e08558325652e7974353958319288c295269` | `65617c76706c` |
| [#15294](https://github.com/dagger/dagger/pull/15294) | core: attribute a check's function to its check | `check-run-attribution` | `main` | `47e42c919108136c04d67d98b64fe40c041f27a2` | `5bf010884e93` |
| [#15300](https://github.com/dagger/dagger/pull/15300) | idtui: golden coverage for check and generate | `golden-high-level-commands` | `check-run-attribution` | `1dcd00e5987f5164004298c5eaad9b1ee5cc5d51` | `1ed32a413b04` |
| [#15257](https://github.com/dagger/dagger/pull/15257) | dagui: model collection checks as matrix rows | `dagui-dag-address` | `main` | `86a20d99df989d24dded79c073dbae80b5ee94a0` | `6f9233995088` |
| [#15303](https://github.com/dagger/dagger/pull/15303) | idtui: show what each generator changed | `generate-changes` | `golden-high-level-commands` | `88027ca15693be96838cf48265285e4ee41b21d9` | `7279ad23331e` |
| [#15306](https://github.com/dagger/dagger/pull/15306) | idtui: render list elements as indexes | `tui-list-indexes` | `main` | `fe6598ccd2185a565f99d59f5a8ba9de56b18b62` | `cc3040d6a2c5` |
| [#15307](https://github.com/dagger/dagger/pull/15307) | dagui: collapse same-shape sibling calls | `same-shape-collapse` | `tui-list-indexes` | `67fad9886962e4ffedc843e5d0e20f8b9a53131b` | `e4bf9e33aac3` |
| [#15480](https://github.com/dagger/dagger/pull/15480) | agent: keep sessions' memory bounded and resume without replay | `agent-session-retention` | `main` | `ebbab66773f585351d953249e5c5372cb737f41b` | `d77f4e586e2f` |
| [#15509](https://github.com/dagger/dagger/pull/15509) | core: bind inline module fields to the publishing result | `fix-inline-module-receiver` | `main` | `2f54adfb609b74024eb4d49e67eb24e5ed4e3312` | `e8ffe8e425cd` |
| [#15500](https://github.com/dagger/dagger/pull/15500) | core: keep bound host services working after agent rejoin | `fab/dagger/engine/parked-host-service/1-keep-bound-host-services-working-after-a` | `agent-idle-disconnect` | `914418ca87238c3b5d15d6921cf78f89bb4e90a3` | `15cf74a12de5` |

## Integration resolutions

- #15271: keep upstream approval state and terminal focus/status listeners alongside interleaved logs, `logs.markTimes`, and log contributions to `topGapCounts`. The identical-input resolution from the previous rebuild was reusable.
- #15320: retain lineage and parked-session state together, resume/exit callbacks alongside idle-disconnect options, and encoded-size frame bounds alongside archive continuation. `Client.clientMetadata()` carries both `PromptQueue` and `ArchiveContinuationToken`. Keep the CLI reference's new upstream expertise wording and the idle-disconnect option. Five prior file resolutions were reused only after both input blobs matched exactly; other conflicts were resolved against current source.
- #15295, #15294, #15300, #15257, #15303, and #15306 now merge cleanly at their refreshed heads. The current generator callback API already includes the direct callers in `checks_affected.go` and `start_order_test.go`. #15257 now models collection checks as matrix rows. The historical matrix parser/golden compatibility patch `413709f715` was not reapplied; the newer branch supersedes that implementation. #15304's `rerun_commands.go` and `prepareCheckRerunCommands` are absent, so the old workspace-argument fix is also obsolete.
- #15307: keep `CollapseSameShape=false` for the final report and retain `fe.db.RowsView(fe.liveTreeOpts())` for agent-tab filtering. Live interactive views may collapse siblings; reports retain individual rows.
- #15480: retain upstream persisted payload coverage for sockets, service endpoints, auth providers, and host tunnels, and add LLM coverage. Keep upstream `EndCallSpan`/`endCallSpan` for normal socket shutdown and only one `callSpanName` helper.
- #15480 cache format: upstream's schema 28 removes plaintext `.env` defaults from module sources; this PR's schema 28 encodes inline call IDs. Use combined schema 29 and update the cache persistence reference. This deliberately invalidates both previous version-28 formats. Do not blindly retain 29 if upstream later assigns it another meaning.
- #15480 cache lifecycle: keep upstream `ReleaseSessionResource`, add bound-session handle helpers, and retain both `decline.raise` and `oc.unpinOwnerScope` when publishing ongoing calls.
- #15480 request contexts: preserve upstream's shared `clientRequestContext` helper. Put nonempty client result-owner scopes there so both GraphQL and socket reads use them; in `serveQuery`, clients without that scope use `withRequestResultScope` and defer its release callback. Socket RPCs do not carry the HTTP result-scope headers.
- #15509 against newer upstream: preserve lazy attachment of inline object fields (`attachFields`/`attachInlineModuleObject`) and `DeclineReuse`; do not restore eager publication or replace it with `ExpireBy`. Keep `ChildFieldCallForResult`/`ChildFieldCallForRef` with the current pointer clone memo, and add `InlineField` to child frames. Keep cache-clock expiry updates via `setExpiryLocked`, PR inline-field retention bounds, and both declined-reuse and stored-handle conditions around egraph indexing. The added inline-list test fixtures read fields through `Select` because attachment no longer publishes them eagerly. These tests were adapted but not run.
- #15500: retain current socket kinds, `inertCallerInput`, per-port `AuthorizeHostNetwork`, approved-owner `SourceClientID`, and IPv6-safe `net.JoinHostPort`. Publish all concrete sockets through `BindSessionResources` only after every port is authorized; cached services retain stable handles. Preserve both single-resource release and batch-bind tests. Keep `RebindsSessionResource` alongside upstream `NoTelemetry` behavior.
- Local focus fix `1153dc1035`: after lazy call-history fetch in `focusAgentThen`, retry across `fe.agentRosterOrder()`, including hidden agents. Reapply only if future heads still need it.

The prior LLM correction is upstream: `Loop` calls public `Step`. Do not restore the private `step` method. The wrapped test-log correction is also inherited: `TestView.renderTestSummaryLogs` uses `tv.TraceCommand` and `traceLogsHintTarget(entry.span)`, not `tv.TraceID` or `cloudLogsHintTarget`.

Preserve upstream owner-secret/resource lifetime checks and hostless restored-tool loading. #15480's new head already includes the earlier agent snapshot context, retained-tool, cache-memory accounting, and fastbolt journal adaptations. `ComposedSnapshot(ctx)` and `Conversation(ctx, parent)` retain context; `boundTool.loadObject` uses `LoadBoundObject` rather than bypassing its hostless loading rules. Do not blindly copy older whole-file resolutions over future upstream changes.

## Current additions and retained fixes

- #15480 adds releasable result ownership scopes, detached committed conversations, retained agent state and live cache saves, bounded install spans, restore without replay when retained state is available, and crash recovery through a journal. Its combined persisted-cache schema is version 29 (see the reset warning above). Reachable-agent filtering is in `executeRestoreGraph`, also used by #15320's idle rejoin. Retention/crash recovery has not been exercised in this rebuild.
- #15320 keeps the session context alive while connected, closes idle engine sessions, and continues telemetry/archive cursors on reconnect. Nested and pinned clients do not park. #15500 keeps host-service sockets session-bound while preserving completed exec identities across rebinding; parking eligibility is unchanged.
- #15509 binds inline module fields to the publishing result, preserves identity through SDK conversion and artifact views, separates already-expired publications, and preserves nested-list positions. Its latest changes keep getter links lazy and session scoped.
- #15322, #15324, and #15345 retain late-parent ancestry handling, scoped test-view invalidation, and bounded rollup/fold processing. #15340 retains Claude Code 2.1.337 impersonation.
- The retained check/UI changes are attribution (#15294), golden coverage (#15300), matrix rows (#15257), generator changes (#15303), list indexes (#15306), and same-shape sibling collapse (#15307). #15304 is excluded. Interactive human views collapse siblings; printed and agent reports retain individual rows.
- #14545 and #15244 retain bounded bundle capture and workspace glob improvements. #15271 retains interleaved logs and agent-tab scoping. #15295 supplies untraced call payloads, #15292 preserves pending attribution, #15291 bounds span frames, and #15282 records provider usage.
- The twelve-layer telemetry stack, streaming tool arguments, bounded log deduplication, roster lineage, and the approval/prompt stack come from upstream. Cross-session `Query.agent` and data-only conversation reads are also upstream; snapshot/seed and edits remain owner-only. The prompt queue is inherited from #15488.
- The former `./hack/dev` builder-pin workaround is retired. Upstream contains the Go SDK linker-quoting fix. Do not restore the old `8aba399bd27ba46ab51eb9011e9a75a1c85f338a` overrides. The artifact-editor override and superseded diagnostics commit remain excluded.

## PRs inherited from upstream

The merge commits of these 83 tracked PRs are ancestors of the recorded base.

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
| [#15172](https://github.com/dagger/dagger/pull/15172) | engine: ask before agents read host secrets | `a9f705a2ce66` |
| [#15173](https://github.com/dagger/dagger/pull/15173) | core: ask before using the user's Git identity | `02ae7483731b` |
| [#15174](https://github.com/dagger/dagger/pull/15174) | idtui: desktop notifications for approvals and turn ends | `02ae7483731b` |
| [#15175](https://github.com/dagger/dagger/pull/15175) | engine: only prompt for default-branch pushes | `02ae7483731b` |
| [#15178](https://github.com/dagger/dagger/pull/15178) | engine: route every engine prompt through the prompt broker | `02ae7483731b` |
| [#15179](https://github.com/dagger/dagger/pull/15179) | core: add Query.prompt | `84c54403eae7` |
| [#14393](https://github.com/dagger/dagger/pull/14393) | engine: ask nested CLIs that own their host | `84c54403eae7` |
| [#15245](https://github.com/dagger/dagger/pull/15245) | core: bound search results and memory | `f4135795630e` |
| [#15297](https://github.com/dagger/dagger/pull/15297) | engine: ask the owner before agents reach host sockets, ports, SSH keys | `84c54403eae7` |
| [#15479](https://github.com/dagger/dagger/pull/15479) | agents: look up live agents across sessions (Query.agent) | `ac6a0658bcbc` |
| [#15488](https://github.com/dagger/dagger/pull/15488) | engine: serve an opt-in prompt queue for headless sessions | `84c54403eae7` |

## Validation and limits

Verified that the fetched upstream base and all 21 captured open PR heads are ancestors of the result, each head as the second parent of its own local merge. All 83 inherited PR merge commits are ancestors of the base. Integration started from the new base; 7 file resolutions were reused only after both inputs matched the previous merge exactly. Other conflicts were resolved against current source. Open PR states and heads were rechecked after integration.

The dropped #14345 head (`9cdc9a698c4ad5dde180b4f1fded158374837de2`), #14715 head (`8be12a16bfac965cc1ec0ee58c108b29caf9d87f`), #15163 head (`efcfc7a313d6dac37690e60b27bd18745ada7d94`), and #15304 head (`867459fcaedc3f8ba0b374b486c3d6b535799080`) remain outside the result's ancestry, as do diagnostics `598c401a54` and artifact-editor overrides `2806c8cdf7`/`30f276b6ec`.

Source inspection covered the resolutions above and known API adaptations. Changed files have no conflict markers or duplicate top-level Go function names (excluding `init`). All changed Go files pass `gofmt -l`. Whitespace checks pass apart from the retained `sdks/dang/check-list` golden output's blank EOF line; that file matches #15303 exactly. Golden fixtures were not regenerated.

Tracked edits, untracked files, existing stashes, and local `main` were preserved. No builds, tests, full lint suite, or CI polling were run, per the dogfooding preference. Source checks do not establish compilation or runtime correctness. Nothing was pushed.
