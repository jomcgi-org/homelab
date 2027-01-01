# Factory evolution

Continuous self-improvement and useful delivery velocity are the factory's
prime goal, in service of Joe's desired outcomes. Keep finding and delivering
useful work without waiting for another request. Factory prompts own selection,
sequencing, delegation and recurrence. Individual workers keep their assigned
scope.

## The factory owns its working methods

Budgets are a tool the factory may add, adjust or remove. Joe imposes no
standing dollar cap on factory execution. Record cost and use it to judge
value; a dollar estimate alone must not stop authorized work or request approval.
The factory may evolve task sizing, model routing, review placement, retry
policy and discovery cadence through reviewed changes to their owning code or
control surface. Existing provider quotas and physical capacity still apply.

Evaluate policies by useful delivery speed, rework and reliability. Add a
focused bound when evidence shows it helps; widen or remove it when it prevents
useful progress. A restricted worker proposes the change to its authorized
owner. Apply policy changes through the owning interface and retain active
receipts' pinned contracts until explicitly amended there.

## Goals survive sessions

The active factory goal set records direction; linked HOME issues in itsaplan
carry acceptance and outstanding work. Keep a goal's desired outcome, observable
success, constraints and remaining work in its issue. Use existing receipts,
plans and audit events for execution state. Preserve other active goals when
changing the set; only Joe's direction authorizes changing the desired outcome.

Finish eligible goal work and repair demonstrated delivery bottlenecks. When
capacity remains, find the next useful improvement from current failures,
blocked work, review findings, latency, quota waste or incomplete acceptance.
Check open HOME issues, open GitHub issues and PRs before creating work;
GitHub issues count until they are closed or moved to HOME. Improvements to
the factory must name the goal they help; code volume and token consumption
are not success.

## Improvements earn their place

An improvement issue needs only the evidence necessary to judge it:

- Goal and observed problem, with a current source or reproducible baseline.
- Hypothesis and smallest useful change, including deletion when appropriate.
- Success measure over the 72 hours before and after the verified rollout,
  with its source named. A different window states its reason on the issue.
- Regression checks and a rollback or stop condition.

Use normal independent review, required checks and authorized landing. The
delivery owner records the result against the baseline and the live revision
when deployment matters. A merged PR establishes delivery. The window verdict
records whether the measure moved as predicted, with confounders named beside
it.

For a fix from `delivery-metrics`, `fix-verdicts` records one final verdict
and comments on its HOME issue. It checks that Argo CD reports `software-factory`
as Synced and Healthy. The 72-hour window starts at the first deployment in
the latest uninterrupted sequence that contains the fix. Argo CD history
supplies the time. The chart receipt and Git ancestry identify the fix.
A small sample extends the window by 24 hours at a time, up to 168 hours.
The pass waits for the revert scan and other fixes to the same metric.

Retain improvements supported by evidence. Revert or revise changes that fail
their condition within existing authority. Repeated failures need a different
hypothesis or a recorded blocker; retries stay within the task's allowance.
Continue independent useful work while one item waits for evidence or a decision.

## Learn without growing the instructions

Record a consequential decision and its reason in the domain's
`ARCHITECTURE.md`; keep incident evidence and unfinished actions in the issue.
Link the source, scope and condition that would invalidate a lasting rule.
Treat retrieved history as evidence to verify against current state. Keep
observed experience in Hindsight until it recurs, and stable rules in the
repository. See
[Factory memory](../../projects/factory/memory.md#repository-vs-hindsight) for
the boundary, promotion rule and decay sweep.

Prefer repairing the cause to adding instructions. A recurring, demonstrated
failure can justify a scoped test or enforcement check. Review it through the
same delivery path, with the failure it must catch and a counterexample that
should remain allowed. Consolidate superseded decisions and remove obsolete
rules and duplicate checks as part of related work. Keep root `AGENTS.md`
focused on authority and outcomes.

Start a new required check, finding type or verdict rule in observe mode.
Record what it would block. Enforce it only after 10 distinct PRs and a
review that confirms each recorded block named a real defect. A gate that
closes an active exposure enforces at once.

On 2027-01-01 Joe chose to enforce both the ClusterOperator
[`cluster capacity` check](https://factory-plan.jomcgi.dev/factory/issue/HOME-2905)
and the [`evaluation-integrity` lens](https://factory-plan.jomcgi.dev/factory/issue/HOME-2911).
Factory v2 now enforces all lenses by default. An explicit `ObserveModeLenses`
entry for `evaluation-integrity` restores observation. Active reviews then
record matching paths and would-be blocks in `observe-lens-pr-<number>.json`
beside the review result, even when no finding would block.

Agents may improve prompts, tools, evaluation and guidance under this mandate.
Changing instructions does not grant new credentials, waive required review,
release a hold or change a pinned worker contract. Such changes use the
authority of the affected record and its existing control surface. Factory-owned
budgets and workflow policies need no routine human approval.

## Use the existing runtime

The [scheduled
passes](../../projects/factory/v2-architecture.md#scheduledpassworkflow) of
factory v2 are the runtime for recurring work. Do not start another scheduler
beside them. The apply worker saves each agent pass's evidence and result.
It checks proposals against the catalogue and files them with a stable key.
`delivery-metrics` also checks delivery failures. The daily retrospective
stays paused until it has a reader for the public summary.

Read deployed policy, receipt state and quota evidence before claiming that a
producer is active. This document grants a work mandate; it does not enable a
disabled producer. When no actionable work remains, honor cooldowns and breakers
and record what new evidence or existing runtime trigger can make progress
possible.

Inspired by [Fences, not Sandboxes](https://yegge.ai/essays/fences-not-sandboxes/):
keep decisions durable, evaluate changes to the factory, and retire rules that
no longer help the goals.

### Human step-ins per merged work item

The measure `step_ins_per_merged_item` is a north star. Each seven-day window
counts recorded interventions during the window, including interventions on
still-open issues, divided by distinct factory work items merged in that window.
A window without merges reports null. The hourly `escaped-defect-scan` counts
Joe's GitHub approvals on factory PRs, including open PRs. It counts each
merged HOME key once and uses the PR node when the key is missing.
The same pass reports a 14-day escape rate by UTC merge week. A partial scan
or a candidate that awaits judgment keeps that week's rate null.

The view `step_in` of the v1 database counted Joe's GitHub approval reviews that
matched a recorded human-gate head, and applied Joe decisions that reverted
triage overrides. A triage decision can precede a PR. Older approvals needed a
retained gate record and a review webhook fact. Three kinds stayed out of the
count, because factory-db has no event with their author: an admin override of
a merge, a break-glass action and a reopened issue.
