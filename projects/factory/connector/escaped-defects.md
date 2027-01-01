# Escaped defects

An escaped defect is a bug that a factory PR adds and a later fix on `main`
repairs. The change failure rate counts only reverts. The escape rate counts
the rest, and each confirmed defect becomes a reviewer replay case in
[`cases.json`](../reviewer/eval/cases.json). Joe asked for this work on
2026-12-04 ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1520#comment-23098)).

The v2 Outcome Auditor syncs merges and approvals from GitHub each hour.
The worker saves each page through factory-artifacts before it scans for
defects. Each worker limits the scan to 1,000 GitHub reads per hour.
If the budget runs out or GitHub limits a read, the scan stops for the hour.
The delay does not count as a failed read.

## Detection

A scan ([`escaped_defects.go`](../v2/worker/schedules/escaped_defects.go))
covers a merged delivery for 14 days after its merge. It stays six hours behind
the clock, because a queued merge can reach `main` after its committer date. The
[artifacts store](../v2/artifacts/store/outcome.go) applies both limits.

1. Read the merge commit's files, at most 60. Generated files are out of
   the scan (`generatedFilePatterns`): `*.sha256`, `*.lock`, `*lock.json`,
   `*-lock.yaml` and `go.sum`. A refresh of one blames to the merge that
   wrote it last and is no defect.
2. For each file, list the commits on `main` that touch it after the
   cursor. Keep the commits whose subject is a fix: `fix:`, `fix(scope):`,
   `revert:` or `Revert "..."`.
3. Read a page: the 20 earliest fixes in (committer time, SHA) order. For
   each fix, read its diff. For each changed file that the merge also
   changed, blame the fix's parent. If a deleted or changed line blames to
   the merge commit, the fix is a candidate.
4. Store the candidates and move the cursor in one transaction. After a full
   page, the cursor is the page's last fix and the next page is due at once.
   After the last page, the cursor is the bound.

```mermaid
stateDiagram-v2
    [*] --> due
    due --> paging: persist the bound, read a page of 20 fixes
    paging --> paging: cursor to the 20th fix, next page at once
    paging --> waiting: cursor to the bound
    paging --> retry: a read fails
    retry --> paging: after an hour
    retry --> waiting: 6th failure, mark partial, cursor to the bound
    waiting --> due: a day later, or when the window closes
    waiting --> [*]: cursor at merge + 14 days
```

The scan marks a merge `partial` when it skips one of: a merge file over
60, a commit whose file list GitHub cuts, a changed diff that GitHub omits, or
the rest of an interval after 6 failed reads. Its week never reports a rate. The
bound persists before the reads, so a retry or a restart reads the same
interval.

## Rules

| Rule | Condition | Counts |
| --- | --- | --- |
| `revert` | The fix subject is a revert. `change_failure_rate` counts it. | no |
| `same_issue` | The fix's `Refs` keys include the original's issue key: the same work continued. | no |
| `planned_follow_up` | The original's merge commit message names a `Refs` key of the fix. | no |
| `candidate` | Any other fix. | after judgment |

One defect is one original PR and one fixed behaviour. The behaviour is the
fix's first `Refs` key, or its SHA prefix without one. Two fixes of one
behaviour are one row, and the earliest fix wins.

## Judgment and cases

```mermaid
stateDiagram-v2
    [*] --> candidate: scan finds a fix that blames to the merge
    [*] --> rejected: revert, same_issue or planned_follow_up
    candidate --> confirmed: replay case filed as homelab:metrics:escape:KEY
    candidate --> candidate: the agent gets it in to_judge (shown_at)
    candidate --> unconfirmed: 24 h after shown_at with no filed proposal
    unconfirmed --> confirmed: a later proposal is filed
    confirmed --> case_added: the recorded review missed the defect
    confirmed --> case_skipped: a blocking finding on the head names it
```

Git alone cannot prove a defect. A fix that names the original PR is often a
merge adaptation or a new feature. So the agent of the pass `delivery-metrics`
judges each candidate. The worker stages the original merge message and
excerpts from the fix diff for the files that match. The agent proposes a
replay case only when the evidence shows that the original PR added the defect.
A filed proposal with fingerprint `homelab:metrics:escape:<key>` confirms
the defect. The key is `<original PR>-<behaviour>`, as in `8318-home-644`. Only
proposals with a filed issue count toward the escape rate.

The 24-hour judgment window starts when the worker records a completed
pass that showed the candidate (`shown_at`). A candidate that waits keeps
its week open.

The coder of that proposal reads the `factory review` check run on the
original PR's head. If a blocking finding on that head names the defect, the
case enters `cases.json` with split `caught` and `caught_by` set to that
finding's ID. Otherwise it enters split `scored`. Each case has a base and
head for replay, a one-sentence answer that names the defect and its
file, and the `escape` key. `score.py` refuses a second case for one key and
an escape case without an answer. A head with no recorded review gets no case
until a replay records one.

## Escape rate

`ComputeWeeklyEscapeSummary` counts one UTC Monday week, by the merge of the
original PR. `escaped_defects` holds the confirmed, unconfirmed and rejected
counts. `escape_rate` is confirmed defects per merged factory PR. Both are null
until the week is complete: every merge has a complete, full scan, and no
candidate waits for judgment. `found_so_far` is a lower bound while the week is
open. The Outcome Auditor reports the rate for the latest complete week.

## Backfill of 2026-12-04

The rules ran locally with `git blame` over the 384 factory PRs that merged
from 2026-11-14 to 2026-12-04, and the fixes on `main` in that time. They
found 63 defects: 1 `revert`, 1 `same_issue` and 61 candidates. A reading of
each fix and its issue confirmed 5. The other 56 were merge adaptations,
render-lock refreshes, test updates, documentation or new features.

| Key | Defect |
| --- | --- |
| `7970-home-134` | npm global configuration and Node ICU data in the sandbox toolchain bootstrap |
| `8280-home-317` | a cancelled itsaplan request starts a shared cooldown |
| `8318-home-644` | the choices parser keeps a paragraph open across a thematic break |
| `8501-home-952` | the reviewer retries a failed thread resolution on every poll |
| `8973-home-1089` | the warnings producer pod has no Garage client label |

The head of #8501 has no `factory review` check run, so it has no case yet.
The other four are `scored` cases. Each of the five becomes confirmed when
the planner files its proposal. The reviews in the backfill found none of
the four. Agent finding recall and check conclusion recall were both 0/4.
The Garage case [keeps its backfill key](https://factory-plan.jomcgi.dev/factory/issue/HOME-2829#comment-42152)
and replays the first commit of #9056. The second commit added the missing label.

A TLA+ model checked this flow for v1 ([last
version](https://github.com/jomcgi-org/homelab/tree/74d656b7baea8ab9e818bff9a850807247580d67/projects/factory/connector/specs/escaped_defects)).
The v2 code has no model yet (HOME-2508).

## Warnings image timestamp replay

PR #8973 introduced a warnings-producer mtree entry without a timestamp.
On head `1850a8ee` against base `fc9de937`, the factory review succeeded
with “No blocking findings”. Its sole resolved finding concerned the chart's
network policy blocking regional feed requests. The review identified no
mtime or image digest defect. [Original check, run 142658079885](https://github.com/jomcgi-org/homelab/pull/8973/checks?check_run_id=142658079885)

For this timestamp case, the historical adjudication has a null matched ID,
an empty blocking ID list and a successful conclusion. Scoring that record
alone gives agent finding recall 0/1 and check conclusion recall 0/1.
The subsequent fix pinned the archive timestamp. It contributes no revert
to the change failure rate. [Timestamp fix](https://github.com/jomcgi-org/homelab/commit/3d84f3f078406eb3237ef18746ba55927ea8de22)
