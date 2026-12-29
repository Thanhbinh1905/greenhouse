# Full pipeline

The `full` preset runs review, repair, test, docs, lint, push, PR and CI on a private candidate. It ends at `ci-ready`, or at `locally-ready` for a local-only plan. Greenhouse never merges.

To drive a full run without a terminal, see the [Worker contract v1](worker-contract-v1.md).

## Command plan

Apply the `full` preset, then Prepare. Prepare loads the command plan from one of two files:

1. `.greenhouse-pipeline.json` in the repository, when that file exists.
2. Otherwise, a private per-user plan in `GREENHOUSE_HOME`, with mode 0600: `pipeline.json` or any `pipelines/<name>.json`.

The repository file overrides the per-user plan as a whole. An untrusted repository file never falls back to the per-user plan.

### One daemon, several repositories

Prepare selects the per-user plan whose `remote` matches a fetch URL of one of the candidate's Git remotes. `git@host:owner/repo.git`, `ssh://git@host/owner/repo` and `https://host/owner/repo` name the same repository; a local path matches its cleaned form.

- Exactly one match: Prepare uses that plan, with its commands, remote, forge repository, pull base and required checks.
- A plan without `remote`, or a candidate without remotes, selects the plan only when it is the only one configured.
- No match: Prepare refuses before any stage runs, for example `no pipeline for remote github.com/acme/shed; configured: pipeline.json (github.com/acme/garden), pipelines/posse.json (github.com/acme/posse)`. `next` is the command that adds a plan for this remote.
- More than one match: Prepare refuses as ambiguous and lists the same plans. `next` names the matching files and the command that takes an extra one out of use.

To add a repository, copy its plan to `GREENHOUSE_HOME/pipelines/<name>.json` and run `chmod 600` on it. The next Prepare reads it; the daemon needs no restart. `pipeline.json` keeps working as one of the plans.

The repository plan must be trusted before Prepare can load it:

1. Inspect the repository status.
2. Send `trust` with the reported `pipeline_digest`.

A file change invalidates that trust. The existing repository `trust` action handles both `.greenhouse.json` and `.greenhouse-pipeline.json`; trust each file by its reported digest. See [repository overrides and trust](configuration.md#repository-overrides-and-trust).

Both files use the same version-2 schema, including `"budget_unit":"rounds"`. A plan can declare test, docs and lint commands, forge delivery, required checks and the PR base:

```json
{"version":2,"budget_unit":"rounds","name":"Greenhouse","email":"greenhouse@example.invalid",
 "remote":"git@github.com:acme/garden.git","github_owner":"acme","github_repo":"garden","pull_base":"main",
 "required_checks":["CI / test"],
 "test":[["/absolute/path/to/test-runner","./..."]],
 "lint":[["/absolute/path/to/linter"]],
 "docs":[["/absolute/path/to/doc-build"]],
 "docs_paths":["README.md"],
 "not_applicable":{},
 "repairs":["test","lint","docs"],
 "repair_limit":2,
 "yolo":{"actor":"night-shift","cap":"final-fix"},
 "grants":[{"authority":"add-files","stages":["test"],"paths":["testdata/"],"reason":"test repairs may add fixtures"}]}
```

`run.pipeline.plan_sources` identifies the source of each plan field. The pipeline records the digest of each command executable.

## Stages

`pipeline` (line client `g`) runs the stages in order on a managed private candidate worktree.

| Stage | What it does |
| --- | --- |
| intent | Loads the prepared intent, the exact target and the command plan. No process runs. |
| sync | Runs `git merge-base --is-ancestor` and, when needed, `git merge --no-ff` of the target through the command runner. It never rebases. |
| review | An independent reviewer reviews the exact candidate. When `review_shards` is enabled, a change of three or more paths can be split into [feature shards](embedding.md#feature-shards), each reviewed on its own, followed by a boundary pass. The full contract also returns a documentation assessment. |
| test, docs, lint | The configured commands run directly in the candidate, never through an agent. |
| push | The controller probes the configured remote ref, then pushes the exact candidate without force. |
| PR | The GitHub forge adapter finds an open PR for the configured branch, or creates one. |
| CI | The adapter waits for the trusted `required_checks` on the exact candidate SHA. |

### Sync conflicts

A conflict aborts the merge, opens a gate and parks the run. The author has two ways out:

- Resolve the conflict in the source and start a New run.
- Send `resolve-conflict` (line client `m`) with the current `gate_id`. This authorizes the fixer to edit only the conflicted paths and commit the merge.

### Review findings

Actionable findings go to a repair or a decision, as the [mode](#modes-and-decisions) decides. A P3 finding, or one without an action, is informational: it stays visible and blocks nothing.

#### Carried findings

Every review receives each open finding from earlier reviews, including a finding outside the changed paths, and returns a `resolutions` item for it: the finding id or at least its first 8 characters, a `check` of `resolved` or `open`, and a `reason`. A resolved item also names a `kind` and its evidence. Stored records and `host_result` show `resolved` as `confirmed` and `open` as `rejected`.

| `kind` | Meaning | Evidence |
| --- | --- | --- |
| `fixed` | The candidate resolves the finding | `file`, `start` and `end` on candidate lines changed since the head where the finding was first reported (`first_head`), or since the review base when that head cannot be read. A report that repeats an earlier finding, or overlaps one and is at least as severe, keeps its first head. For removed lines, cite where they were removed; for a deleted file, the finding's file and range. |
| `not-a-problem` | The finding was not a real defect | A range in the finding's file that overlaps the finding |
| `deferred` | Answers a fixer's `deferred` response | The answered decision; no code range |

A finding stays open when the reviewer answers `open`, gives no answer (`not-answered`), or gives an invalid, repeated or unknown-id item. Greenhouse ignores such an item, records a diagnostic and does not fail the review. An ignored item that says `open` still counts as `open`. A conflict that names a finding it cannot cancel is ignored the same way, and the new finding stays. Only a report of the same finding overrules a `resolved` answer or reopens a closed finding: one with the same id, or one that names the earlier finding in `repeats`. The reviewer reports a carried finding again only when it answers `open`. A different defect on the same lines gets its own entry, and the resolved finding closes. An unknown id in `repeats` is ignored with a diagnostic. Intent text alone is not evidence.

A review split by size or into feature shards gives each finding to one part or shard. Independent passes all receive it. A pass or round that gives no answer does not count, and one `open` answer outweighs any number of `resolved` answers. A finding closes only if no shard, pass or follow-up round of the review answered `open` or reported it again. A round that could not read the finding's file does not count. P2 and P3 findings are checked the same way and never block. Inspect and the PR text list open and resolved findings separately.

An earlier finding that is already closed and overlaps the diff is listed as context. It takes no answer, and a new blocking finding may name it as a conflict.

### Command stages

Each test, docs or lint result records the argv, the executable digest, the exit code and the last 16 KiB of output. A command that edits the candidate stops the stage for a decision (`needs-decision`); it is never repaired automatically.

The docs stage also needs the current review to report documentation as `documented` or `not-needed`. A passing doc build alone does not pass it.

### Cancellation

Cancelling a run lets its active step finish, then marks the run cancelled. A completed step keeps its evidence. An unknown write outcome requires recovery instead of cancellation. On startup, Greenhouse settles an orphaned cancellation and an interrupted CI step. It keeps interrupted push and PR steps in recovery because either may have changed the remote.

### Delivery

- After an interrupted push, the controller checks the remote ref before it retries. An unexpected remote head blocks delivery.
- A successor run looks for the latest recorded Greenhouse PR from the same repository, worktree, source branch, remote, and base. It reuses the PR only when it is open and its remote head matches the last head Greenhouse pushed. Greenhouse pushes with a lease on that exact head, updates the PR title and body, and checks only the new candidate.
- Before that push, Greenhouse records the PR branch, expected old head, and candidate in the push stage. After a restart, Greenhouse accepts the candidate PR head only when it matches that saved push intent. A moved head, closed or merged PR, missing PR, or refused lease leaves the earlier PR untouched. Greenhouse opens a new PR and names the earlier one and the reason in the new PR body.
- The PR number and URL persist for CI reconciliation. Once Greenhouse pushes a successor candidate, the earlier run keeps its history and URL but no longer reports current delivery.
- `GREENHOUSE_GITHUB_API` can point to a local fixture; production defaults to GitHub's API. For each forge request, Greenhouse resolves authentication from `GH_TOKEN`, then `GITHUB_TOKEN`, then `gh auth token`. If none is available, the PR stage fails with `forge auth: no GitHub token; set GH_TOKEN or run gh auth login`. A cancelled or timed-out `gh auth token` lookup returns its context error instead of the missing-token error.
- CI requires each named check exactly once, completed successfully for the exact candidate SHA. During polling, the adapter verifies that the persisted PR number still points to that SHA.
- CI waits up to 10 minutes without a queued or running check or a check-state change. It then parks with `no check is running and required check <name> has not appeared for 10 minutes`. A queued or running check, or changed check state, resets the idle timer.
- CI also has a 60-minute total limit. It parks with `CI still running after 60 minutes: <names>` when a check never finishes. Incomplete check-run pages make progress unknown, so they do not trigger the idle limit; the total limit still applies.
- Failed checks outside `required_checks` do not fail the stage. Missing, duplicate, pending, failed, stale and unknown required checks block CI readiness.
- Transport failures get at most three attempts (two retries) with persisted exponential backoff. Exhaustion parks the run without dispatching a fixer.

### Unconfigured and not-applicable stages

- A stage with no configured command is `unconfigured` and blocks.
- A stage listed in `not_applicable` needs a reason and shows as not applicable.
- A local-only plan must mark push, PR and CI not applicable explicitly. Otherwise missing delivery configuration blocks the pipeline. It may set `remote`, on any Git host, to select its repository, and must leave out `github_owner`, `github_repo` and `pull_base`.
- A not-applicable docs stage still fails when the review reports documentation as `missing`.
- An executable whose digest changed since Prepare stops its stage.

## Gate repairs

When the mode allows it, a failing test, lint, docs or CI stage listed in `repairs` starts the fixer from `fixer.json` in the private candidate.

- The fixer may edit only files changed since the target, plus `docs_paths` for docs.
- The controller commits the change as a new candidate.
- A bounded CI repair creates a new candidate, then reruns review and the affected local and delivery gates.
- Gate repairs use `repair_limit`, separate from the review-round limit. Exhausting either parks the run.
- A repaired stage stays `repaired-unreviewed` until the new candidate passes review and the stage reruns.

## What reruns when inputs change

Every stage's evidence binds its declared inputs:

| Stage | Inputs |
| --- | --- |
| intent | intent, target, plan digest |
| sync | candidate, target, plan digest |
| review | candidate, target, intent, preset, reviewer configuration, selected rules with their content digests, and pending resolution responses |
| docs | candidate, plan digest, and the current review's input digest |
| ci | candidate, plan digest, PR number and head |
| other stages | candidate, plan digest |

| Change | Reruns |
| --- | --- |
| New candidate | Review and every gate |
| Rule change | Review and docs |
| Mode or limit change | Nothing |

## Ready states and handback

The run ends `ci-ready` only after the exact candidate passes all configured local gates, push, PR and the trusted GitHub checks. A plan with a remote may mark `ci` not applicable; such a run ends `ci-ready` after push and PR without checking CI. A local-only plan ends at `locally-ready`, and only when it marks push, PR and CI not applicable explicitly.

The terminal and AXI show the PR URL and head.

The separate `handback` action fast-forwards the unchanged, clean source branch to that candidate; see [handback](repair.md#handback). After a successful handback, `delivery.current` remains true while the source repository, worktree, branch, and head match the handed-back candidate and the source worktree is clean. A later commit, branch change, or uncommitted source change makes it false. A ready run that was not handed back follows [Continue a stopped run](#continue-a-stopped-run).

## Continuing and interruption

Running `pipeline` again continues a parked or cancelled run without rerunning current evidence. When an unchanged `push`, `pr` or `ci` stage parks after exhausting three transport attempts, an explicit `pipeline` call resets that stage's retry count and retries it. It does not rerun review or earlier completed stages. For every other case, see [Continue a stopped run](#continue-a-stopped-run).

Restart adopts the result of an interrupted review or command stage when its executor record proves the result. It then parks the run until `pipeline` continues it. Any other interrupted step stays `unknown-outcome` and is never retried.

A command or Git step whose runner outcome is unknown does the same. The run needs [recovery](recovery.md). No other run on the same branch, or in the same worktree, can start a pipeline, repair or conflict fix. Their inspection shows the hazard and omits those actions.

The same rule covers:

- a conflict fix whose merge or abort outcome is unknown
- an ambiguous candidate worktree creation
- a handback fast-forward that leaves the source neither unchanged nor at the candidate

## Continue a stopped run

`inspect` returns the command that continues a stopped run in `next`, with the real run ID. The `greenhouse axi` subcommands also end every refusal and every `blocked` line with a command. Run it as printed; replace only the text in `<...>`.

A finished run (ready, with nothing to hand back) has no `next`.

The command depends on what the stopped run still owns:

- **Nothing**: the candidate is the submitted head, is already in the source branch, or adds only Greenhouse's own clean merge of the submitted head and the target. The candidate branch and worktree are unchanged since.
- **Work**: a commit by a fixer, a conflict fix or a person, or uncommitted edits in the candidate worktree. A one-pass repair that was not handed back also counts.

| Stopped state | Author did nothing | Author committed | Author wants a moved target |
| --- | --- | --- | --- |
| Stage stopped (review, test, docs, lint, push, PR, CI) | `rerun` | `new`; with work `rerun-from-start` | `new`; with work `rerun-from-start --target` |
| Delivery retries exhausted, parked or cancelled | `pipeline` | same as above | same as above |
| Open decision | `decide repair`, `decide final-fix`, otherwise `decide rethink` | `new`; with work `decide rethink` | `new`; with work `decide rethink` |
| Sync conflict | `resolve-conflict` | `new` | `new` |
| Paused | `resume` | `new`; with work `rerun-from-start` | `new`; with work `rerun-from-start --target` |
| `recovery-required` | `recover` with an offered choice; `inspect` while the interrupted command still runs | `recover --choice new-run` | `recover --choice new-run --target` |
| Ready, candidate differs from the source | `handback` | `new`; with work `rerun-from-start` | `new`; with work `rerun-from-start --target` |
| Ready, nothing to hand back | none | `new` | `new` |
| One-pass repair failed | `rerun` | `rerun-from-start` | `rerun-from-start --target` |
| One-pass repair awaiting handback | `handback` | `rerun-from-start` | `rerun-from-start --target` |
| One-pass review with findings | `repair` | `new` | `new` |
| One-pass review inconclusive or cancelled | `rerun` | `new` | `new` |
| Discarded | `new` | `new` | `new` |
| Unverifiable; Greenhouse has already released the run | `pipeline --intent` | `pipeline --intent` | `pipeline --intent --target` |

A person's commit or edit in the candidate worktree, or a changed pipeline plan, also ends the old run. Its command is then the one for a new commit, even when the source did not move.

- `new` starts an unprepared run. It is refused while the run owns work.
- `rerun-from-start` starts a linked run on the current source head with the same settings, intent and target. `--target` and `--intent` replace those.
- `rerun-from-start`, `decide rethink`, `decide discard` and `recover --choice new-run` release owned work without deleting it. Their `explanation` names the candidate branch and the number of commits left there, and any worktree with uncommitted edits.
- After `new` or `decide rethink`, start the run with `pipeline --intent '<what the change should do>' --target '<target branch>'`; `next` fills in the target when `origin/HEAD`, `main` or `master` does not already contain the branch.

None of these commands moves the source branch, except `handback`. When another run on the same branch holds the work, `next` changes to that run's worktree first. For a host-owned run, see [the next command for a host](embedding.md#next-command-for-a-host).

## Pipeline status

AXI returns everything in `run.pipeline`:

- status, failed stage and reason
- gate and conflict paths
- gate-repair usage and limit
- each stage's status, inputs, candidate, runs, repairs and command results
- repair records and superseded reviews

The terminal shows the same stages with distinct markers: `[pass]`, `[pass after repair, rereviewed]`, `[REPAIRED, NOT REVIEWED]`, `[FAIL]`, `[n/a]`, `[UNCONFIGURED]`, `[DECISION]`, `[ACCEPTED RISK]`, `[unsupported]`, `[UNKNOWN]`, `[running]`, `[ ]`, `[stale]`, `[cancelled]` and `[PAUSED]`.

A ready run also shows its outcome. AXI returns the matching key in `run.pipeline.outcome`:

| `outcome` | Terminal |
| --- | --- |
| `clean-pass` | `CLEAN PASS` |
| `repaired-pass` | `REPAIRED PASS (rereviewed after repair)` |
| `partial-review` | `PARTIAL REVIEW (some changed files were not reviewed)` |
| `accepted-risk` | `ACCEPTED RISK (review risk accepted, not a clean pass)` |

The outcome is `accepted-risk` when the review stage was accepted with `accept-head`, or when a deferred finding resolution stands.

### Skipped files

The review stage passes when its only gaps are [skipped files](embedding.md#skipped-files): `binary`, `binary deleted` or `vendored`. The outcome is then `partial-review`. The stage reason and the PR body name the files:

```text
not reviewed: docs/assets/access.png (binary)
```

Any other unreviewed file fails the stage, unless blocking findings open a decision first.

## Modes and decisions

The mode decides who answers a question the pipeline cannot settle alone.

| Mode | Behavior |
| --- | --- |
| `ask` | Every repair waits for an answer. The actionable findings of one review form one decision of kind `findings`; one answer authorizes the whole group or a selected subset. A failing gate that the plan may repair opens a `gate-repair` decision. |
| `auto` (default) | The controller repairs actionable findings and authorized gates without asking. It parks at the review cap and for user-only authority. |
| `yolo` | As `auto`. In addition, the `yolo` entry of the effective pipeline plan names the actor that answers the cap decision with its `cap` choice (`final-fix` or `accept-head`). Without that entry, YOLO parks the questions `auto` would have answered. The YOLO actor never answers a user-only decision, and never chooses `rethink`, `discard` or a cap increase. |

### Finding repairs

A finding repair runs the fixer on the files of the selected findings and commits a new candidate. The new candidate reruns review and every gate.

The next independent review checks the fixer's [resolution responses](repair.md#resolution-responses) under the [carried findings](#carried-findings) rule. `run.pipeline.resolutions` records what each review decided about each carried finding, with its review, candidate, kind and evidence. An entry of kind `rejected` or `not-answered`, or one with `reopened` set, is still open. A finding dismissed with a reason has the kind `dismissed`.

### Disputing a finding

When a finding is factually wrong, answer the decision with `dispute` and put the evidence in `reason`:

```sh
greenhouse axi decide dispute --selected '<finding id>' --reason 'Finding is a string field (authority.go:66); go build ./... passes'
```

- Only the next independent review can close the finding. It receives the evidence as a `disputed` [resolution response](repair.md#resolution-responses).
- If the review confirms the dispute, the finding closes as `dispute-upheld`. If not, the finding stays open and the pipeline continues as the mode decides.
- The candidate does not change and no fixer runs.
- The review uses one round of the cap. When no round is left, it uses the `final-fix` grant, so `dispute` is not offered after that grant is spent.
- One answer covers the whole group or the selected findings, with one reason for all of them.

`findings` decisions offer `dispute`. A `cap` decision offers it only when the current candidate has been reviewed.

### The review cap

The combined cap counts review rounds and finding-repair rounds. `budget` in every response shows `review`, `repair`, their `total` and `limit`. Gate repairs count separately, as `gate_retries` against `gate_limit` (the plan's `repair_limit`). `budget` also carries `final_fix_repair` and `final_fix_review`.

A finding repair starts only when the cap leaves room for the repair and its rereview. Otherwise, or when another review is needed at the cap, the run opens a `cap` decision with these options:

| Option | Effect |
| --- | --- |
| `accept-head` | Accepts the review risk for the exact candidate and review inputs. The review stage shows `[ACCEPTED RISK]`. All other configured stages, including delivery checks, still run and can fail. A new candidate or a rule change voids the acceptance. |
| `final-fix` | Grants one repair and one independent final review outside the cap, recorded in `run.pipeline.final_fix`. Without a repairable finding, it runs the final review directly. It is offered once per run, survives restart, and is never an acceptance. |
| `dispute` | Sends evidence against a finding to one more independent review. See [Disputing a finding](#disputing-a-finding). |
| `increase-cap` | Needs a `limit` above the current one and at most 1000. The `cap-increase` event records the old and new limits, the actor, the reason, and the review and repair usage at that moment. Usage never resets, and Apply refuses a limit below it. |
| `rethink` | Marks the run `rethought` and creates a linked successor run (`predecessor` and `successor`) with the same settings, every finding and its latest resolution. A later review that reports a closed finding reopens it. The old run keeps its reviews, repairs, decisions and candidate ref; `inspect` with its `run_id` shows them. The successor needs a new Prepare. |
| `discard` | Marks the run `discarded` and keeps every record, the candidate branch and its worktree. It deletes nothing and releases the run's custody, so New run becomes possible. It works after the source head moved. |

### Authority decisions

A repair that needs authority beyond the approved intent parks a user-only `authority` decision in every mode. The controller detects:

- an added file (`add-files`)
- a deleted file (`destructive`)
- a changed file mode (`permissions`)
- a change outside the authorized paths (`scope`)

The fixer can also stop without edits and answer `{"escalate":"intent|acceptance|credentials|scope|permissions|destructive","reason":"..."}`.

Nothing is committed. The options are `rethink` and `discard`, plus `grant` when the fixer added or deleted files. Neither a budget nor `accept-head` can answer an authority decision.

### Answering a decision

Answer the open decision with `decide` (line client `d`).

The terminal accepts:

- an option exactly as listed
- a limit in digits
- finding IDs as shown, separated by commas or spaces

Only an empty line selects the whole group. Other input selects the listed IDs after validation.

Narrow screens abbreviate long finding IDs with `…`. A displayed finding ID selects only a unique matching finding. Other values wider than the screen, such as URLs and refs, print whole on their own line. AXI keeps the full IDs.

The request carries the usual run, input, token and action fields; `gate_id` set to the decision ID; `choice`; a `reason`; and `selected` or `limit` where the choice needs them:

```json
{"version":1,"op":"decide","run_id":"...","input_id":"...","gate_id":"decision id","expected":"token","action_id":"unique","choice":"final-fix","reason":"one last repair"}
```

Each answer records the choice, the actor (`terminal`, `axi` or `yolo:<actor>`), the reason as typed and the action ID. Greenhouse generates no quote.

- Replaying an action returns its receipt.
- An answered or superseded decision changes the gate, so a stale answer is refused.
- A rule or limit change supersedes an open decision that is not user-only.
- `pipeline` is refused while a decision is open.

## Fixer authority grants

A repair never adds or deletes files by default. When it does, the controller:

1. commits nothing
2. keeps the edits in the repair's `partial`
3. restores the candidate
4. parks the `authority` decision with category `add-files` or `destructive`, and the attempted paths in `authority_paths`

Answering `grant` records a run grant for exactly those paths at that stage. The stage then repairs again within its normal budget. Only the User can answer it: neither `auto` nor the YOLO actor can.

Either trusted pipeline plan can also declare a grant:

- `authority` is `add-files` or `delete-files`.
- `stages` lists `review`, `test`, `lint`, `docs` or `ci`.
- Each path is a repository-relative file, or a directory ending in `/`.
- A reason is required.

A repository override (`.greenhouse.json`) can never declare a grant.

`run.pipeline.grants` lists every grant with its source (`pipeline.json`, `.greenhouse-pipeline.json` or `run`), actor, reason and deciding decision. The fixer input lists the grants of its stage. Each repair records the changes it made under a grant in `granted`, for example `add-files:testdata/case.json`.

Changed file modes, executable new files and edits outside the authorized paths still park a decision that a grant cannot answer.

## Not supported

Mechanical lint autofix is not supported.
