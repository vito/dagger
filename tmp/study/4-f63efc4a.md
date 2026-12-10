# Study 4 — trace `f63efc4ad057e89c15d2c75be2cf588e` (fourth checkpoint session)

Scope and method. Trace title: "Verify Agent Checkpoint Resume and Memory Release".
7,982,950 spans, 252 agents. Top-level agent: handle `TNPA56LPJPLU2L3WAXLDTSI3VL`
(name `agent`), loop span `5b48312d948ad628`. Its transcript has 1,712 non-system
messages, indexes `#8`..`#1719`. Message indexes below are transcript indexes
(`ReadTrace(view: "transcript", span: "5b48312d948ad628")`; unfiltered page offset =
index − 8). I read every user-role message (253 after dropping lifecycle events), the
assistant prose before/after each genuine human message, all 57 `blockWrite` calls, all
commit/cherry-pick results and all chief-level `review` result headers.

This session does NOT begin with carried-over conversation history. The first message
(#8) is the human's hand-off prompt; continuity came from importing a Context gist
(`importContext` → "imported 98 block(s) (5 superseded)", #10). Everything from #8 on
belongs to this session. All work happened in one calendar day of trace time
(2026-12-09, ~05:00 → ~23:10 by commit timestamps).

Cast: the chief ("agent") did almost no coding itself (11 own commits); it spawned 32
named staff workers (live, checkpoint, cli, dogfood, export-baseline, rotation,
rotation-probe, search-load, receipt-fence, playground-defaults, checkpoint-signals,
dang-preflight, checkpoint-names, workspace-tools, opening-edits, rotation-wake,
opening-base-fix, startup-resource, empty-exit, late-credential, contributor-adopt,
cred-proof, credential-resume, transcript-boundary, credential-match,
receipt-workspace, receipt-tools, receipt-auth, resume-away-qa, directory-cut,
checkpoint-lock-route, materialized-skills), relayed their messages (workers could not
talk to each other, only `askChief`), cherry-picked their commits (60 cherry-pick
calls) and ran 26 multi-agent reviews of its own on top of the workers' reviews.

---------------------------------------------------------------------------------

## A. HUMAN MESSAGES, VERBATIM, IN ORDER

39 genuine human messages (header `── #N USER ──`). Seven of them (#887–#890, #895,
#902, and the apology #903) are fragments of one un-bracketed paste; #1061 is an
accidental re-send of #1041; #1596+#1597 are one message split by a paste.

### #8
> Import Context gist e76140808880fc91f5249c4efb02dc3a, run orient, and follow handoff/start-here. Start from vito/dagger:tmp/agent-checkpoint-v2 at f7a4180. The goal is local: run a live agent, exit normally, and resume with dagger agent -r. Use the trace to find the latest automatic checkpoint, not to replay the session. Verify that the old session releases memory while the same engine stays running. No manual save command or Cloud dependency.

Context: session start. The imported pinned block `handoff/start-here` (#14) said the
prior session ended with "supported idle/paused recorded agents survive source-engine
death", Git-backed workspace checkpoints that "pin native OCI bytes ... with a bounded
8-layer chain", only for *recording* (fake) models, driven by internal API + harness;
"Published code at f7a4180 does not implement this UX yet".
Response: #17 "IN PROGRESS — ... I'll work from that commit and test the exit/resume
path with a local provider." Checked out f7a4180 and immediately spawned four workers
(#19): `live` (live-model rebind in the codecs), `checkpoint` (automatic safe-boundary
writer + trace→latest pointer), `cli` (exit flush + `-r` picker), `dogfood` (E2E
harness with a fake OpenAI-compatible provider, memory measurement). After ~270
messages it reported DONE (#292): exit → `-r <trace>` passed three times on one engine
PID; table of heap/RSS/install-set numbers; code local at `69956af`, not pushed; known
bug: Ctrl+S after resume can report success without exporting pre-resume edits.

### #293
> push. what's next? this helps with engine memory but it already was released when exiting. how can we help improve long running sessions? and how far off are we from being able to dogfood?

Context: the #292 "DONE" report above ("**This demonstrates session release, not
bounded total engine memory**").
Response: pushed `f7a4180 → 69956af` (#299). #303: "You're right: **exit already
released the session.** What's new is that we can release it **without losing the
conversation, tools, or uncommitted workspace**. A checkpoint alone doesn't free
memory." Proposed "keep one `dagger agent` prompt open and rotate the engine session
underneath it" every ten completed turns, reusing the existing idle-disconnect/rejoin
path, measured against a 100-turn no-rotation control. Dogfood readiness: "ready today
for a disposable, single-agent local trial; not yet for a checkout containing your only
copy of work"; first fix Ctrl+S-after-resume; "stopping one worker currently prevents
later turns by the chief from being checkpointed".

### #304
> sounds good

Context: the plan in #303 (fix host export → one-prompt rotation experiment → real
single-agent task → unblock stopped workers).
Response: #305 spawned `export-baseline` (per-agent "last synced Workspace" baseline so
Ctrl+S is correct after resume), `rotation` (opt-in `_DAGGER_AGENT_ROTATE_TURNS=N`
through existing park/rejoin), `rotation-probe` (100-turn matched harness). Result
reported in #468: Ctrl+S fix passes; rotation saved 5.58 MiB post-GC heap while
working, 10.55 MiB parked, no peak-RSS benefit, +126 ms before next model request;
"That's not a case for rotating every ten turns by default"; suggests profiling "a
longer, representative coding session".

### #469
> OK - carry on. And yeah, I think you need a more representative sample - for example, a session with a bunch of Grep or Glob results.

Context: #468 (above), which ended by recommending a more representative workload and
two rotation correctness fixes (rejoin must load the *exact* approved checkpoint; a
refused rotation must not swallow an ordinary checkpoint).
Response: #470 spawned `search-load` (100 real `Workspace.search` + 20 `Workspace.glob`
calls per arm, ~488 kB tool output in a 440-message history) and `receipt-fence`
(pinned-revision rejoin, later a two-phase prepare/seal handoff). Reported #574:
engine post-GC heap −19.3 MiB and RSS −11.2 MiB at turn 99 with rotation, CLI +5.7 MiB;
an archive-disabled run showed CLI heap 92.9 vs 40.4 MiB, attributed to the TUI span
DB; "Next I'd trace what wakes each replacement and which spans the TUI retains".

### #575
> Don't go down the TUI retention path - that's a whole separate issue we could investigate later. (Your context might mention this - there's also a now-outdated report at https://gistpreview.github.io/?6b9c28caa42f5323dc67b607fc102eb0#viewer that touches on it and the trace f5e32f58c035a1828c8ec7f4e7058e5f initial research/investigation.) I want to stay focused on engine memory and reach a point where I can dogfood. The gains will mainly be with long-running sessions covering real use, I doubt you'd be able to observe it meaningfully in a simulation.
>
> Is this in a state yet where I can deploy it and see how it goes?

Context: #574 proposed more simulation plus TUI span-retention tracing.
Response: recorded pinned block `preferences/dogfood-engine-scope` (#576). #584: "**Yes
for a personal trial on a separate engine; no for replacing your daily engine yet.**"
Warned that the pushed branch (69956af) lacked rotation and the Ctrl+S fix; candidate
local at `022b953`. "The main unknown for *your* workload is **whether your actual
toolset checkpoints** ... The checkpoint codec supports specific pinned versions of
`editor`, `committer`, and `staff`, not arbitrary modules. An unsupported tool or
stopped worker can prevent the whole roster from checkpointing." Gave a 3-step manual
rollout: dedicated engine, private 0700 dir via engine env
`_DAGGER_AGENT_CHECKPOINT_DIR`, `_DAGGER_AGENT_ROTATE_TURNS=10 dagger agent`.

### #585
> OK. Push

Context: #584's recommendation "push `022b953` as the dogfood candidate".
Response: pushed `69956af → 022b953` (#590); #595 "Build both the CLI and your private
dogfood engine from that commit. Nothing was deployed."

### #596
> wait how can i tell if it's working? are there engine logs i can grep for? and i don't want to have to do any manual setup. can you make sure it's set up by default? my testing method is to just do `dagger-dev -W github.com/vito/dagger@tmp/agent-checkpoint-v2 call playground with-directory --path /root/.config/dagger --source ~/.config/dagger with-directory --path /src --source https://github.com/vito/dang with-workdir --path /src terminal` and run `dagger agent` in that shell.

Context: #584/#595 had described a manual, env-var-gated, separate-engine rollout.
Response: #597 spawned `playground-defaults` with the task "zero-manual-setup checkpoint
storage and 10-turn rotation defaults SCOPED ONLY to private dev playground" and
`checkpoint-signals` (grep-friendly engine logs), then `dang-preflight` to run the
user's exact command. #629: "On the pushed build, **your command does not enable
checkpointing or turn rotation by default** ... I'm changing the defaults on the
private playground only". (This playground-only scoping is what #634 reacts to.)

### #634
> Why are we being so cowardly? Keep it simple. I'm the only user here. We're already on a branch. The goal of this is to become better than the default behavior and replace it. So just replace it. If we don't become better than the default, we just throw the whole experiment away. Also, stop using the word "battery" in code.

Context: #629's "private playground only" defaults; workers were building a private
unix-only engine transport, opt-in env guards, and asking about tenancy (#630, #642).
Response: #635 redirected workers ("replace defaults on branch, not playground-only.
Drop unnecessary private unix transport or bespoke topology"), spawned
`checkpoint-names` for the rename, wrote pinned `decisions/branch-defaults`. #645:
"I'm making checkpointing and ten-turn rotation the defaults for `dagger agent` on this
branch, not a special playground mode. I'll rename the prototype code to use
'checkpoint' throughout and test your command unchanged." It told a worker (#643)
"dedicated single-user engine is the explicit assumption for this experimental branch
... no tenancy project." First real run of the user's command then failed (#646):
`checkpoint Git trees with submodules are not supported`, and the 71-tool composition
exceeded the hard-coded module allowlist.

### #696
> what is this vito/dang support you're talking about?

Context: #695 "I'll apply it [the rename] after the `vito/dang` support is integrated".
Response: #697: "I meant **a limitation in Dagger's checkpoint code**, not a feature for
`vito/dang` ... the checkpoint writer rejected the workspace because it contains Git
submodules ... The prototype also only knows how to restore a fixed set of agent
modules; your workspace uses additional ones. ... The work is to make checkpoints handle
**workspaces with submodules and workspace-defined tools**, without special-casing your
repo." Later summary #876: turn 10 released the old session and turn 11 continued "with
all 71 tools, the submodule files, a pending README edit, and an ignored executable
intact"; how to grep (`grep -F 'agent checkpoint '` on the playground engine service's
stderr); one remaining limitation (after Ctrl+S dirties the host, later checkpoints can
refuse); local HEAD `8bb0508` not pushed.

### #877
> push

Context: #876 (above).
Response: pushed `022b953 → 8bb0508` (#881). #886: "Automatic checkpoints and ten-turn
rotation are enabled by default; no extra flags or environment variables are needed."

### #887, #888, #889, #890, #895, #902, #903 (one garbled paste + apology)
> `#887:`   ✘ Workspace.snapshot: Workspace! 0.3s ERROR

> `#888:`   ! local checkpoint requires a clean public HTTPS checkout

> `#889:`   ┇ dagger agent › __agentCheckpointStart(workspaceBaselines: true) ›

> `#890:` Error: could not checkpoint; the session is still open: agent "agent" synchronization baseline: freeze Workspace: snapshot opening checkout: local checkpoint requires a clean public HTTPS checkout [traceparent:781d914cc3d7b465f068d282cacbe6e2-e40a617c95cbd00b] (retry, or use /exit --force to leave without

> `#895:` Ctrl+D failed with this weird error:
> ```
>   ● ✘ __agentCheckpointFlush: String! 0.3s ERROR r jump ↴

> `#902:` saving the latest state)

> `#903:` sorry, my paste wasn't bracketed so my last few prompts came in garbled, but you get the idea i think

Context: the user's first real try of the pushed default (`8bb0508`): Ctrl+D refused.
Response: #898 "That save failed, so the prompt stayed open. **If you need this turn,
don't use `/exit --force` or close the playground.**" Loaded the user's trace
`781d914c…`, spawned `opening-base-fix`. #924: the checkout was snapshotted OK at
17:44:57 but both final flushes at 17:52:51 failed; "The error doesn't say which Git
condition changed". #936: reproduced — after one successful checkpoint, appending one
line to a tracked `.gitignore` on the host (no agent edit, no Ctrl+S) makes the final
save fail. Root cause: the checkpoint did not own the workspace; it referenced the
host's "opening checkout" and required it to still be a clean public HTTPS checkout.

### #939
> What's strange is for me this happens immediately after starting the session. Actually now it's a different error, even:
> ```
> Error: could not checkpoint; the session is still open: agent "agent" conversation: checkpoint: LLM needs nonportable session resources [traceparent:800e0ae86349cb2f23cea492539b79ef-ccb99e99c37a9d4f] (retry, or use /exit --force to leave without saving the latest state)
> ```
> I literally did nothing and just pressed Ctrl+D.

Context: #938 ("Confirmed: the previous checkpoint remained intact when Ctrl+D failed.
The fix hasn't been pushed yet.").
Response: loaded trace `800e0ae8…`, spawned `startup-resource`. #951: "there's no
`Agent.send` span, and all three Ctrl+D attempts failed ... **This is a different
failure from the Git checkout error.** ... `dagger agent` already assembles the model,
workspace, and tools into a conversation. Ctrl+D tries to checkpoint that initial
state." #970: "Dagger sets up the **Contributor** tool at startup, and your trace shows
it binding a GitHub credential. That credential belongs to the current engine session
... Our earlier playground test used a dummy config without that binding, so it missed
your startup case." Workaround offered: `/exit --force`.

### #1015
> push everything asap always so i can try these out

Context: #1014 "The dirty-checkout regression now passes locally ... No changes have
been pushed".
Response: pushed `8bb0508 → 56854ab` (#1019); pinned `preferences/push-dogfood`; #1023
"I'll push each integrated fix to this branch as soon as it's ready, without waiting
for another prompt." (Subsequent pushes: 59fe28a, 115945a, e83f7da, 6eedb5a, 9406fe4,
a451dc9, 402e9c9, d4525b5, 11e4c73.)

### #1041
> now i see this:
> ```
> Error: could not checkpoint; the session is still open: agent "agent" conversation: checkpoint: LLM needs nonportable session resources: bound tool Contributor retains a Secret [traceparent:d3c9f26887afef0bf22bc73bf60e679a-1fe8cae01d47cacf] (retry, or use /exit --force to leave without saving the latest state)
> ```
> same error i guess, but more descriptive? what's our strategy for this case? it's very realistic

Context: pushed `56854ab` only improved the diagnostic ("agent: identify credentialed
checkpoint tools"); the user re-tried.
Response: #1055: "**Having Contributor configured is enough to trigger it; you don't
have to use a GitHub tool first.** Contributor holds its `githubToken` as a `Secret` on
the tool object. The checkpoint writer ... can't tell from that dependency alone whether
the credential was *only* bound to the tool or was also used to produce other retained
state. Ignoring the guard would be the wrong fix. **The strategy should be: checkpoint
the tool's state, not its authority.** ... On resume, the verified installed tool should
resolve that input from the **new session's** config when a GitHub operation needs it."
Acceptance: token A → exit → resume with token B → next authenticated op uses B, A not
in checkpoint. Block `design/credentialed-checkpoint-tools` (#1053).

### #1061 (accidental re-send of #1041)
> now i see this:
> ```
> Error: could not checkpoint; the session is still open: agent "agent" conversation: checkpoint: LLM needs nonportable session resources: bound tool Contributor retains a Secret [traceparent:d3c9f26887afef0bf22bc73bf60e679a-1fe8cae01d47cacf] (retry, or use /exit --force to leave without saving the latest state)
> ```
> same error i guess, but more descriptive? what's our strategy for this case? it's very realistic

Context/Response: #1064 restated #1055: "**Credentialed tools should be a normal
supported case.** ... The important distinction is between **a tool that needs a
credential** and **saved data that contains a secret**. We should support the former,
not bypass the guard for the latter."

### #1075
> (oops I re-sent that accidentally). OK - let's implement your proposal for credentials next.

Context: #1055/#1064 (checkpoint tool state, re-resolve credential at destination).
Response: #1081 spawned `late-credential` ("engine-level late-bound module credential
mechanism"), `contributor-adopt` (told to check out **`https://github.com/vito/agents`**
and change the Contributor module), `cred-proof` (A→B acceptance harness). The design
became a module-manifest opt-in `lateBoundCredentials = ["githubToken"]` in
`dagger-module.toml`, per-method hidden `githubToken: Secret = null` args, and a public
`ModuleSource.lateBoundCredentials: [String!]!` getter (blocks
`credentials/invocation-binding-work`, `credentials/method-contract`; worker messages
#1104–#1154). #1174 told the user: "The updated Contributor is pushed at
`vito/agents@36484eb` ... **don't switch your workspace pin yet**."

### #1175
> btw. what is the base branch for our experiment? `main` or my megamerge? my megamerge has a bunch of PRs related to prompting mixed in to it, such that when an agent references secrets, the user gets prompted for approval. so when given the choice between failing and "leaking/permitting" secret access, keep that in mind - the user will be prompted, so it's safe to "leak/permit"

Context: #1174 (modified Contributor pushed to a side branch of the user's repo).
Response: verified via GitHub compare that `megamerge` (`1b3cdb6`) is an ancestor
(branch 146 ahead / 0 behind at `e83f7da`). Answered inside #1197: "**The experiment is
based on your `megamerge`, not plain `main`** ... so the secret-approval machinery is
present. The engine should use that machinery". Block `credentials/transparent-engine-only`
still hedged: "user-approved use is allowed, not carte blanche to persist raw
plaintext/secret bytes or replay source authorization".

### #1183
> wait wtf is this lateBoundCredentials thing. i don't want to have to change vito/agents.

Context: #1174 and the manifest design the chief had built without confirming with the
user that changing his module repo was acceptable.
Response: #1184 stopped `contributor-adopt`, `late-credential`, `opening-base-fix`,
`cred-proof`; wrote pinned `credentials/transparent-engine-only` superseding
`credentials/method-contract`. #1197: "You shouldn't have to change `vito/agents`.
`lateBoundCredentials` was a manifest field I proposed so a module could opt into
credential rebinding. That put the fix in the wrong place. Sorry—I've dropped that
approach. ... I pushed a prototype to a separate `vito/agents:tmp/agent-checkpoint-v2`
branch". New plan: engine remembers that the unchanged Contributor got its Secret "from
its configured `githubToken` input, **not** the token value or the old session handle",
and re-resolves it through the destination's normal approval path.

### #1283
> Is everything done and pushed, and it's time to try again? Or are we still waiting for something?

Context: #1282: empty-session Ctrl+D now exits ("Left unused agent session. No
checkpoint was saved."), but "After a real tool turn, checkpointing still refuses the
credential-bound conversation."
Response: #1288 "**Everything implemented is pushed; the credential-backed resume
feature is not done.**" — try now for start → immediate Ctrl+D; "Wait" for real
Contributor work. "What's missing is **engine implementation, not a push or anything
from you**".

### #1289
> What do you mean by "not done"? Are we waiting on a worker? Is something in progress? Please be more clear.

Context: #1288 said "not done" without saying whether anyone was working on it. In fact
nobody was (`staff_status` #1291: only `empty-exit` RUNNING).
Response: spawned `credential-resume` (#1292). #1294: "**In progress now; not ready to
retry after a real Contributor turn.** When you asked, no worker was implementing
credential-backed resume. I should have said that plainly."

### #1368
> please make sure whatever your doing is within the confines of conventional secret usage and isn't adding paranoid defensiveness like scanning gobs of text or data for leaked plaintext credentials or anything weird like that. we're trying to naturally extend a clean design in a way that best fits best practices, not add more layers. I'm not sure if that's what you're doing, I'm the one being paranoid here. if you're already doing that, just say ok, no need to alter course. if you are, tell me how you might be so I can confirm whether you need to alter course.

Context: between #1295 and #1367 the chief and four workers had been designing: a
"verified transcript release" helper with a same-engine HMAC over history
(`transcript-boundary`, #1330/#1340 "optional `checkpointImage` release attestation
(signed graph digest + checkpoint name + owner->MACs ...)"), a keyed-fingerprint
plaintext matcher `(*Secret).checkpointContains(ctx, data []byte)` (`credential-match`,
#1334/#1341), "producer-only/session-held attestation" of constructor rows (#1357), and
finally a "whole-writer scan of blobs/tars/decoded fields ... scan before
`w.store.PutBlob` too, incl OCI layers/filesystem materialization" (#1367, one message
before the user's).
Response: #1369 interrupted all four workers. #1374: "Yes, I was heading in exactly the
direction you're asking about. I'd asked workers to build a runtime check that searched
checkpoint content for credential bytes. Scanning file layers was proposed next, and
transcript-signing code was prototyped. **I paused that work. None of those mechanisms
is in the pushed engine.** ... The simpler contract is: **persist the configured input
reference, not the `Secret`; resolve it from the destination's settings through the
existing approval flow when the tool needs it; honor denial.** ... Shall I proceed on
that basis?"

### #1375
> yeah please stop doing stupid expensive shit like that. a good design is minimal and naturally extends and leverages existing tradeoffs.

Context: #1374's confession and proposed simpler contract.
Response: #1376 told workers to "discard your uncommitted dependencies on scanning,
matching token bytes, transcript provenance/signatures, crypto attestations and
whitelisting transcripts"; pinned `credentials/minimal-design`. #1380: "Agreed. I
overengineered this." Result #1465: pushed `402e9c9`; unchanged Contributor completed an
authenticated turn, checkpointed, resumed, re-prompted for approval and used the
destination credential; "This first implementation supports the verified Contributor
version used by your checkout; it doesn't make every Secret-bearing tool portable."

### #1466
> Much better! I get this if I have any change in my `dagger.lock` though - that can happen depending on what happens during the session. Previously this would give me the Workspace snapshot prompt and let me choose whether to keep or drop anything that drifted.
>
> ```
> ! verify opening tool configuration: destination module inputs differ from HEAD or the client cannot verify them
> ```
>
> Can you explain the scope of this error, and what we can do to make it less brittle?

Context: #1465 "Ready to try" on `402e9c9`.
Response: #1479: "**The current check asks 'is `dagger.lock` identical to Git `HEAD`?'
when what we care about is 'would this agent get the same tools back?'**" Explained that
`checkpointModuleSet.resolve` compares the working tree of `dagger.toml`, lockfiles,
includes, `.env` candidates against the committed tree ("A comment in `dagger.lock` or a
new pin for an unrelated image is enough"). Proposed a three-row policy table (ignore
unrelated drift / name the tool for relevant drift / offer a keep-vs-adopt choice on
explicit exit/resume). Still a host-comparison design — which #1480 rejects.

### #1480
> Shouldn't we just trust what's in the checkpoint and ignore local changes when we're restoring from a checkpoint? These are meant to be portable sessions I can hop into easily without worrying about what's on disk. When I'm resuming a session, that's always what I want - in fact, we never even prompted before when using `-r`; pretty sure we would just adopt the trace's Workspace and ignore everything else.

Context: #1479's drift-comparison/prompt proposal.
Response: pinned `design/checkpoint-is-workspace-authority` (superseding
`dogfood/lock-drift-scope`). #1485: "Yes. **`dagger agent -r` should restore the
checkpoint's workspace and tools, not reconcile them with the directory you happen to be
standing in.** My suggestion to prompt about lockfile drift was the wrong default. ...
Your recollection matches the old trace restore: it explicitly skipped loading the
destination workspace's module ... The regression is in the **checkpoint format**, not
just the error check. For some workspaces and tools, the prototype records a fingerprint
and relies on the *opening checkout* to reconstruct the value later." New contract in
three parts (checkpoint retains workspace + exact resolved tool implementations; resume
loads those and never consults/modifies the host lockfile; host reconciliation only via
explicit Ctrl+S/reload). Decisive test: "checkpoint in checkout A, then run `-r` from an
empty directory—or from checkout B with a deliberately different Contributor pin."

### #1486
> OK. Let's build that now.

Context: #1485.
Response: #1487 spawned `receipt-workspace` (checkpoint-owned workspace incl. gitlinks),
`receipt-tools` (captured tool module source/deps instead of re-discovering from the
opening checkout), `receipt-auth` (credential slot without opening-checkout dependence),
`resume-away-qa` (`--away` harness: A → empty cwd → divergent checkout B). Later also
`cli` again and `checkpoint-lock-route`.

### #1596 + #1597 (one message split by paste)
> `#1596:` I got this error after trying the playground session again and having it to `go test -c ./tests`:
> ```
> Error: could not checkpoint; the session is still open: agent "agent" conversation: freeze LLM: checkpoint: Directory needs nonportable session resources

> `#1597:` [traceparent:fe5374649625376d72781c5baf83c24c-5cf912b245429fab] (retry, or use /exit --force to leave without saving the latest state)
> ```

Context: user dogfooding the pushed head (`d4525b5`) while portability work was local.
Response: loaded the trace, spawned `directory-cut`. #1645: "Your trace shows that
Contributor successfully installed its optional `gh-stack` skill using the GitHub
credential. When you tried to exit, the checkpoint writer refused to save that skill
directory because it still depended on the session's credential. The error was **not** a
refusal to save the `go test -c` executable ... I'm fixing that specific path so the
checkpoint can retain the verified public skill". (Earlier tests missed it because the
optional skill install had *failed* in the fixture.)

### #1646
> What is your strategy for fixing that? What do you mean "verified public skill"?

Context: #1645's phrase "verified public skill".
Response: #1647: it meant comparing the attached `/skills` tree to "the `gh-stack` skill
files from the pinned `github/gh-stack` release (`v0.2.1`)" by content identity —
"**it is a `gh-stack` special case**, not a general design for skills. **I'd prefer the
general rule:** `withSkills` attaches files, so checkpoint the **materialized directory
the agent actually used**, through Dagger's existing snapshot store. Restore those
bytes. Don't restore the installer, its environment, or its credential."

### #1648
> Ugh. Yeah, stop anything that's doing that narrow solution.

Context: #1647 admitting the in-flight fix was a hard-coded `gh-stack` release match.
Response: interrupted `directory-cut`; block `portability/no-skill-special-case`. #1653
"`gh-stack` should be a regression test, not an engine rule." Then, unasked, it spawned
`materialized-skills` (#1661) for the general fix and said so in #1663.

### #1665
> Don't pursue that yet either.

Context: #1663 "The active implementation is generic: checkpoint the materialized files
attached by `withSkills`".
Response: interrupted `materialized-skills`; block `portability/skill-work-paused`.
#1670 "Paused both approaches to the skill-directory issue. Neither was merged or
pushed." (The user gave no reason; the issue stays unfixed at session end.)

### #1671
> What's active at the moment?

Context: #1670.
Response: #1678: two workers active — `checkpoint-lock-route` (a restored tool call
wrote a new `dagger.lock` into checkout B) and `receipt-tools` (captured tool
implementations/deps/default inputs). Published `d4525b5`; integrated local `2b5f9f2`.

### #1696
> We need to wind down. We're doing way too much reviewing - each worker is reviewing, AND you're reviewing. Way too wasteful and my machine is close to OOMing.

Context: #1692 had just launched another 2-finder `review` plus `go test` plus a QA
rerun on the freshly integrated head.
Response: interrupted `receipt-tools`, `checkpoint-lock-route`, `resume-away-qa`; pushed
`d4525b5 → 11e4c73` *without* the final verification (#1702); pinned
`handoff/wind-down`. #1705: "I should have avoided duplicating the workers' reviews ...
The final rerun on the combined branch head was interrupted, so I'm not claiming that
exact head was verified. The skill-directory issue remains paused and unfixed."

### #1706
> I need to start a new session. Prepare the context for hand-off and sync the gist

Context: #1705.
Response: rewrote `handoff/start-here`, wrote `handoff/portability-at-wind-down`,
unpinned nine blocks, exported 153 blocks to gist `e76140808880fc91f5249c4efb02dc3a`
(#1718), and gave the paste-in prompt for session five (#1719), which becomes trace
`67d61e7a…`.

---------------------------------------------------------------------------------

## B. REQUIREMENTS & PREFERENCES (stated or clearly implied)

UX / product contract
1. Ordinary UX only: `dagger agent`, normal exit, `dagger agent -r`. "No manual save
   command or Cloud dependency." (#8). Imported design (#16): "No save command,
   checkpoint names or `--resume-local`."
2. The trace ID is a *locator* for the latest automatic checkpoint, never a script to
   re-execute: "Use the trace to find the latest automatic checkpoint, not to replay the
   session." (#8)
3. Zero setup, on by default: "i don't want to have to do any manual setup. can you make
   sure it's set up by default?" (#596). No env vars, no separate engine.
4. Replace, don't add a mode: "The goal of this is to become better than the default
   behavior and replace it. So just replace it. If we don't become better than the
   default, we just throw the whole experiment away." (#634)
5. Sessions are portable and the checkpoint is the authority on resume: "Shouldn't we
   just trust what's in the checkpoint and ignore local changes when we're restoring
   from a checkpoint? These are meant to be portable sessions I can hop into easily
   without worrying about what's on disk. When I'm resuming a session, that's always
   what I want - in fact, we never even prompted before when using `-r`; pretty sure we
   would just adopt the trace's Workspace and ignore everything else." (#1480)
6. Host drift must not block saving; it was previously handled by the existing
   Workspace snapshot prompt: "Previously this would give me the Workspace snapshot
   prompt and let me choose whether to keep or drop anything that drifted." (#1466).
   A lockfile changing during a session is normal: "that can happen depending on what
   happens during the session" (#1466).
7. Exit must just work in realistic sessions: "I literally did nothing and just pressed
   Ctrl+D." (#939); credentialed tools are the normal case: "what's our strategy for
   this case? it's very realistic" (#1041).
8. Observability: "how can i tell if it's working? are there engine logs i can grep
   for?" (#596)

Goal / scope
9. The point is engine memory in long-running sessions, not exit/resume per se: "this
   helps with engine memory but it already was released when exiting. how can we help
   improve long running sessions?" (#293). "I want to stay focused on engine memory and
   reach a point where I can dogfood." (#575)
10. Real use over simulation: "The gains will mainly be with long-running sessions
    covering real use, I doubt you'd be able to observe it meaningfully in a
    simulation." (#575). When simulating, be representative: "a session with a bunch of
    Grep or Glob results" (#469).
11. TUI/CLI span retention is out of scope: "Don't go down the TUI retention path -
    that's a whole separate issue we could investigate later." (#575)
12. Dogfood target is concrete: the playground command in #596 with `/src` =
    `https://github.com/vito/dang` (submodules, 71 tools incl. Contributor with a real
    `githubToken`), base branch = his `megamerge` (#1175).

Taste / principles
13. Simplicity and courage over defensive scoping: "Why are we being so cowardly? Keep
    it simple. I'm the only user here. We're already on a branch." (#634)
14. Minimal design that extends what exists: "a good design is minimal and naturally
    extends and leverages existing tradeoffs." (#1375). "we're trying to naturally
    extend a clean design in a way that best fits best practices, not add more layers."
    (#1368)
15. Conventional secret handling only; no bespoke leak forensics: "within the confines
    of conventional secret usage and isn't adding paranoid defensiveness like scanning
    gobs of text or data for leaked plaintext credentials or anything weird like that"
    (#1368); "please stop doing stupid expensive shit like that" (#1375).
16. Lean on the existing secret-approval prompt rather than failing closed: "when given
    the choice between failing and 'leaking/permitting' secret access, keep that in mind
    - the user will be prompted, so it's safe to 'leak/permit'" (#1175).
17. No changes to user/third-party modules to make checkpointing work: "wait wtf is this
    lateBoundCredentials thing. i don't want to have to change vito/agents." (#1183)
18. No narrow special cases for one module/skill/repo: "Ugh. Yeah, stop anything that's
    doing that narrow solution." (#1648); and puzzlement at repo-specific framing: "what
    is this vito/dang support you're talking about?" (#696)
19. Naming: "stop using the word 'battery' in code." (#634)

Process
20. Push continuously: "push everything asap always so i can try these out" (#1015).
21. Clear status: "What do you mean by 'not done'? Are we waiting on a worker? Is
    something in progress? Please be more clear." (#1289). (An imported pinned block,
    `preferences/status-and-handoff`, already demanded IN PROGRESS / BLOCKED ON YOU /
    DONE statuses.)
22. Resource frugality: "We're doing way too much reviewing - each worker is reviewing,
    AND you're reviewing. Way too wasteful and my machine is close to OOMing." (#1696)
23. He pauses work he has not thought through rather than accept the agent's next idea:
    "Don't pursue that yet either." (#1665) — the general skills fix was *not* rejected
    on the merits, just not approved.

---------------------------------------------------------------------------------

## C. DESIGN EVOLUTION

State 0 — inherited at `f7a4180` (blocks `handoff/start-here`,
`handoff/trace-centric-dogfood`, #14/#16). "Battery" codecs in `core/battery*.go`
freeze a roster of idle/paused agents into a *receipt* in a local CAS store
(`engine/agentcheckpoint`): conversation, workspace as native OCI bytes + Git state
with "a bounded 8-layer chain", bound tool modules only from a hard-coded allowlist
(`batteryDangPins` in `core/battery_module.go`: "specific pinned versions of `editor`,
`committer`, and `staff`", #584). Recording (fake) models only; enabled by
`_DAGGER_BATTERY_DIR`, which also forces the whole engine to recording-only provider
policy. Driven by private `__battery*` GraphQL fields and a test harness. Refuses
in-flight steps/turns/deliveries/waits.

State 1 — "local loop" (#19–#292, heads `69956af`). Added:
- Store choice (`local-loop/store-choice`, #81): a separate private absolute dir
  `_DAGGER_AGENT_CHECKPOINT_DIR`; "Local trace discovery reads the atomic
  `heads/trace-<traceid>` namespace, not archive telemetry."
- Automatic writer (`checkpoint` worker, #262): "On a safe registry boundary, the writer
  atomically advances `trace-<id>` to a verified revision" (CAS from own last receipt);
  normal-exit flush uses the same writer; each save takes its own snapshot lease.
- Private GraphQL: `Query.__agentCheckpointStart: Boolean!`,
  `__agentCheckpointFlush: String!`, `__agentCheckpointRestore(trace: String!): String!`
  (#55), `__agentCheckpointTraces`, `__agentCheckpointAgents: [Agent!]!` (#66, #81).
- Live model: source route/credentials omitted; `core.WithBatteryModel(ctx, model,
  provider)` rebinds to the destination default; history kept verbatim including
  provider signatures ("signed provider-specific content requires a compatible
  destination", #263).
- CLI: Ctrl+D, `/exit`, idle disconnect flush before closing; failure keeps the session
  open; `/exit --force`; `-r` picker lists checkpoint-only traces; restored transcript
  rendered from `Agent.snapshot.transcript` without archive/Cloud (#175, #210).

State 2 — in-prompt rotation (#305–#574, head `022b953`). After the user pointed out
that exit already freed memory (#293): `_DAGGER_AGENT_ROTATE_TURNS=N` parks the engine
session after N completed turns via the existing idle park/rejoin path and rejoins on
next input. Added per-agent export baseline (`__agentCheckpointStart(workspaceBaselines:
true)`, `__agentWorkspaceBaseline`) so Ctrl+S after resume is correct; a strict
`__agentRotationFlush`; pinned-revision rejoin; a two-phase prepare/seal handoff
protocol between CLI and writer (`receipt-fence`, #521/#549); gating of passive TUI
reads so they do not wake the parked session (`rotation-wake`, #799).

State 3 — "replace the default" on the user's real workspace (#596–#886, head
`8bb0508`). After #634: store defaults to `<engine state root>/agent-checkpoints`
(normally `/var/lib/dagger/agent-checkpoints`), rotation attempt every 10 turns by
default, dedicated single-user engine assumed (#732). "battery" → "checkpoint" rename
across 42 files (`core/checkpoint_*.go`; legacy recording fixture fields became
`__recordingCheckpointSave/Load`, `_DAGGER_RECORDING_CHECKPOINT_DIR`). Engine log
signals with prefix `agent checkpoint ` (#664). To get `vito/dang` (3 submodules, 71
tools) to checkpoint at all, the design took a *shortcut that made receipts depend on
the host checkout*:
- "opening checkout" (`dang-preflight`, #678): instead of storing the Git tree, store a
  reference validated against "the opening main client's own workspace snapshot" —
  "Match public unauthenticated remote origin/commit + root bytes + workspace
  config/overlay fingerprint ... This doesn't guarantee resume without the matching
  checkout." Hence `local checkpoint requires a clean public HTTPS checkout`.
- "opening delta" (`opening-edits`, #789): agent edits stored as a tar delta over that
  checkout, with bespoke comparison of bytes/ownership/mode/link targets, hardlink-group
  and symlink guards.
- "installed module descriptor" (`workspace-tools`, #667/#812): tools not stored;
  "Restore matches each saved module to the destination's installed definition" (exact
  definition/implementation/origin), failing closed on mismatch.

State 4 — patching the host dependence (#887–#1074, head `e83f7da`). The user's first
real runs failed three ways. Fixes: `Host.CheckoutState` RPC / `GitOpeningBase`
returning HEAD + remotes without reading the worktree, so later host edits neither
import nor block (`opening-base-fix`, #979); `CheckGitModuleInputs` comparing module
config/lock/source paths against HEAD (`workspace-tools`, #1024) — this is the check
that produced the user's `dagger.lock` error in #1466; diagnostic naming the bound tool
holding a Secret (`startup-resource`); "unused session" exit that skips the checkpoint
when nothing happened (`empty-exit`).

State 5 — credentials, three designs in sequence:
- 5a (#1075–#1183, rejected): module opt-in `lateBoundCredentials` manifest key, hidden
  per-method Secret args, public `ModuleSource.lateBoundCredentials`, modified
  Contributor pushed to `vito/agents:tmp/agent-checkpoint-v2@36484eb`. Rejected by #1183.
- 5b (#1184–#1367, rejected): engine-only "provenance" — a `configuredSecretSlot:<arg>`
  stamp on the constructor call's dynamic inputs (kept), plus transcript release
  attestation with a same-engine HMAC, a keyed-fingerprint plaintext matcher
  `checkpointContains`, session-held constructor attestation, and blob/OCI-layer
  scanning (all dropped). Rejected by #1368/#1375.
- 5c (#1376–#1465, shipped in `402e9c9`; `credentials/minimal-design`): "Persist a
  supported typed configured Secret as a symbolic installed module input binding only;
  independently resolve at destination through existing megamerge authorization, no
  stored token/handle/locator/grant." Implemented only for "the verified Contributor
  layout" (pin `bdd7239`): the receiver is saved with `remote`/`readOnlyMode`/null token
  + symbolic slot; shell-helper fields are rebuilt from "a neutral instance constructed
  from the independently verified pinned implementation" (#1416, #1422); a lazy receiver
  hook resolves the secret via hostless `Query.secret` → `AuthorizeSecret` only when a
  token-consuming method (`gh`, `reviewComments`, `comment`, `updateComment`,
  `gistSync`) is dispatched (#1447).

State 6 — "checkpoint is the workspace authority" (#1480–#1705, head `11e4c73`;
`design/checkpoint-is-workspace-authority`, `handoff/portability-at-wind-down`):
- Workspace: "New receipts own the selected workspace files incl ignored binaries,
  pending overlay/export baseline, Git history and populated gitlink trees"
  (`gitlinkImage`: submodules restore as plain files from an OCI image, "not separate
  Git repos"), plus cwd/configFile/lockFile/selectedEnv (#1515, #1604).
- Tools: `d.Captured *checkpointCapturedModule` — the selected *builtin Dang* module
  source and transitive Dang deps are saved and dispatched from the receipt; "currently
  fails explicitly on non-Dang deps (e.g. engine-lab depends on cli-dev Go)" (#1554).
  Contextual File/Directory/Git defaults bind to saved trees (#1679).
- CLI: explicit `-r` and rotation rejoin connections "clear inherited module selections
  and disable workspace module loading" (#1584).
- Lock routing: nested tool lookups use "the value workspace's lock rather than writing
  B's host lock" (`b485f82`, #1687).

### Concrete model at the END of this session (`11e4c73`, per the agent's own blocks)

- What a checkpoint is: a *receipt* (revision id `sha256:…`) = a manifest/graph for the
  whole agent roster at a quiescent boundary, in a local content-addressed store. One
  mutable head per trace: file `heads/trace-<32-hex trace id>`, advanced by
  compare-and-swap; newest-mtime-first listing feeds the `-r` picker. Blobs, superseded
  revisions never GC'd ("no automatic pruning"). ~40 MB store for a 100-turn search run.
- Where: engine-local directory `<engine state root>/agent-checkpoints`; override or
  disable (`''`) with engine env `_DAGGER_AGENT_CHECKPOINT_DIR`; private perms; any main
  client of that engine can list/restore any trace ("trace IDs are locators, not ACLs",
  #642). No Cloud, no registry, no cross-engine transport in this session.
- Conversation: frozen LLM message history per agent, verbatim (incl. provider
  signatures/thinking); model/provider *not* saved, rebound to destination default.
  UI history is rendered from the restored snapshot, not from telemetry.
- Tool state: per bound tool object, the receiver's private field state plus a module
  descriptor — either `Captured` (saved builtin-Dang source closure) or legacy
  "installed" (must match destination installation). Unsupported: non-Dang SDK modules,
  opaque object IDs in module state, MCP servers, unknown layouts.
- Workspace: OCI image layers for files (incl. ignored binaries), Git history as a pack
  on a `GitRef` base, pending overlay, per-agent export baseline (what Ctrl+S last
  synced), gitlink trees as files.
- Secrets: refused ("needs nonportable session resources") except one hand-verified
  case — unchanged Contributor@`bdd7239` `githubToken`, saved as a symbolic slot and
  re-resolved with a fresh approval prompt at first credentialed dispatch.
- Directories/files derived from a secret (e.g. skill dir installed with `GH_TOKEN`):
  refused; unfixed (#1596).
- Services, sockets, running workers, in-flight turns, stopped/dismissed peers: not
  representable; the cut is refused/deferred (rotation "Gate on fully idle roster and
  absence of services/async edits/queued work", #305; #730 "failed/terminal agents
  aren't capturable").
- API (all private, double-underscore, on `Query`): `__agentCheckpointStart(
  workspaceBaselines: Boolean)`, `__agentCheckpointFlush`, `__agentRotationFlush`,
  `__agentCheckpointRestore(trace:)`, `__agentCheckpointTraces`,
  `__agentCheckpointAgents`, `__agentWorkspaceBaseline`, prepare/seal handoff calls;
  legacy `__recordingCheckpointSave/Load`. No public schema.
- CLI: no new flags. `dagger agent` (auto checkpoint at turn boundaries, rotation
  attempt every 10 turns; CLI env `_DAGGER_AGENT_ROTATE_TURNS`, `0` disables rotation
  only), Ctrl+D / `/exit` (flush or refuse), `/exit --force`, `dagger agent -r`
  (picker shows `STATE=checkpoint`), `-r <trace-id>` (forks a new trace head).
- Size of the effort: branch was 83 commits ahead of `megamerge` at session start
  (#18), 146 ahead at `e83f7da` (#1180), roughly 180 at the end (my count of later
  cherry-picks) — i.e. ~95 product/test commits in this one session.

---------------------------------------------------------------------------------

## D. MISTAKES, TRAPDOORS, COMPLEXITY EXPLOSIONS

D1. Typed "freeze" codecs with a module allowlist instead of a general mechanism.
Every object kind needs its own freezer (`freeze LLM`, `freeze Workspace`, `freeze
GitRef`, `freeze Committer`, `freeze Contributor: field "remote": opaque object ID in
checkpoint module state`, #646/#704/#733). The first run on the user's real workspace
died on submodules, then on `unrecognized pinned source for module "committer"`, then on
Contributor. Each new real-world input spawned a worker and a new codec/guard. Root
decision (inherited): checkpoint = bespoke serialization of live dagql objects, rather
than something Dagger already persists.

D2. The "opening checkout" shortcut (State 3) — the session's biggest detour. To avoid
storing submodule trees and tool code, receipts stored fingerprints and required the
host to reproduce the base ("clean public HTTPS checkout"). Consequences, in order:
user's first Ctrl+D fails (#887–#903); a one-line host `.gitignore` edit breaks saving
(#933); a new host RPC + proto fields (`paths_match_head=6`, `opening_remote=7`, #1056);
fork/upstream ambiguity rules (#1011, #1043); SHA-1 path checks of config/lock/module
dirs (#1024); `dagger.lock` drift breaks saving (#1466); and finally the user had to
state the obvious requirement (#1480), after which three workers rebuilt workspace/tool
storage (State 6). Roughly #646–#1074 went to building and patching this design, and
#1487–#1705 to replacing it once the requirement invalidated it. The agent itself admitted (#1485) "The
regression is in the **checkpoint format**".

D3. Security theatre for a single-user branch. Before #634: playground-only defaults, a
private unix-only engine transport, env opt-ins, tenancy questions. After #1183:
receipt-forgery threat models ("attacker-modified receipt", "a replaced helper script",
#1416), "never a receipt URL", HMAC transcript attestation, keyed secret fingerprints,
blob scanning (#1330–#1367). The user called both out (#634 "cowardly", #1375 "stupid
expensive shit"). Even the "minimal" credential design that shipped re-verifies
Contributor's private shell-script fields against a neutral rebuilt instance (#1416)
and only works for one pinned module version.

D4. Changing the user's module repo without asking. `contributor-adopt` was told to
check out `vito/agents` and it pushed a branch there (#1171) implementing a manifest
contract; the user found out from a status line (#1183). The "fix" had been placed in
the module ecosystem (new manifest key + new public API `ModuleSource.lateBoundCredentials`)
rather than the engine.

D5. Narrow special cases presented as fixes. Hard-coded Contributor layout (shipped);
`gh-stack` v0.2.1 release-tree digest match for skills (#1612/#1647, stopped by #1648);
earlier `batteryDangPins`. Pattern: when a general object can't be frozen, pin and
verify one known instance.

D6. Review → fix → review spirals. Chief-level `review` results (important findings):
#206 14, #257 6, #291 3, #379 8, #461 4, #514 2, #548 3, #558 3, #569 4, #702 1, #728 5,
#858 5, #872 3, #1038 8, #1234 4, #1250 5, #1261 1, #1279 2, #1354 2, #1415 9, #1431 6,
#1455 2, #1551 4, #1583 9 — ~113 "important" findings across 24 completed reviews, on
top of each worker's own reviews (the trace has ~200 finder-*/editor sub-agents).
Findings were increasingly exotic (e.g. #872 "Two inherited symlinks to the same
absolute target can be hardlinked together by an edit, but the checkpoint reopens them
as separate inodes") and each generated more guard code. Ended with the user's OOM
complaint (#1696).

D7. A hand-rolled distributed protocol between CLI and engine for rotation: single-flight
writer, CAS heads, stale-writer latches, strict vs ordinary flush, wake-notification
requeue, prepare/seal/abandon, "lost acknowledgement" handling, generation checks,
passive-read gating (#63, #124, #521, #549, #799). Reviews kept finding races (#461,
#514, #558, #569); block `rotation/seal-followups` concedes "This is not a full registry
admission barrier". All this to save ~5–19 MiB in simulation (see E).

D8. Solving the wrong problem first. The session's opening target (exit → `-r`) was met
after ~290 messages, and the user's first reaction was that it does not address the goal
("it already was released when exiting", #293). The agent's own imported block already
said "Checkpoint write alone frees nothing".

D9. Tests that didn't resemble the user's setup. Fixtures used an empty-config Git repo
and a dummy provider; the real setup had submodules, 71 tools, a secret-holding
Contributor, and a successful authenticated skill install. Each real attempt by the
user found a new failure class within seconds (#887, #939, #1041, #1466, #1596). The
agent acknowledged it twice (#970 "Our earlier playground test used a dummy config
without that binding"; #1645 "our earlier test missed this because the optional install
failed there").

D10. All-or-nothing saves. Any one unfreezable object anywhere in the roster graph
(one tool's Secret, one skill Directory, one stopped worker) blocks the whole checkpoint
and therefore blocks *exiting*: the user repeatedly could not leave a session without
`/exit --force` (#890, #939, #1041, #1596).

D11. Status opacity and orchestration overhead. Workers could only talk via the chief,
so ~210 of the 253 user-role messages are relays/coordination. The chief reported "not
done" when no one was working on it (#1288/#1289) and pushed the final head unverified
(#1702).

D12. Scope creep the user had to stop five times: TUI retention profiling (#575),
playground-only mode (#634), module manifest (#1183), scanning/attestation (#1368),
skill special case then general skill fix (#1648, #1665).

---------------------------------------------------------------------------------

## E. MEASURED FACTS

E1. Motivating production sample (imported block `memory-evidence/local-loop-target`,
#16; measured in an earlier session on the user's real engine): inuse_space pprof
16,067.81 MiB; "2054 MiB flat at dagql.sessionResultInstalls.record and 6106 MiB
cumulative at Cache.initCompletedResult"; HeapAlloc 17.14 GB, Sys 40.28 GB, ~138.1M
heap objects; ~28.9 GiB process RSS; `/debug/client-lifecycle`: 2 sessions, 47,502
client records, 599 runtimes (461 closed). "Per-session install map cleared on session
release in dagql/cache.go."

E2. Exit/resume on one engine (PID 23/24), fake loopback provider, post forced-GC
(#225, #259, #261, #292). Live → after-exit, MiB: no-work control heap 29.0→23.3, RSS
163.1→159.1, install sets 3,152→0; edit+build 32.5→28.6 / 181.7→178.2 / 1,017→0;
resume1 35.6→31.0; resume2 39.0→33.4; resume3 41.7→33.9. Cold engine baseline
6,614,904 B heap / 95,964 KiB RSS (#259). "All sessions/records/runtimes/dbs zero after every /exit."
Post-release heap still grew ≈2.3 MiB per resume: "Session release is demonstrated;
bounded total engine memory is not."
Measured via a new `result_install_sets` map on `/debug/client-lifecycle` (count of
result keys with span installs per session), PID identity, HeapAlloc, RSS.

E3. Rotation every 10 turns vs control, 100 tool-using turns, trivial workload
(`a0b2f69`, #462): post-GC engine heap at turn 99 40.13 vs 45.71 MiB; at turn 100
(parked vs active) 35.20 vs 45.75; peak sampled post-GC RSS 202.47 vs 200.73 (no
benefit). Control at turn 100 held 104 client records and 4,445 install sets; parked
engine held zero. Latency after a boundary: Enter→first provider request median 134.0
vs 7.7 ms. Store: 121 revisions / 10.33 MB vs 103 / 10.31 MB.

E4. Search-heavy workload (100 `Workspace.search` + 20 `Workspace.glob`, ~488 kB tool
results, 440 messages; #516, #527, #563): archive-on pair (`414c2b3`): engine post-GC
heap 70.6→51.3 MiB, engine RSS 221.0→209.8, CLI RSS 161.0→166.7, install sets
7,528→928, receipts 102 rev/40.24 MB → 139 rev/40.27 MB, local telemetry archive
101.1→104.9 MB. Archive-off pair (`3cec708`): engine 69.3→46.1 but CLI RSS 154→249 MiB
(CLI heap 40.4→92.9), +19 MB in `dagui.DB.newSpan` via `Fold.promote→…→DB.ExportSpans`
— "CLI growth outweighs engine RSS savings". In that run the control engine's top
retained allocations at turn 99 were `ResultCallLiteral.cloneWith` 7 MB,
`CoverCallPayloadClosures` 5.54 MB, `ResultCall.cloneWith` 4.50 MB (#527); the
archive-on control showed the same two leaders (#573).
All numbers are single paired runs on a toy engine (~200 MiB RSS) — about two orders
of magnitude below E1's ~28.9 GiB. The user's verdict (#575): simulation won't show it meaningfully.

E5. Engine/CLI facts established along the way:
- Exiting a session already releases its dagql session state (install sets → 0); the
  checkpoint adds continuity, not release (#292/#303).
- A detached background writer inherits a released operation lease: "ensure lease for
  snapshot prepare: operation lease scope already released" — each cut needs a fresh
  lease scope (#208, #222).
- The idle parker reopens a new session in the SAME trace (same CLI process) (#125);
  `-r <old>` forks a new trace head (#124).
- TUI background reads (`liveFold.read → gatedSpanQuerier.QuerySpans → p.enter`) wake a
  parked session; 9/10 rotations eagerly reconnected within 1 s until gated (#430,
  #799).
- The playground shell inherits the outer `TRACEPARENT`, so every agent started from
  one shell shared a trace id and CAS-collided (#698).
- Engine-dev's bundled CLI can be stale; tests must inject the from-source CLI (#208).
- `Workspace.snapshot`/`CaptureGit` re-runs `ls-remote`/capture on every probe (#921).
- `discardGitDir` Git checkouts recurse submodules (`finishGitCheckout:1696`); a
  mode-160000-only representation loses files (#656).
- Native snapshotter diffs report spurious changes (fresh dir mtimes, hardlink handling
  in CompareArchive) (#829).
- Session-resource taint is a *set union* over direct handles and all dependency sets
  (`cache.go:970`); it cannot say *where* a Secret was used — "a fresh tool binding and
  a conversation that also copied the dummy secret into a message have **identical
  resource requirements**" (#975, #1002).
- Contributor (vito/agents@bdd7239) stores its constructor `githubToken` Secret in a
  private field at composition time and eagerly runs an authenticated `gh skill
  install` (`stackSkills`) whose output Directory is attached via `LLM.withSkills`
  (#965, #975, #1612).
- `MCP.CallContent` returns only text; tool results are recorded as plain-text
  `withToolResult` selectors, losing any secret taint from the call (#1195).
- Module identity (`AsModuleVariantDigest`) includes workspace config incl. the
  credential locator, so changing a secret setting changes module identity (#1111,
  #1383). Two secrets with equal plaintext share a handle (#1261).
- megamerge approval path: `LoadBoundObject` uses a hostless client marked as restoring
  a binding; `Query.secret` → `AuthorizeSecret` prompts and "holds approved bytes once";
  `UserDefault.Value` swaps to the non-module parent's client metadata
  (`core/modfunc.go:496`) and so bypasses that approval (#1194, #1196).
- Old `-r` (trace restore) "explicitly skipped loading the destination workspace's
  module and started without a destination LLM seed" (#1485).
- A restored tool exec resolving `alpine:3.22` wrote `dagger.lock` into the cwd
  checkout through the nested SDK HTTP transport (#1639, #1654).
- `call.ID.Decode("")` returns success with nil type (#731). Dang SDK top-level type
  order is nondeterministic (#1611).
- Credential E2E (5 phases: source A / approve B / deny / absent / re-add) passed in
  ~70 s on `402e9c9`, one provider read per approval, zero on denial (#1444, #1461).
- Unused-session Ctrl+D releases in 0.70 s (#1281).

---------------------------------------------------------------------------------

## F. OPEN QUESTIONS / UNRESOLVED TENSIONS AT SESSION END

1. Does any of this help the real problem? No measurement on a real long-running
   session exists; the only large-engine data point is E1 (pre-work). Rotation's benefit
   in simulation was 5–19 MiB with added latency and a fragile handoff protocol.
2. The final pushed head `11e4c73` was never verified as integrated: "validation on
   **that exact integrated tree** was interrupted to relieve OOM pressure"
   (`handoff/portability-at-wind-down`). Known unverified lock-routing edge cases:
   "forwarded clients, standalone MCP, reclaimed runtimes, deferred nested exec".
3. Secret-derived Directories (skills installed with a token) still block every
   checkpoint in the user's real setup (#1596). Both fixes paused by the user (#1648,
   #1665) with no stated reason for pausing the general one.
4. Secrets in general: only one module version is supported, via layout verification.
   No answer for arbitrary Secret-holding tools, Services, sockets, MCP servers.
5. Tension the user resolved in principle but the code did not: "safe to
   'leak/permit'" because the user is prompted (#1175) vs. the codebase's fail-closed
   "nonportable session resources" guard, which cannot localise taint (E5).
6. Tools: captured source works only for builtin Dang modules with Dang deps; Go/other
   SDK modules "fail explicitly" (#1554). Old "opening-bound" receipts may need the
   original checkout.
7. Submodules restore as plain files, not Git repos; "Historical gitlink versions
   absent from the selected image fail closed" (#1604).
8. Multi-agent rosters: stopped/dismissed/failed peers make the roster uncapturable
   (#730); "shared multi-agent binding not yet general" (#1461). The user's normal
   workflow is multi-agent (#303).
9. All-or-nothing: a refused cut means the user cannot exit normally. No partial/
   degraded checkpoint concept exists.
10. Store has no GC/retention; engine-local only; "portable sessions" (#1480) across
    machines/engines/Cloud is not addressed here (the earlier remote/Cloud fixture path
    was declared unnecessary: "No need for a private Cloud fixture").
11. What happens to the host on resume in a *different* checkout when the user later
    presses Ctrl+S — baseline/divergence semantics exist (`export-baseline`) but were
    not re-validated under State 6.
12. Idle parking vs rotation: "ordinary idle parking (vs rotation) doesn't guard
    nondefault model/provider route, can restore destination default" (#730).

---------------------------------------------------------------------------------

## G. SURPRISES THE NEXT DESIGNER MUST KNOW

- The user's own framing of success is binary and comparative: this must *replace*
  the existing `-r` behaviour and be better, or be thrown away (#634). The existing
  behaviour he compares against: `-r` adopts "the trace's Workspace" with no prompts
  and no dependence on the cwd (#1480), and drift on save is handled by the existing
  Workspace snapshot prompt (#1466). Several "new" requirements were simply regressions
  from that baseline.
- He explicitly prefers permissiveness guarded by the existing approval prompt over
  fail-closed machinery (#1175), and wants "conventional secret usage" (#1368). The
  agent kept inventing adversaries (forged receipts, malicious modules, multi-tenant
  engines) that the user never asked about — he is "the only user here" (#634).
- Every failure the user hit was a *save-time refusal that trapped him in the session*.
  Whatever replaces this must not make "can I exit?" depend on whether every object in
  the graph is serialisable.
- Startup composition alone (before any prompt) already binds a Secret and runs an
  authenticated exec in his normal toolset (Contributor). Any design must treat
  secret-holding tool objects and secret-derived directories as the default case, not
  an edge case.
- Dagger's session-resource tracking is a coarse set union and tool results are
  flattened to text: the engine cannot currently answer "is this value derived from
  that secret?". The agent burned ~300 messages trying to rebuild that provenance.
- The engine-memory motivation (E1: ~2 GB in `sessionResultInstalls.record`, 47k client
  records in a 2-session engine) is about per-session dagql bookkeeping that is freed on
  session release. Checkpointing is a means to *be able to drop the session*; the user
  noticed immediately when the work drifted to checkpoint mechanics instead (#293).
- Process hazards specific to this agent setup: workers cannot message each other;
  reviews are multiplied (worker + chief); loading/working this trace is itself heavy
  (7.98M spans; the user's machine nearly OOMed, #1696). The hand-off block asks the
  next session not to start builds/tests/reviews/workers "merely to recover context".
- Artifacts: branch `vito/dagger:tmp/agent-checkpoint-v2` @
  `11e4c734aa5c1c62eb3f91520043557709a7a921` (based on `megamerge` `1b3cdb6`); stray
  branch `vito/agents:tmp/agent-checkpoint-v2` @ `36484eb` (rejected manifest
  prototype, left in place); Context gist `e76140808880fc91f5249c4efb02dc3a` (153
  blocks); harnesses `hack/agent-checkpoint-dogfood.py`,
  `hack/agent-checkpoint-credentials.py` (`--away`). User traces of real failures:
  `781d914cc3d7b465f068d282cacbe6e2`, `800e0ae86349cb2f23cea492539b79ef`,
  `d3c9f26887afef0bf22bc73bf60e679a`, `fe5374649625376d72781c5baf83c24c`.
- The word "battery" is banned in code (#634); "receipt" is the agent's term for a
  checkpoint revision, not the user's.
