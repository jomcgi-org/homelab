# Planner runtime

An itsaplan `cron` run of `homelab-planner` starts one planner session. The
connector takes the analysis prompt, issue title and issue instructions from a
reviewed schedule on the base branch. Planner output enters the delegated issue
as quoted evidence. The factory triage job adds [allowlisted actions](triage.md)
that the connector checks and runs. The runtime is off until the connector
config has a `planner` block (HOME-40).

The `state-machines` schedule runs Thursdays at 03:00 UTC. It uses the
default four-run breaker with decay off. Only a filed issue reaching Done
for an accepted CI regression or model invariant clears the streak. The
regression tests stay in CI if the analyst stops.

```mermaid
flowchart TD
  C["itsaplan cron run<br/>prompt: factory-planner-schedule:NAME"] --> A{"admit_planner_run"}
  A -->|refused| R["Result: Not admitted<br/>no session"]
  A -->|admitted| S["fresh kagent session on the schedule's Agent<br/>one send, message ID recorded first"]
  S --> T["final message → planner_run"]
  T --> P["Parse, repro gate (reproGate),<br/>tracker dedupe, reserve_planner_proposal"]
  P --> F["one issue per tick<br/>from schedule title + evidence block"]
  F --> O["outcome sync: Done = reproducible<br/>Canceled or failed fix = rejected"]
  O --> B["cooldown and breaker"]
```

- **Claim.** The connector claims runs for the planner agent only when no
  planner run is active, one session at a time. The itsaplan prompt only names
  the schedule. The model never reads it. A run with an issue, an unknown
  schedule, a disabled schedule or one with no prompt is refused.
- **Agent.** A schedule with `agent: <name>` runs its session on that entry
  of the connector's `planner.agents` map (`kagentNamespace`,
  `kagentAgent`). A schedule with no `agent` runs on the planner Agent. The
  config is refused when a schedule names an agent that the map lacks. All
  schedules share the itsaplan agent, the one session slot and `runTimeout`.
- **Admission.** `admit_planner_run` runs before any model call. It refuses a
  run during a schedule's minimum interval, while another run is active, or
  while its low-yield score is four. A refused run gets a successful result
  that says it was not admitted. The claim, the admission and the run's
  itsaplan ID commit in one transaction. A redelivered claim finds its row and
  starts nothing (invariant HOME-40-1).
- **Inputs.** A schedule with `inputs` gets connector data after its
  reviewed prompt, in one quoted `<untrusted-evidence>` block. The inputs are
  `delivery-metrics` and `reliability-evidence`.
  The connector builds the input once per run from its own database, keeps
  it in `planner_run.input_snapshot` and sends the same data on a retry.
  `delivery-metrics` (`store/delivery_metrics.go`) compares `last_7d` with
  `prior_7d`. It holds merged PRs, start-to-merge hours, reviews per PR,
  first-pass rate, rebase and CI fix rounds, stops, reverts, and coder and
  reviewer tokens per merged item. Its `round_causes` give the class of each
  blocking finding on a later reviewed head, withdrawn, decision-cleared and
  goal-flip counts, and CI flakes with their targets (HOME-1519,
  [model](../reviewer/specs/README.md)). It also lists outliers and open
  work by issue key and PR number. The snapshot is at most 12 KiB, beside the 16 KiB
  prompt bound. A value with no data is null or listed in `unavailable`. The
  issue creation time is in itsaplan, so the window starts at the first coder
  claim. Review counts match the public storyboard. It also lists
  `fix_verdicts`: the fixes that the job filed and their verdicts
  ([fix verdicts](fix-verdicts.md)). Its `escapes` block holds escaped
  defects and the escape rate by merge week, and the candidates for the
  planner to judge ([escaped defects](escaped-defects.md)).
  Both windows share a limit of 2000 merged PRs, newest first. A window
  reports `truncated: true` if that limit omits any of its merges.
  `reliability-evidence` (`store/reliability_evidence.go`) holds the last 7
  days for the [Fable job](fable.md): alert names with a ticket, stopped work
  items and failed attempts, open work older than 24 hours, work items
  stalled now under their round caps (an idle round or refused sends for more
  than an hour, as in the triage `Delivery` list), and the open
  `invariant:` and `incomplete:` issues of the scheduled TLA+ check from the
  triage index. `conform` and `stpa_logic_hazards` read `unavailable`: no
  source exists. It is at most 12 KiB too. It holds issue keys, counts,
  times and fixed class names. A stop reason becomes a class. No
  description, comment or alert label reaches the agent. Two names from
  outside do: an alert name of at most 100 letters, digits and underscores,
  and the `<spec>:<Name>` of a check issue's title, at most 120 characters
  of path and identifier characters. A name outside its pattern becomes
  `unparseable`. Inputs and triage `actions` cannot be combined.
- **Repro gate.** A schedule with `reproGate: true` accepts a proposal only
  with a `verdict`. The connector sets the title prefix and the first
  instructions from the verdict, before the schedule's own:

  | `verdict` | Accepted when | Title prefix | Yield |
  | --- | --- | --- | --- |
  | `CONFIRMED_BUG` | `repro.test` is one Bazel test label and `repro.commit` is 40 hex characters | `Confirmed bug:` | yes |
  | `FALSE_POSITIVE_OR_INTENT` | it has no `repro` | `Model-assumption fix:` | no |
  | `MODEL_ONLY` | it has no `repro` | `Test seam:` | no |

  The connector rejects a proposal with a missing or unknown verdict and
  counts it in the run's `dropped` total. A confirmed bug's instructions are
  fixed text: the fix PR must contain the failing test. The test label and
  the commit are model text, so they stay in the quoted evidence block
  (`Repro`). The verdict is kept in `planner_proposal.verdict`. `reproGate` and
  `actions` cannot be combined.
  Delivery metrics report counts in `open.by_wait` and a `wait` reason on each listed open item. The first matching reason wins in this order: `stopped`, `human_gate`, `at_review_cap`, `at_rebase_bound`, `conflict`, `idle_round`, `ci_failing`, `review_failing`, `awaiting_review`, `awaiting_ci`, `in_queue`, `running`, `no_pr`. Counts include items outside the bounded lists.
- **Caps.** `reserve_planner_proposal` drops a proposal over the caps. A
  schedule without caps shares 4 a day, 6 a week and 2 delegated a day with
  the other schedules without caps. A schedule that sets `maxPerDay`,
  `maxPerWeek` and `maxDelegatedPerDay` counts only its own proposals against
  them. Each delegating schedule on the cluster sets its own caps, at most its
  daily runs times `perRun`: `delivery-metrics` sets 40, 280 and 40 for
  eight runs of five. A run returns at most `perRun` proposals, 1 to 5.
- **Priority.** A planner sets priority by impact tier: `urgent` for an
  exploitable security vulnerability or credential exposure, `high` for a
  factory process fix that makes all other work better, `medium` or `low`
  for the rest ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1184)).
- **Session.** The connector creates a fresh session with the message ID as its
  request ID, records the send intent, then sends once. A lost response is
  reconciled read-only by message ID, and a refusal kagent marks definite may
  retry the same message. A run past `runTimeout`, or one whose itsaplan run is
  gone, cancels its task and fails. The session is deleted after the result is
  reported.
- **Result.** Only the final message of a completed task is kept. The itsaplan
  result is fixed text with the run's token usage, never model text.
- **Dedupe.** Before reserving, the connector reads the HOME board once. An open
  issue that carries a proposal's `factory-planner-fp:` marker, or a reviewed
  `plannerTracked` fingerprint whose issue is open (for HOME-4 to HOME-11),
  counts the proposal as deduplicated. Postgres covers open and cooled-down
  proposals.
- **Outcomes.** The connector reads a few filed issues per tick. Done calls
  `mark_planner_reproducible` and closes the proposal. For a proposal with a
  verdict, only `CONFIRMED_BUG` makes that call: a Done issue of another
  verdict closes and leaves the low-yield score. A schedule that lands only
  proofs and model fixes therefore stops after four runs, until an operator
  resets its breaker. A Canceled, archived or
  deleted issue, or a delegated issue whose latest coder run failed, closes it
  as rejected. Either closing starts the fingerprint's cooldown, so a failed fix
  is not delegated again inside it.
- **Metrics.** `factory_connector_planner_*`: runs by outcome, proposals by
  outcome (created, delegated, joe, backlog, dropped, deduplicated) added once
  per finished run, last-run gauges, measured tokens, and
  `planner_breaker_open` per schedule. Tokens come from the broker's usage
  records for the session. kagent's usage metadata is the fallback, because the
  Codex harness puts none on the task (finding 12).

**Why.** Joe chose delegated fixes for the three pilots
([decision](https://github.com/jomcgi-org/homelab/issues/7935#issuecomment-6891325789),
HOME-45). A planner can copy an instruction from a CI log or a PR into its
proposal. In this design the template on `main` supplies every instruction, and the
connector quotes and sanitizes planner text so it cannot close its evidence
block. Copied text stays quoted evidence. The rule is [REVIEW.md](../REVIEW.md) "Planner
exception". A single planner slot keeps a runaway schedule from taking coding
capacity.

After four consecutive low-yield completions, admission stops until a useful
outcome clears the breaker or an operator resets it. At the eight daily runs
of `delivery-metrics`, that is about 12 hours with no issue that reached Done.
When FactoryPlannerBreakerOpen fires, inspect the schedule's recent runs.
To clear its score immediately, connect to the connector database as an
operator with schedule write access and run the following with the affected
schedule name. The function returns true when the schedule exists.

```sql
SELECT reset_planner_breaker('delivery-health');
```

Schedules default to the four-run stop. With per-schedule decay enabled,
only admissions in the trailing 24 hours count toward the stop. The stored
streak is retained, so disabling decay restores the original policy immediately.
Migration `HOME-1176_planner_decay_pilots` enabled decay for the three pilots
and reset the delivery-health breaker
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-993#comment-18623)).
Migration `HOME-1634_planner_breaker_recovery` did the same for `triage`
and `delivery-metrics`, whose breakers stayed open for over 30 hours
until 2026-12-04, and reset both breakers once. This upgrade requires the decay column and
an existing schedule row. On a fresh database, migrations run before the
first schedule sync. The reviewed schedule can set `initialDecay: true` to enable
decay on that first insert. Delivery-metrics currently omits the setting,
so its first insert uses false. Resync and connector rollback preserve stored decay settings.
FactoryPlannerBreakerOpen fires only for a breaker open for 24 hours. The
rule reads the gauge over 20 minutes, so a connector rollout does not
restart the wait.
To restore the four-run stop for a schedule, run the following as an operator
with schedule write access and verify the returned row.

```sql
UPDATE planner_schedule SET decay_enabled = false
WHERE name = 'delivery-health'
RETURNING name, decay_enabled;
```
