# Planner runtime

An itsaplan `cron` run of `homelab-planner` starts one planner session. The
connector takes the analysis prompt, issue title and issue instructions from a
reviewed schedule on the base branch. Planner output enters the delegated issue
as quoted evidence. The factory triage job adds [allowlisted actions](triage.md)
that the connector checks and runs. The runtime is off until the connector
config has a `planner` block (HOME-40).

```mermaid
flowchart TD
  C["itsaplan cron run<br/>prompt: factory-planner-schedule:NAME"] --> A{"admit_planner_run"}
  A -->|refused| R["Result: Not admitted<br/>no session"]
  A -->|admitted| S["fresh kagent session<br/>one send, message ID recorded first"]
  S --> T["final message → planner_run"]
  T --> P["Parse, tracker dedupe,<br/>reserve_planner_proposal"]
  P --> F["one issue per tick<br/>from schedule title + evidence block"]
  F --> O["outcome sync: Done = reproducible<br/>Canceled or failed fix = rejected"]
  O --> B["cooldown and breaker"]
```

- **Claim.** The connector claims runs for the planner agent only when no
  planner run is active, one session at a time. The itsaplan prompt only names
  the schedule. The model never reads it. A run with an issue, an unknown
  schedule, a disabled schedule or one with no prompt is refused.
- **Admission.** `admit_planner_run` runs before any model call. It refuses a
  run during a schedule's minimum interval, while another run is active, or
  while its low-yield score is four. A refused run gets a successful result
  that says it was not admitted. The claim, the admission and the run's
  itsaplan ID commit in one transaction. A redelivered claim finds its row and
  starts nothing (invariant HOME-40-1).
- **Inputs.** A schedule with `inputs: [delivery-metrics]` gets connector
  data after its reviewed prompt, in one quoted `<untrusted-evidence>` block.
  The connector builds the input once per run from its own database, keeps
  it in `planner_run.input_snapshot` and sends the same data on a retry.
  `delivery-metrics` (`store/delivery_metrics.go`) compares `last_7d` with
  `prior_7d`. It holds merged PRs, start-to-merge hours, reviews per PR,
  first-pass rate, rebase and CI fix rounds, stops, reverts, and coder and
  reviewer tokens per merged item. It also lists outliers and open work by
  issue key and PR number. The snapshot is at most 12 KiB, beside the 16 KiB
  prompt bound. A value with no data is null or listed in `unavailable`. The
  issue creation time is in itsaplan, so the window starts at the first coder
  claim. Review counts match the public storyboard. Inputs and triage
  `actions` cannot be combined.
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
  `mark_planner_reproducible` and closes the proposal. A Canceled, archived or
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

For schedules with decay disabled, four consecutive low-yield completions stop
admission until a useful outcome clears the breaker or an operator resets it.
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
Migration `HOME-1183_delivery_metrics_decay` enables rolling decay for
`delivery-metrics`. After migrations on a fresh install, the first schedule sync
enables decay when it creates the row. Later syncs preserve operator changes.
Reverting the connector leaves the migrated flag and stored streak in place.
Each metrics window reports `truncated` when the shared 2000-merge limit omits
merges from that window. The newest merges take priority.
FactoryPlannerBreakerOpen fires only for a breaker open for 24 hours.
To restore the four-run stop for a schedule, run the following as an operator
with schedule write access and verify the returned row.

```sql
UPDATE planner_schedule SET decay_enabled = false
WHERE name = 'delivery-metrics'
RETURNING name, decay_enabled;
```
