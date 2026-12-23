# Fix verdicts ([HOME-1522](https://factory-plan.jomcgi.dev/factory/issue/HOME-1522))

The pass `delivery-metrics` proposes fixes that should move a delivery metric.
The pass `fix-verdicts` records whether each fix moved its metric
([`fix_verdicts.go`](../v2/worker/schedules/fix_verdicts.go)). The rules
follow the [evolution contract](../../../docs/agents/evolution.md#improvements-earn-their-place):
a 72-hour window from the verified rollout, and one final verdict.

**The pass has no effect yet.** The worker gives it an empty store, and empty
clients of Argo CD, GitHub and the tracker
([HOME-2508](https://factory-plan.jomcgi.dev/factory/issue/HOME-2508)). Nothing
files the proposals of `delivery-metrics`
([HOME-2509](https://factory-plan.jomcgi.dev/factory/issue/HOME-2509)). Factory
v1 ran this protocol until its pause on 2026-12-13.

```mermaid
stateDiagram-v2
  [*] --> filed: proposal filed, baseline captured
  filed --> merged: fix PR merged
  filed --> dropped: issue canceled, Done without a merge, or 14 days unmerged
  merged --> dropped: reverted before rollout
  merged --> observing: Argo CD deployment holds the merge
  observing --> observing: too few merged PRs, window + 24 h (up to 168 h)
  observing --> decided: window ended and settled
  decided --> [*]: comment on the HOME issue, once
```

- **Filing.** Each proposal names a `metric` (one of `FixMetrics`) and a
  one-line `cause`. The stored row holds the fingerprint, the metric, the
  cause and the baseline: the metric over the 72 hours before filing. At
  decision time the pass measures both windows again with the current
  definition, and saves the values that it used.
- **Refiling.** `ValidateFixProposal` refuses a fingerprint whose fix is
  filed, merged, observing or accepted. It refuses a rejected fingerprint when
  the cause is the same after case and spaces are normalized.
- **Rollout.** The merge never starts the window. The window starts at the
  oldest deployment of the newest run of deployments that hold the merge, while
  the Application `software-factory` is Synced and Healthy. A deployment holds
  the merge when the chart write-back receipt at its values revision
  (`Chart-Source-Commit`) names a source commit that contains the merge. Argo CD
  keeps 10 deployments, so a late check can start the window later than the real
  rollout, never earlier.
- **Settling.** After the window end, the pass waits one hour. It also waits
  until the revert scan of the fix PR passed the window end, and until no other
  fix to the same metric that merged before the end waits for its rollout.
- **Verdict.** `ClassifyFix` applies the rules in order:

  | Fact | Verdict | Reason |
  | --- | --- | --- |
  | The fix PR was reverted in the window | rejected | `reverted` |
  | Another fix to the metric rolled out between this baseline and the window end | inconclusive | `superseded` |
  | Fewer than 10 merged PRs, and the window is below 168 h | the window grows by 24 h | |
  | Fewer than 10 merged PRs at 168 h | inconclusive | `low_sample` |
  | No baseline or after value, or a baseline under 10 PRs | inconclusive | `no_data` |
  | The metric moved 10% or more as predicted | accepted | `moved` |
  | The metric moved 10% or more the wrong way | rejected | `regressed` |
  | Otherwise | rejected | `no_effect` |

- **Once.** One conditional update writes the verdict. The trigger
  `fix_verdict_final` of the table refuses a later change or delete. The comment
  is a function of the stored row, and its idempotency key names the issue.

The invariants HOME-1522-1 to HOME-1522-4 state these rules. A TLA+ model
checked them for v1 ([last
version](https://github.com/jomcgi-org/homelab/tree/74d656b7baea8ab9e818bff9a850807247580d67/projects/factory/connector/specs/fix_verdict)),
and the v2 code has no model yet (HOME-2508).

## Read the verdicts of v1

Run this query on the database `factory_connector`:

```sql
SELECT issue_key, metric, state, baseline, after_value, verdict, reason,
       rolled_out_at, window_end
FROM fix_verdict ORDER BY filed_at DESC;
```
