# Escaped-defect specs

`escaped_defects.tla` models the escaped-defect scan, the delivery-metrics
snapshot and the replay cases ([contract](../../escaped-defects.md),
HOME-1520). Joe asked for the nuance of the rules in TLA+
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1520#comment-23098)).

**A clean model check proves the model, not the Go code.**
`TestEscapedDefectScan` in [`escapes_test.go`](../../dispatch/escapes_test.go)
runs a failed read, a rescan after a restart and the final scan against the
real scan code and a real PostgreSQL. `TestEscapedDefectScanPages` reads a
merge in pages with a page end inside a tie of committer times. `TestDeliveryMetricsEscapes` in
[`escapes_test.go`](../../store/escapes_test.go) checks the null rate of an
open week.

## What is modelled

Two original PRs merge on day 0 of one merge week. Each fix on `main` has an
original, a behaviour key, a committer day and a kind. A fix reaches `main`
up to `Lag` days after its committer day.

The scan reads a window in pages. `Begin` picks the page end: any day after
the cursor, up to the bound. The code ends a page at its 20th fix. `Advance`
moves the cursor to the page end, and clears the bound only when the page
reached it. A set bound makes the next page due at once.

```mermaid
stateDiagram-v2
    [*] --> idle
    idle --> begun: Begin (persist the bound, pick the page end)
    begun --> recorded: Record (upsert the page's rows)
    recorded --> idle: Advance (cursor to the page end)
    begun --> idle: Crash
    recorded --> idle: Crash
```

- `Report` builds the snapshot: a rate only for a complete week, and at
  most `ListCap` defects the planner can judge. The run marks them shown.
  The code lists 10; the model lists 1 of its 2 defects, so a defect can
  wait behind the list. A defect with a case is still listed.
- `Propose` is the planner's filed proposal for a listed defect. `Lapse` is
  the end of the 24-hour judgment window. The window starts when a snapshot
  shows the defect.
- `Seed` is a case that the 2026-12-04 backfill added before any
  proposal. The planner still lists the defect and files its proposal,
  which confirms it; the coder then adds nothing.
- `AddCase` is a coder's replay case for a confirmed defect. The coder works
  only from a filed proposal (A5). `check_cases` refuses a second case for
  one key; it cannot see the proposals.

## Invariants

| Invariant | Plain English |
| --- | --- |
| `OneRowPerDefect` | A defect has one row, however often a restart replays its scan. |
| `CompleteMatchesMain` | A complete week holds exactly the defects on `main` in the window, each with the rule of its earliest fix. |
| `OnlyFixesConfirmed` | A revert or a planned follow-up never becomes a confirmed defect. |
| `RateOnlyWhenComplete` | The snapshot reports a rate only for a complete week, so an open window is never zero escapes. |
| `NoCaseWithoutConfirmed` | A replay case exists only for a confirmed defect, or for a backfill case whose proposal is not filed yet. No code checks it: it holds by A5. |
| `AtMostOneCase` | A defect has at most one replay case. |
| `LapseOnlyShown` | An unconfirmed defect was shown to the planner. No candidate lapses unseen behind the list's bound. |
| `TypeOK` | Variables stay in their domains. |

`NoCaseInRatedWeek` is the non-vacuity witness. TLC must reach a complete
week with a positive rate whose defect has a case.

| Config | `Bug` | Expect |
| --- | --- | --- |
| `escaped_defects.cfg` | `none` | pass in under 10 s |
| `escaped_defects_witness.cfg` | `none` | `NoCaseInRatedWeek` violated |
| `escaped_defects_bug_no_lag.cfg` | `no_lag`: the scan reads up to the clock | `CompleteMatchesMain` violated |
| `escaped_defects_bug_advance_first.cfg` | `advance_first`: the cursor moves before the record | `CompleteMatchesMain` violated |
| `escaped_defects_bug_page_to_bound.cfg` | `page_to_bound`: after a page below the bound, the cursor moves to the bound | `CompleteMatchesMain` violated |
| `escaped_defects_bug_no_unique_key.cfg` | `no_unique_key`: a replay inserts a second row | `OneRowPerDefect` violated |
| `escaped_defects_bug_revert_counted.cfg` | `revert_counted`: a revert is stored as a candidate | `OnlyFixesConfirmed` violated |
| `escaped_defects_bug_zero_open.cfg` | `zero_open`: an open week reports a rate | `RateOnlyWhenComplete` violated |
| `escaped_defects_bug_case_unconfirmed.cfg` | `case_unconfirmed`: a case from the listing alone | `NoCaseWithoutConfirmed` violated |
| `escaped_defects_bug_case_twice.cfg` | `case_twice`: no check for an existing case | `AtMostOneCase` violated |
| `escaped_defects_bug_lapse_unshown.cfg` | `lapse_unshown`: the judgment window starts at the scan | `LapseOnlyShown` violated |

## Assumptions

The model is correct only if these hold.
[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its
code symbol.

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | A commit reaches `main` within six hours of its committer date. On 2026-12-04 the 90th percentile was 27 minutes and the maximum 50 minutes. | `escapeLag` |
| A2 | GitHub's path history lists every commit on `main` that touches a path in the interval. The scan marks a merge partial, and its week never complete, when it skips a merge file over 60, a fix over 300 files, a diff that GitHub omits, or a read that failed 6 times. | `Engine.findEscapes` |
| A3 | A blame at the fix's parent gives a squash-merged line to the merge commit. | `blamedTo` |
| A4 | The connector files at most one open proposal for each fingerprint. | `EscapeFingerprint` |
| A5 | A coder adds a case only for a filed `homelab:metrics:escape:<key>` proposal. The delivery-metrics planner prompt and the contract's "Judgment and cases" give this rule; no code checks it. | `EscapeFingerprint` |
| A6 | A planner run sends the snapshot it stores. The run marks the snapshot's `to_judge` rows shown in the transaction that stores it. A run that stops before its send starts a window that the planner did not see. | `Engine.plannerInputs` |

## Code anchors

[`tla-manifest.lock.json`](tla-manifest.lock.json) holds the hashes of the
anchored symbols, and `escaped_defects_drift_test` prints each anchor that
changed ([procedure](../README.md#code-anchors)).

## Not modelled

- More than one behaviour key for an original. Each key is independent.
- The daily scan interval and the loop's read budget. The model allows a
  scan at any time.
- Ties of committer times. The code orders fixes by (time, SHA) and can end
  a page inside one second; the model ends a page at a day.
- Partial merges (A2). Their weeks never report a rate.
- The planner's reading of the fix. `Propose` is any filed proposal.
- The order of `to_judge`. The code lists unlisted candidates first; the
  model lets `Report` list any defects up to `ListCap`.
- Liveness: the model does not prove that a scan finishes.

## Run

```
ci test -- //projects/factory/connector/specs/escaped_defects/...
```

Each config has a `tlc_test` and an `_everystate` sibling.
