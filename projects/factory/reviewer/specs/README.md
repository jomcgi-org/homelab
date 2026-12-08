# Review round specs

`review_rounds.tla` models why a factory PR needs another review or CI
round (HOME-1519). The reviewer gives each blocking finding on a later head
one class ([`rounds.go`](../review/rounds.go)). The connector keeps that
record and each head's CI result with its git tree
([`delivery.go`](../../connector/store/delivery.go)). The delivery-metrics
snapshot reads both
([`delivery_metrics_rounds.go`](../../connector/store/delivery_metrics_rounds.go)).
The record is observe only: no verdict, finding or severity reads it.

**A clean model check proves the model, not the Go code.**
`TestRoundClassReplaysTheModel` in [`rounds_test.go`](../review/rounds_test.go)
replays the classifier cases, including the counterexample of each broken
classifier. `TestDeliveryMetricsRoundCauses` replays the snapshot rules
against PostgreSQL. A change to the rules updates the model and both tests
in the same PR.

## What is modelled

One PR. The coder pushes up to three heads. The reviewer reviews the newest
head, up to twice (a restart or reattach). CI fails or passes on the newest
head. The PR merges, the connector takes the snapshot, and the planner reads
it.

```mermaid
flowchart TD
    F[blocking finding on a later head] --> H{history complete?}
    H -->|no| U[unknown]
    H -->|yes| P{blocked the previous head?}
    P -->|yes| PE[persistent]
    P -->|no| R{cleared on an earlier head?}
    R -->|yes| RO[reopened]
    R -->|no| B{rebase or merge since the previous head?}
    B -->|yes| RB[rebase]
    B -->|no| S{interdiff readable?}
    S -->|no| U
    S -->|yes| N{anchor changed since the previous head? R1}
    N -->|yes| NE[new]
    N -->|no| L{anchor and base unchanged since H1?}
    L -->|yes| LA[late]
    L -->|no| MI[missed]
```

- An identity in `Ids` is one finding ID and its anchor. `heads[k].changed`
  is the ground truth: the anchors that push `k` changed.
- H1 is the first reviewed head. A first review records no class.
- `missed` covers the case between `new` and `late`: the anchor did not
  change since the previous reviewed head, but it changed after H1, or a
  rebase came after H1. An intermediate head's review missed it.
- The Go classifier also gives `unknown` when the cleared record lost
  entries or the diff since H1 is unreadable. The model leaves these out:
  each is `unknown`, which enters no rate.
- A CI failure is a flake when a pass follows on the identical tree. It is
  a real failure when its child head, which did not rebase, has another
  tree. Every other failure is unknown, as after a rebase.

## Invariants

| Invariant | Plain English | Broken config |
| --- | --- | --- |
| `OneClass` | Each blocking finding on a later reviewed head has a record with exactly one class. | `no_missed` |
| `LateSound` | `late` means that the anchor did not change since H1 and no rebase came after H1. | `late_since_previous`, `late_on_rebase` |
| `NoDoubleCount` | A re-review of one head never adds a second record of a finding. | `rereview_append` |
| `UnknownOutsideRates` | No counted record is unknown, and no head with an unknown record is in the denominator. | `unknown_in_rate` |
| `FlakeSameTree` | A flake needs a pass on the identical tree after the failure. | `flake_any_tree` |
| `TypeOK` | Variables stay in their domains. | |

`NoLateRecorded` and `NoFlakeMeasured` are the non-vacuity witnesses. TLC
must reach a `late` class and a flake under the correct protocol.

| Config | `Bug` | Expect |
| --- | --- | --- |
| `review_rounds.cfg` | `none` | pass, 1,224,592 distinct states |
| `review_rounds_witness_late.cfg` | `none` | fail `NoLateRecorded` |
| `review_rounds_witness_flake.cfg` | `none` | fail `NoFlakeMeasured` |
| `review_rounds_bug_no_missed.cfg` | `no_missed` | fail `OneClass` |
| `review_rounds_bug_late_since_previous.cfg` | `late_since_previous` | fail `LateSound` |
| `review_rounds_bug_late_on_rebase.cfg` | `late_on_rebase` | fail `LateSound` |
| `review_rounds_bug_rereview_append.cfg` | `rereview_append` | fail `NoDoubleCount` |
| `review_rounds_bug_unknown_in_rate.cfg` | `unknown_in_rate` | fail `UnknownOutsideRates` |
| `review_rounds_bug_flake_any_tree.cfg` | `flake_any_tree` | fail `FlakeSameTree` |

## Assumptions

| ID | Assumption | Code |
| --- | --- | --- |
| R1 | A finding's anchor is its path and line. A goal finding points at the whole diff and the issue. A finding with no path points at the whole diff. The anchor also changed when the finding's cause names a path changed since the previous head and the agent did not mark it earlier: the test `Scope.Lower` uses. A finding marked earlier keeps its anchor unchanged, so it goes to `late` or `missed`. | `anchorTouched`, `Scope.explains` |
| R2 | A compare that GitHub reports as diverged, or that holds a commit with two parents, is a rebase or a merge of the base branch. | `roundScope` |
| C1 | One poll sees one state of the required checks on a head. The connector sees every failure that starts a CI round, because the round starts from that poll. | `requiredFailed` |
| C2 | A head whose only parent is an earlier head did not rebase. A rebase or a merge commit has no such parent. | `Engine.recordCI` |

The model does not cover the reviewer's verdict: the record is written
after the verdict, from the assessment, and `TestRoundRecordChangesNoVerdict`
shows that writing it changes nothing.

## Review start order

`review_start.tla` models the order in which the reviewer starts waiting
heads (HOME-1728). `Engine.prioritize` orders by issue priority, then by the
longest wait (FACT-406). A head that has waited `StarveAfter` (45 minutes)
goes first, oldest wait first (HOME-1728-1). The model has one slot, and a
finished high-priority head returns as a new head.

| Config | Result |
| --- | --- |
| `review_start.cfg` | Passes `StarvedBounded`: no starts pass a starved head more times than there are other heads. |
| `review_start_witness.cfg` | Fails `NoPromotion`: TLC reaches a low head started ahead of a high one. |
| `review_start_bug_no_aging.cfg` | Fails `StarvedBounded`: with priority order only, a starved low head is passed for ever. |

The Go tests `TestStarvedHeadStartsBeforePriority` and
`TestStarvedHeadsStartOldestFirst` check the same order in `prioritize`.

## Goal-check role verdict extraction and retry

[`goal_verdict/goal_verdict.tla`](goal_verdict/goal_verdict.tla) models reply
artifact selection (`ReplyText`), role verdict parsing (`roleVerdicts`,
`Engine.goalCall`), and bounded retry holds (`Engine.retryGoal`,
`goalFindings`). See [`goal_verdict/README.md`](goal_verdict/README.md).
