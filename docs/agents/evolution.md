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

A verdict is final once its window ends and its attempts settle: accepted,
regressed or inconclusive. Record an inconclusive window once; nobody extends
or restarts it by hand. For a `delivery-metrics` fix, the connector records
the verdict ([fix verdicts](../../projects/factory/connector/fix-verdicts.md)).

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

Start a new gate in observe mode: it records what it would block and blocks
nothing. A gate is a required check, a reviewer finding type or a change to
the reviewer's verdict logic. It enforces after it saw 10 PRs and each block
it recorded named a real defect. A gate that closes an active exposure
enforces at once. HOME-172 adds observe mode to the reviewer.

Agents may improve prompts, tools, evaluation and guidance under this mandate.
Changing instructions does not grant new credentials, waive required review,
release a hold or change a pinned worker contract. Such changes use the
authority of the affected record and its existing control surface. Factory-owned
budgets and workflow policies need no routine human approval.

## Use the existing runtime

`factory_improvement_scout` collects and independently reviews goal-linked
findings. `factory_improvements` submits them through the existing problem-issue
writer; ordinary refinement and intake own subsequent delivery. The scout is
bounded to one receipt per policy generation. Do not re-arm generations or
spawn another scheduler to manufacture recurrence.

Queue-driven inventory and replenishment belong to #7376. Read deployed policy,
receipt state and quota evidence before claiming that either producer is active.
This document grants a work mandate; it does not enable a disabled producer.
When no actionable work remains, honor cooldowns and breakers and record what
new evidence or existing runtime trigger can make progress possible.

Inspired by [Fences, not Sandboxes](https://yegge.ai/essays/fences-not-sandboxes/):
keep decisions durable, evaluate changes to the factory, and retire rules that
no longer help the goals.

### Human step-ins per merged work item

The delivery-metrics planner reports `step_ins_per_merged_item` as a north-star
measure. Each seven-day window counts recorded interventions during the window,
including interventions on still-open issues, divided by distinct connector
work items merged in that window. A window without merges reports null.

The connector's private `step_in` view counts Joe's GitHub approval reviews
matching a recorded human-gate head and applied Joe decisions that reverted
triage overrides. A triage decision can precede a PR. The connector retains held
heads across revisions. Older approvals need a retained gate record and a
review webhook fact. Session merge records omit
who used an admin override. Break-glass actions and tracker reopens lack an
attributed event history in factory-db. These three kinds are coverage gaps.
