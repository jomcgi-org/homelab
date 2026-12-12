# Merge authority

The factory author App writes the change, the reviewer App reports a verdict
on the commit, the connector enqueues the factory PR, and GitHub merges it.
The rules for authorizing delivery and interpreting a review live in
[AGENTS.md](../../../AGENTS.md#merge-authority) and [REVIEW.md](../../../REVIEW.md).

```mermaid
flowchart LR
  author["Author App (repository write)"] -->|push branch and open PR| pr["PR head and untrusted diff"]
  pr -->|read only| reviewer["Reviewer App (checks write)"]
  reviewer -->|factory review| checks["GitHub required checks"]
  ci["CI"] -->|pr-checks| checks
  checks -->|head passes| connector["Connector (author App credential)"]
  connector -->|enqueue factory PR| queue["GitHub merge queue"]
  queue -->|test merge group| checks
  checks -->|group passes| queue
  queue -->|merge| main["main"]
```

The connector opens the PR as `jomcgi-factory[bot]` on the issue branch
in the bound repository. The independent reviewer polls every open PR
targeting `main`. It reads the review rules from `main` and treats the
PR as untrusted input. The review agent reports findings. The service
computes the verdict and publishes it as the `factory review` check run
from GitHub App `jomcgi-factory-review` (App ID 5758326), which ruleset
9180009 requires alongside `pr-checks`.
[Required-check decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6882698416)

The reviewer emits `factory.review_transition` for check start, reattachment
and terminal verdict. Both this event and the connector's
`factory.pr_head_delivery` event carry the repository, PR number and head SHA.
The delivery event identifies the native run whose turn the connector synced
to that head. The exporters batch spans outside check and delivery processing.

- **Review order (HOME-220).** Running reviews retain their slots. The poller
  reattaches in-progress checks before starting new reviews. Verified itsaplan
  issue priority orders new starts from urgent to low. The poller reads the
  current issue priority after restart. A failed priority read uses the
  fallback rank and marks the queue observation partial. Within one issue
  rank and `enqueueAuthors` priority, the longest eligible wait goes first
  across polls. For repository and fork heads, GitHub's latest ref activity
  dates the current SHA. PR creation, readiness, skip-label removal,
  reopening and base changes bound that age. If history is incomplete, the
  reviewer uses its first observation of the eligible head. When a
  shared-head hold clears, the remaining PR starts a fresh wait.
  Git commit dates and PR `UpdatedAt` do not set queue order. Observation is
  recorded before check and recovery reads, even while slots are full, and
  kept while history reads retry.
  The reviewer caches ref arrival and refreshes readiness before ordering
  starts. A failed readiness read falls back to observation time, bounded
  by the latest known readiness transition. A changed head or a successful
  start resets the wait. A completed review needing another pass joins
  at its new observation. PR number breaks equal arrival times.
  This prevents later updates from repeatedly overtaking an untouched head
  ([HOME-220](https://factory-plan.jomcgi.dev/factory/issue/HOME-220)).
  `TestWaitingHeadStartsBeforeUpdatedPRs` holds all three slots across three
  ticks of later PR updates and pushes, then checks that the oldest waiting
  head gets the first free slot. It also covers metadata changes on the
  waiting PR and failed check reads. `TestPrioritizeUsesHeadWaitWithinAuthorPriority`
  checks the author override. `TestHeadArrivalOrdersSamePollAndSurvivesRestart`
  checks head arrival order within one poll and after a restart, including a
  new PR opened from an old branch. `TestEligibilityTransitionStartsANewWaitAcrossRestart`
  covers draft readiness and skip removal, including during downtime;
  `TestOlderForkFirstListedLaterStartsBeforeRepositoryHead` covers a later
  poll that discovers an older eligible fork head. `TestReattachmentsKeepOrderBeforeWaitingHeads`
  checks the order of resumed reviews before new starts.

- **Unchanged-tree reuse.** With `reviewer.reuseUnchangedTree`, a head that
  holds the git tree of the PR's last reviewed head sends no code review
  task. It keeps that head's blocking findings and verdict
  (`reviewer/review/reuse.go`). The reviewer compares commit trees and merge
  bases through the GitHub API, and a digest of what the code review also
  read: the binding and its runtime with the Agent system prompt, the kagent
  Agent revision that serves that prompt, the reviewer's own prompt version
  (`reviewPromptVersion`) and a fingerprint of its task text, the PR title
  and description, the trusted comments and the rules. The saved State holds
  that digest as `basis`. An unexplained difference, an unreadable input or a missing basis
  (a State from before this change) gives the head a full review. A new agent
  prompt or reviewer image therefore gets a full review. So does an earlier
  blocking finding that needs evidence or a hold, a commit message that
  answers a finding or names an Activation, and a retry attempt. The
  reviewer still checks again the goal check, the human gate and approval,
  labels, the issue and Semgrep evidence, CI and Joe's decisions for the
  head. For a medium or high finding whose failure depends only on live rollout state,
  the prior review of this tree must explicitly classify it under REVIEW.md,
  “Clearing a finding without a fix”. For such a finding,
  a configured human approver can post the following single-line decision,
  using the exact run and result and the follow-up check specified by the prior review. Supply the RFC3339 time of the run. Other rollout evidence requires a full review.

      Decision: `ID` depends only on live rollout state. I accept RUN_AND_RESULT at TIMESTAMP. After rollout, check CHECK.

  For a medium finding about a behaviour choice, the reviewer can instead
  record the implemented option. An approver selects that exact option with
  the following comment.

      Decision: for `ID`, I choose: OPTION

  The service compares the earlier basis with the current inputs after
  excluding the new decision and revalidates the linked comment during
  assessment. Other new trusted comments trigger full review. The check summary and
  `factory_reviewer_review_sessions_total{path="reused"}` identify reuse.
  The homelab reviewer runs Claude Code 2.1.329 (`claude-opus-5-5`) on
  `projects/factory/harness/claude` for cross-family review against Codex
  coders, with independent TLA+ verification in `projects/factory/harness/model`
  (`reviewer.modelVerifierImage`). Scoped forward interdiffs (up to three files
  and 100 changed lines with patches) route to the interdiff Agent at high effort
  ([HOME-800](https://factory-plan.jomcgi.dev/factory/issue/HOME-800#comment-10837)).

For issue-backed reviews, the service verifies the provenance of decision
evidence. Only the goal assessment receives private issue text. Its public
result uses fixed wording. The connector owns feedback to the delivery
owner on the private issue.
[Evidence decision](https://github.com/jomcgi-org/homelab/pull/8116#issuecomment-6930546469),
[issue record](https://factory-plan.jomcgi.dev/factory/issue/HOME-58#comment-1047),
[public output decision](https://github.com/jomcgi-org/homelab/pull/8116#issuecomment-6931275436),
[private feedback decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-251#comment-2324)

Goal blockers may clear, by Joe's rule
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-157#comment-3904)). The reviewer withdraws an earlier
goal finding when the PR names a different issue, or when the issue's
counted "Done when" list no longer reaches the finding's criterion
(`goalWithdrawn` in `reviewer/review/goal.go`). The withdrawal note is
fixed service text that names the issue keys and criterion number only.
The criteria counter handles a plain numbered or bulleted Done when list.
Unusual Markdown counts nothing, so it withdraws nothing and main's rules
apply. HOME-416 covers plain lists only, and HOME-436 owns unusual Markdown
and full CommonMark parsing
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-416#comment-4353)).

Criterion findings advise on docs, test and spike heads
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1127#comment-17235)).
`goalClass` in `reviewer/review/goal.go` classes each head from GitHub's
file list and the trusted issue title. The saved State keeps the class
(`GoalCheck.Class`), so a replay renders the same findings. On those heads
`goalFindings` renders a `not_met` or `unclear` criterion low, and `Assess`
keeps it low when the same criterion blocked an earlier head. The overall
finding keeps its severity. The goal check span carries `review.goal.class`.

The reviewer stores private goal replies and goal task indexes for 14 days
from first receipt. `reviewer.goalAudit.storage` selects the store
([HOME-1164](https://factory-plan.jomcgi.dev/factory/issue/HOME-1164)):

- `local`: the `factory-reviewer-goal-audit` RWO volume. It pins the
  reviewer to the volume's node.
- `mirror` (for the migration): the volume stays the source, and the
  reviewer also writes each record to the `factory-reviewer-goal-audit`
  Garage bucket. In the background it copies what the bucket lacks, at
  start and then every hour, and logs `goal audit copy: volume records=N
  ...; bucket records=N ...`. The copy retries every minute while the key
  is missing and never blocks startup or a goal check.
- `bucket` (the chart default,
  [HOME-1165](https://factory-plan.jomcgi.dev/factory/issue/HOME-1165)):
  the bucket alone, through a Garage claim. The reviewer has no volume and
  runs on any node. It prunes the bucket every hour. The chart renders no
  volume or cleanup CronJob.

The bucket name is fixed, because garage-init's expiry names it. Object
keys and retention are in `reviewer/review/audit_bucket.go`. The reviewer
prunes the bucket hourly by each object's first receipt time. garage-init
(`home-cluster/platform/garage/resources/garage_init.py`, `LIFECYCLE`) also
deletes objects at 14 days from first receipt every 10 minutes and sets a
lifecycle rule as a backstop, so retention holds after a chart rollback
removes the reviewer's prune. A missing bucket key fails goal checks as
unavailable and never stops the reviewer. The old volume, its hourly
cleanup CronJob and its NetworkPolicy carry `Prune=false`, so they stay on
the cluster after the switch. An operator deletes them after the last
mirror copy log shows equal counts:
`kubectl -n factory delete cronjob/factory-reviewer-goal-audit
networkpolicy/factory-reviewer-goal-audit pvc/factory-reviewer-goal-audit`.

Only the reviewer reads the bucket. A maintainer session reads the reasons
for a head through the connector's private reply on the HOME issue
([recipe](../../../docs/agents/reference.md#private-goal-reasons),
[HOME-1365](https://factory-plan.jomcgi.dev/factory/issue/HOME-1365),
[Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1365#comment-20264)).
That path already checks the requesting account, the current head and the
completed check. Web sign-in to itsaplan admits only `factory-operators`
and authentik admins, with a second factor. The storyboard publishes no issue
comments. The goal finding text names the recipe. The reply text also stays
in the connector's `outbox` table, which the `factory_sql` readers can read
([HOME-1366](https://factory-plan.jomcgi.dev/factory/issue/HOME-1366)).

| Option | Why not chosen |
| --- | --- |
| A read tool on factory-observe or factory-mcp | Factory agents call these services, so the tool needs a new caller identity and its own head checks. |
| A session key for the bucket | A second bucket credential with no head or check proof, and a raw record holds more than the reasons. |

The connector sends actionable findings to the coder for revision. When
only human approval is outstanding, it waits. The reviewer checks Joe's
approval against the current head and applies the authorship waiver as
specified in [REVIEW.md](../../../REVIEW.md#joe-decides).
[Human gate decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6878730211),
[gate scope](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6884458635),
[authorship decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6891640540),
[waiver scope](https://github.com/jomcgi-org/homelab/issues/8049)

A binding with `authorApproved` passes a new head with no model review when
the PR meets the authorship waiver: the author and every pusher are in
`humanApprovers`, the head is in the base repository, and no hold applies
(a `human` or `needs-human` label, a shared head, restart recovery, a skip
label). Any other PR gets the full review, and so does any read error. The
check is a pass titled "Review skipped: author approves", and no task runs.
Joe chose this on 2026-11-24 because his sessions review these PRs first, so
the reviewer spends tokens on other PRs. Semgrep evidence turns it off.

A binding with `reviewAuthors` reviews only PRs by those logins. Another
author's PR gets no check and no task, like a skip label, and cannot merge
because `factory review` is a required check. A binding with
`reviewAfterChecks` starts a new model review only once every required check
has passed on the head. A head that fails CI gets no review, and the connector
sends the failure to the coder. A head that has a verdict or a running review
is not held. Joe chose both on 2026-11-24 to spend review tokens only on the
named actors' green heads.

The saved review state keeps every blocking and model gate finding with
its full ID and severity, and shortens descriptive text first. A failed
history read blocks and retries on the next poll. State that overflowed
blocks the check until a replay of its task recovers the findings. Lost or
unreadable history (an expired task with a lossy record, a truncated
timeline, too many heads, an ambiguous, foreign or undecodable record)
keeps the check blocked and carries every known finding. No review or
approval clears it; open a new PR from commits no review has seen, such
as a rebase or squash onto main (#8009).

The reviewer records spec fidelity in observe mode
([HOME-1459](https://factory-plan.jomcgi.dev/factory/issue/HOME-1459)). A head
is in scope when it changes a TLA+ module, a TLC config, a `BUILD` file
beside a module, a `tla-manifest` file or a file that a
`tla-manifest.lock.json` anchors. The service compares the merge base with
the head (`reviewer/review/fidelity.go`) and reports each weakened model
check as a delta.

```mermaid
flowchart LR
  gather["gather: read merge base and head"] -->|bounded file reads| audit["FidelityAudit"]
  audit -->|kinds and paths| state["review state"]
  audit -->|kinds and paths| comment["PR comment, collapsed block"]
  audit -->|log line and counter| metric["factory_reviewer_observed_blocks_total"]
  gather -->|unchanged| verdict["human gate, findings, check conclusion"]
```

The delta kinds are `invariant_removed`, `property_removed`,
`invariant_changed`, `tlc_test_removed`, `tlc_test_changed`,
`expect_fail_dropped`, `config_removed`, `spec_removed`, `bounds_shrunk`,
`constraint_added` and `anchored_file_touched`. All but the last are a
shared contract with the deterministic tier of the Python tool that agents
run in sandboxes. That tool (`preflight/fidelity_audit.py`), the
`tla_spec_tests` macro and the lock file arrive with #9342, #9343 and #9351.
Until they land, the fixtures in `reviewer/review/fidelity_test.go` are the
contract, and a repository with no lock file anchors nothing.

The record changes no verdict
(`TestFidelityObservationLeavesTheVerdictUnchanged`). It is `unavailable`,
never clean, in these cases:

- a failed read, more than 80 file reads, more than 2 MiB read or more than
  20 locks;
- an input over a budget (`over_budget`).

Any PR author controls the parsed text, and the reviewer cannot recover from
an out-of-memory kill. So one allowance of 1,000,000 units covers a whole
audit. The audit charges each byte it parses and each byte or element it
keeps before it takes the memory. These caps apply too:

| Input | Cap |
| --- | --- |
| `.tla` module | 128 KiB |
| `.cfg` config, lock file | 64 KiB |
| `BUILD` file | 8 KiB, lines of 2 KiB, 64 bracket levels, 500 targets, 200 bytes of each attribute |
| Locks in one audit | 40, with 2,000 anchors in total |
| Deltas in one audit | 1,000 |

The audits of concurrent reviews run one at a time (`fidelityGate`), so one
audit's worst case is the service's. The `BUILD` parser's time is quadratic
in the length of an operator chain, so a file with a long line is never
parsed (`TestFidelityNeverParsesAHostileBuildShape`). Review of the audit
measured a peak RSS of 20 MiB for one audit and 50 MiB for eight concurrent
reviews. One audit can allocate about 40 MiB in total, for seven modules of
128 KiB; that is garbage, and the live heap stays under 2.3 MiB. The tests
assert the Go heap (`TestFidelityRetainedInputIsBounded`,
`TestFidelityLargestAcceptedInputsAreBounded`,
`TestFidelityBuildEvaluatorIsBounded`). The reviewer's memory limit is
256Mi. When the locks cannot be read and the head changes no model file, the
service cannot decide the scope: it logs the failure and keeps no record.

The record does not cover these, so enforcement must close them first:

| Gap | Why it is open |
| --- | --- |
| A head that passes as "Review skipped: author approves", exceeds the diff budget, or spends its attempts with no report | `outcome` does not run, so the head gets no record and the count of observed PRs misses it. |
| A changed `Next` or other operator that no invariant reaches | The audit compares only the operators that an invariant or property reaches. |
| An invariant operator in a module whose configs sit in another directory | The audit takes invariant names from the module's own directory. |
| A deleted lock, or anchors removed from a lock | A changed lock is in scope and gives no delta. |
| A `tla_spec_tests` list that the evaluator cannot read | The audit compares counts of `tlc_test(` and `expect = "fail"` only. |
| A symlinked model file | The Contents API follows the link. Enforcement must read the head tree's file modes. |

**Why.** A new gate starts in [observe mode](../../../docs/agents/evolution.md#learn-without-growing-the-instructions):
it records what it would block and blocks nothing until it saw 10 PRs. The
reviewer service runs no Python, so it has a Go port of the deterministic
tier. Enforcement is a later change to the verdict logic, which the human
gate holds, and it must fail closed on `unavailable`
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666)).

With `arbiter.enabled` in the reviewer config, the service also asks the
arbiter about a head that weakens an invariant
([HOME-1445](https://factory-plan.jomcgi.dev/factory/issue/HOME-1445),
[contract](review/arbiter.md)). The chart default is off, and the
deploy values turn it on (`reviewer.arbiter`).

```mermaid
flowchart TD
  posted["finish: check and comment posted"] -->|"own goroutine, one at a time"| proposal{"weakening deltas or changed rows?"}
  proposal -->|none| none["no session, no record"]
  proposal -->|"no delta, no protocol row"| left["record left_to_joe"]
  proposal -->|yes| own{"the arbiter's own proposal?"}
  own -->|yes| skip["record self_proposal"]
  own -->|no| session["one arbiter session for the head"]
  session -->|valid JSON answer| decided["record uphold or allow_weakening"]
  session -->|"another shape, or allow with no evidence"| invalid["record invalid"]
  session -->|"timeout, refused or failed send"| unavailable["unavailable, retry after 30 min"]
  session -->|newer head| cancel["cancel the task, delete the session, no record"]
  decided --> audit["private audit store: reply, reason, evidence_ref"]
  decided --> comment["PR comment on the next poll: decision and evidence_kind"]
```

- **After the verdict.** `review` starts the arbiter after `finish` posts
  the check and the comment. It runs in its own goroutine, one session at a
  time, and holds no review slot. No arbiter outcome is written to the check
  run or the review state: `mirror` adds the block to the PR comment alone,
  from this process or from the audit store.
- **Proposal.** The fidelity deltas except `anchored_file_touched`, and the
  `INVARIANTS.yaml` rows that the head removes or changes and that pass the
  row test. Each field is fixed text or text of the merge base: a fixed
  sentence for the kind, and the path, the declared name and the old text
  from the base. No text of the head and no PR title, description or comment
  is sent, so the prompt is the same bytes whenever it is built for a head.
- **Row test.** A row goes to the arbiter only when each of its `mechanism`
  paths is a directory that holds a TLA+ module, or a file in such a
  directory, at the merge base, `docs/THREAT-MODEL.md` at the merge base
  does not cite its ID, and none of its `mechanism` paths is under
  `humanGatePaths`. Every other changed row stays with Joe, and so does a
  row when the service cannot read the tree, the document or the rows. On
  2026-12-03 no row of the three large catalogues passes
  (`TestArbiterLeavesTheRealSecurityRowsToJoe`).
- **Who is asked about.** A branch of the bound repository by an author in
  `reviewAuthors`, `trustedCommenters` or `humanApprovers`. The service
  skips a PR whose author, head branch prefix or resolved issue creator is
  in the `arbiter.proposer*` lists, and the config needs one of those lists
  when `enabled` is true. A PR gets at most 3 sessions in one process.
- **Failures.** A refused send is `unavailable` at once. kagent's client
  reports a transport error and a 4xx or 5xx answer alike, so those get 3
  sends. An unavailable head is not asked about again for 30 minutes.
- **Sessions.** When the service gives up on a task (timeout, newer head,
  failed task lookup), it cancels the task and deletes its session. When
  kagent refuses that delete because the turn still runs, it deletes with
  force. At the first poll and every 10 minutes, a sweep deletes with force
  each of the service's Arbiter sessions older than twice the timeout plus
  15 minutes, except the session it waits on. The sweep retries a failed
  delete, and it also removes a session that a restart left (a restart that
  asks again finds the same task within one more timeout). kagent lists
  only the caller's sessions, so the sweep never sees the connector's.
- **Known limits.** The retry time, the session count and the unavailable
  outcome are in memory: a restart resets them, and the service forgets a PR
  that is no longer listed. After the 30 minutes, only a new review of the
  head asks again. A session for a PR that closes runs to its end. The
  fidelity deltas have no class test: any weakened model check is sent.
- **Record.** The audit store keeps one record for each head for 14 days.
  The PR comment shows the fixed `decision` and `evidence_kind` names. The
  arbiter's `reason` and `evidence_ref` are model text and stay private.
  `factory_reviewer_arbiter_decisions_total{binding, decision}` counts each
  record.

**Why.** [Gate decision 2](../../../docs/agents/invariant-agents.md#gate-decisions)
gives an arbiter the first say on a weakened reliability or protocol
invariant, and leaves a row to Joe when its class is not clear. Observe mode
shows what the arbiter would decide before it gets any authority: the check
is posted before the service asks it (`TestArbiterLeavesTheVerdictUnchanged`,
`TestArbiterDoesNotDelayTheCheckOrHoldAReviewSlot`), and the human gate
still holds every weakened row. The prompt holds merge-base text only:
"What the agent sees" in `REVIEW.md` admits that text and no head text
(`TestArbiterPromptHoldsNoHeadText`). The notice, the veto window
and the overturn threshold are proposals in the contract for Joe to set on
HOME-1445
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666)).

## Arbiter first on coder holds

A coder turn that ends with `Factory-blocked: CLASS` holds its work item.
Before this change, only Joe's edit of the issue released a hold. On
2026-12-05, 39 of 64 open PRs were held. With `connector.holdArbiter`
on, a hold whose round pushed nothing goes to the Arbiter before Joe
([contract](../connector/holdruling/contract.md),
[caller](../connector/dispatch/hold_arbiter.go)). The chart default is off. The
deploy values turn it on in enforce mode.

```mermaid
flowchart TD
  hold["coder hold, round pushed nothing"] --> joe0{"Joe released it?"}
  joe0 -->|yes| resume["resume round, as before"]
  joe0 -->|no| limits{"hard limit?"}
  limits -->|yes| esc["escalate: row and issue comment, hold waits for Joe"]
  limits -->|no| task["one Arbiter task for the hold"]
  task -->|"invalid, refused, 3 failed sends or 15 min"| esc
  task -->|escalate| esc
  task -->|narrow| narrow["row, comment, resume round with the instruction"]
  task -->|relax| relax["row, marked comment, resume round"]
  relax --> review["goal check: named criteria become low deferred findings"]
  review --> follow["merge, then one follow-up issue per moved criterion"]
```

- **Rulings.** `relax` moves named open goal criteria to a `follow_up` or an
  `activation` step. `narrow` gives the coder one scope instruction.
  `escalate` leaves the hold for Joe. Joe's edit or PR comment still
  releases any hold first.
- **Hard limits, in code.** These escalate with no session: a
  `ci-unreadable` hold, a `human` or `needs-human`
  issue label, a changed `REVIEW.md`, `.github/CODEOWNERS`, `AGENTS.md`,
  `INVARIANTS.yaml` or `docs/THREAT-MODEL.md`, a human gate, a blocking or
  review-cap-deferred security, exposure, boundary, invariant or Semgrep
  finding, a completed review with no readable state or an incomplete one,
  and a follow-up that an earlier ruling filed. A PR hold label already
  stops the hold poll. A review still running is no limit: the hold gets no
  row until the review completes. The connector checks the limits again
  before it records a relax or narrow.
- **Holds with no PR.** A coder can hold before it opens a PR. On
  2026-12-05, 22 of 52 rulings were such holds, and each went to Joe
  unread. The connector now keeps the coder's explanation in
  `work_item.blocked_reason` and quotes it to the Arbiter. With no PR there
  is no open criterion, so a relax fails the answer check and escalates.
  Only `narrow` (an instruction that settles the question inside the
  issue's goal) or `escalate` applies. A narrow carries no authority to the
  reviewer: the PR it leads to gets the full review.
- **Scope of a relax.** The connector reads the open set from the
  reviewer's persisted state of the held head (`factory-review:state`), never
  from the summary's prose: only blocking findings whose ID is exactly
  `KEY:goal:criterion-N`. A relax may name only those. It never moves the
  stated problem, a code finding or a security finding, and the contract
  forbids moving a criterion that restates the stated problem.
- **Issue text.** The row keeps the digest of the issue description read
  before the first send. The relax marker carries that digest. A changed
  description before the send or before the ruling escalates
  (`issue_changed`).
- **Once per hold.** One `hold_ruling` row per work item and hold time is
  the audit record: class, head, open criteria, issue digest, task, sends,
  decision, cause, moves and reason. Each ruling posts one issue comment.
  `factory_connector_hold_rulings_total{decision, cause}` counts them.
- **A few at a time.** At most `maxInFlight` (2) rulings run at once. A
  hold over the bound makes no row, so it keeps its one ruling for a later
  poll. When Joe or a pushed head releases a hold while its ruling runs,
  the row records `abandoned` and the connector cancels the task.
- **Sessions.** A decided or abandoned ruling deletes its session without
  force, which kagent refuses while a cancelled turn still runs. The
  connector's session sweep (every 10 minutes) deletes with force each of
  its Arbiter sessions that is older than `timeout` and that no pending
  ruling records. This also retries a failed delete and removes the session
  of an ambiguous send whose ruling timed out
  ([sweepArbiterSessions](../connector/dispatch/sessions.go)).
- **Fail closed.** An answer in another shape, a refused send, 3 ambiguous
  sends, a task that ends without an answer and no answer within
  `timeout` (15 min) each escalate.
- **How the reviewer trusts a relax.** With `holdRulings` (the chart sets it
  with `connector.holdArbiter`), the goal check reads the issue's comments.
  It trusts a comment only when its first line is the
  `factory-arbiter-ruling` marker for this issue, the `factory-coordinator`
  agent account posted it, nobody edited it, and its digest matches the
  current issue description. The connector breaks the marker in every other
  comment it posts. A head that touches a human-gate path, `INVARIANTS.yaml`
  or the threat model reads no ruling. A named criterion that the goal check
  finds `not_met` or `unclear` becomes a low deferred finding, so the merge
  files a follow-up issue for it. The goal check's answer cannot set this.

**Why.** Joe decided "Arbiter first" in session on 2026-12-05: most holds
that pushed nothing are goal-check findings the coder cannot meet, such as
a live rollout check or an out-of-scope criterion. The reviewer's finding
already asks for a move "in the issue text or a linked trusted decision",
and the coder cannot edit the issue. The Arbiter's relax is that decision,
scoped to the criteria it names. The hard limits keep the gate, security
and invariants with Joe (REVIEW.md "Joe decides"), and the policy files are
human-gate paths: `connector/holdruling/**`,
`connector/dispatch/hold_arbiter.go` and `reviewer/review/hold_ruling.go`.

The connector checks for holds before enqueue. Other authors can request
auto-merge on their own PRs. The reviewer checks the queued head again
when reporting on the merge group. If the head loses its passing verdict,
the reviewer fails the group on its next poll and the queue drops it.
A poll that cannot read the queued PR's review state, for example at the
GitHub rate limit, posts no group conclusion and the next poll tries again
(HOME-751). A group with no posted check waits; if no poll can read the
state, the queue's own check timeout drops the PR. A group that already
passed keeps its pass while reads fail, and the next readable poll fails it
if the head stopped passing.
The organization-admin bypass covers Joe's emergency access and the chart
version write-back.
