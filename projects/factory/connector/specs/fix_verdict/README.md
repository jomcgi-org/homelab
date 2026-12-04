# Fix verdict model

A TLA+ model of the verdict that the connector writes for each
delivery-metrics fix
([HOME-1522](https://factory-plan.jomcgi.dev/factory/issue/HOME-1522),
[fix-verdicts.md](../../fix-verdicts.md)). TLC checks it in CI. A clean
model check proves the model, not the Go code: the assumptions below link
the two.

## What is modelled

```
          File                Merge             Verify                Write
 idle ──────────▶ filed ─────────────▶ merged ─────────▶ observing ─────────▶ decided
                    │                    │               │     ▲
               Stop │  RevertBeforeRollout│          Extend│     │ (window + 1)
                    ▼                    ▼               └─────┘
                         dropped (no verdict)
```

- **Filing.** Fixes in `Shared` have one fingerprint. `File` refuses a
  fingerprint with a pending fix, and a cause that a rejected fix of the
  fingerprint already had.
- **Rollout.** `Deploy` is Argo CD. `Verify` starts the window at the
  deployment, `W` ticks long.
- **Window.** `Traffic` counts merged PRs in the window up to `MinSample`.
  With too few, `Extend` adds a tick, up to `MaxW`.
- **Settling.** A revert lands with its real time up to `Lag` ticks after
  it happened, as the revert scan records it. A poll waits `Lag` ticks after
  the window end, and for every other fix that merged before the end to
  have its rollout verified.
- **Polls.** `Compute` reads the facts and classifies; `Write` is the
  conditional update. Two pollers and `Restart` model a duplicate poll and
  a lost poll. A poll reads the metric as `moved` or `flat`; two polls can
  read it differently.

## Invariants

| Invariant | Plain English | Broken protocol that fails it |
| --- | --- | --- |
| `NoEarlyVerdict` | No verdict before the window ends and settles. | `early_verdict` |
| `VerdictNeedsRollout` | No verdict without a deployment of the fix. | `skip_rollout` |
| `WindowFromRollout` | The window starts at the deployment, never at the merge. | `merge_start` |
| `VerdictFinal` | A written verdict never changes. | `reopen` |
| `OneVerdictWrite` | Two polls or a restart never write two verdicts. | `blind_write` |
| `NoRefileWhilePending` | A fingerprint with a pending fix is not filed again. | `no_pending_check` |
| `RejectedNeedsNewCause` | A rejected fingerprint is filed again only with a new cause. | `no_cause_check` |
| `RevertedIsRejected` | A revert in the window rejects the fix. | `ignore_revert` |
| `SupersededIsInconclusive` | Another fix to the metric that rolls out between the baseline and the window end makes the verdict inconclusive. | `ignore_supersede`, `unsettled_peer` |
| `LowSampleInconclusive` | Too few merged PRs at the longest window gives inconclusive. | `no_sample_check` |

`NoAcceptedVerdict` is the witness: TLC must reach an accepted fix.

## Configs

All configs use `W = 2`, `MaxW = 3`, `Lag = 1` and `MinSample = 1`.

| Config | Shape | Result |
| --- | --- | --- |
| `fix_verdict.cfg` | 2 fixes, 1 fingerprint, 2 causes, 1 poller, 6 ticks | pass, 122,167 distinct states |
| `fix_verdict_confound.cfg` | 2 fixes, 2 fingerprints, 1 poller, 5 ticks | pass, 331,814 distinct states |
| `fix_verdict_polls.cfg` | 1 fix, 2 pollers, 7 ticks | pass, 7,042 distinct states |
| `fix_verdict_witness.cfg` | as `fix_verdict.cfg` | `NoAcceptedVerdict` violated in 12 steps |
| `fix_verdict_bug_early_verdict.cfg` | polls | `NoEarlyVerdict` violated in 9 steps |
| `fix_verdict_bug_skip_rollout.cfg` | polls | `VerdictNeedsRollout` violated in 11 steps |
| `fix_verdict_bug_merge_start.cfg` | polls | `WindowFromRollout` violated in 6 steps |
| `fix_verdict_bug_reopen.cfg` | polls | `VerdictFinal` violated in 15 steps |
| `fix_verdict_bug_blind_write.cfg` | polls | `OneVerdictWrite` violated in 14 steps |
| `fix_verdict_bug_no_pending_check.cfg` | refile | `NoRefileWhilePending` violated in 3 steps |
| `fix_verdict_bug_no_cause_check.cfg` | refile | `RejectedNeedsNewCause` violated in 13 steps |
| `fix_verdict_bug_ignore_revert.cfg` | polls | `RevertedIsRejected` violated in 12 steps |
| `fix_verdict_bug_ignore_supersede.cfg` | confound | `SupersededIsInconclusive` violated in 17 steps |
| `fix_verdict_bug_unsettled_peer.cfg` | confound | `SupersededIsInconclusive` violated in 16 steps |
| `fix_verdict_bug_no_sample_check.cfg` | polls | `LowSampleInconclusive` violated in 14 steps |

Each config ends in under 5 seconds on four cores.

## Assumptions

The model is correct only if these hold.
[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its
Go symbol, and `fix_verdict_lint_test` checks that the symbols exist.

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | Argo CD's `status.history` lists completed syncs, oldest first, and keeps 10. The first deployment the connector sees can be later than the real one, never earlier, so the window can only start late. | `firstFixDeployment` |
| A2 | Main is linear. A chart's write-back receipt names the commit CI built it from, and the values revision holds the write-back. So a chart source that holds the merge proves that both the chart and the values hold it. | `deploymentHolds` |
| A3 | The revert scan records each revert with its time within `Settle` (one hour) of the scan reaching it. A revert more than 168 hours after the merge is not seen. | `Engine.readFixFacts` |
| A4 | The baseline and the after value use the same delivery-metrics query. The model does not compute the metric; a poll reads it as moved or flat. | `Store.MeasureFix` |
| A5 | Each step commits one conditional update in a writer transaction. A poll that read stale facts writes nothing. | `Engine.stepFixVerdicts` |

## Code anchors

[`tla-manifest.lock.json`](tla-manifest.lock.json) holds the hashes of the
symbols that [`tla-manifest.toml`](tla-manifest.toml) anchors, and
`fix_verdict_drift_test` prints each anchor that changed
([procedure](../README.md#code-anchors)).

## Not modelled

- The metric values and the classification thresholds. Unit tests in
  `planner/fixverdict_test.go` cover them.
- GitHub and Argo CD read errors: a step that fails changes nothing and
  runs again on a later poll.
- The verdict comment on the HOME issue. It is posted once, after the
  verdict, from the stored row.

## Run

```
ci test -- //projects/factory/connector/specs/fix_verdict/...
```
