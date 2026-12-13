# Escaped defects

An escaped defect is a bug that a factory PR adds and a later fix on `main`
repairs. The change failure rate counts only reverts. The escape rate counts
the rest, and each confirmed defect becomes a reviewer replay case in
[`cases.json`](../reviewer/eval/cases.json). Joe asked for this work on
2026-12-04 ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1520#comment-23098)).

## Detection

The connector scans each merged delivery for 14 days after its merge
([`dispatch/escapes.go`](dispatch/escapes.go)). A scan runs once a day for
each merge, and a final scan runs when the window closes. It stays six
hours behind the clock, because a queued merge can reach `main` after its
committer date. The scan has its own loop, off the dispatch tick, and reads
at most 1,000 GitHub reads an hour; a pass stops at that budget and the
next hour continues.

1. Read the merge commit's files, at most 60. Generated files are out of
   the scan (`generatedFiles`): `*.sha256`, `*.lock`, `*lock.json`,
   `*-lock.yaml` and `go.sum`. A refresh of one blames to the merge that
   wrote it last and is no defect.
2. For each file, list the commits on `main` that touch it after the
   cursor. Keep the commits whose subject is a fix: `fix:`, `fix(scope):`,
   `revert:` or `Revert "..."`.
3. Read a page: the 20 earliest fixes in (committer time, SHA) order. For
   each fix, read its diff. For each changed file that the merge also
   changed, blame the fix's parent. If a deleted or changed line blames to
   the merge commit, the fix is a candidate.
4. Store the candidates in `escaped_defect` and move the cursor in one
   transaction. After a full page, the cursor is the page's last fix and the
   next page is due at once. After the last page, the cursor is the bound.

```mermaid
stateDiagram-v2
    [*] --> due
    due --> paging: persist the bound, read a page of 20 fixes
    paging --> paging: cursor to the 20th fix, next page at once
    paging --> waiting: cursor to the bound
    paging --> retry: a read fails
    retry --> paging: after an hour
    retry --> waiting: 6th failure, mark partial, cursor to the bound
    paging --> paging: request not sent, next pass, no failure
    waiting --> due: a day later, or when the window closes
    waiting --> [*]: cursor at merge + 14 days
```

A request that the client did not send, such as a rate-limit refusal or a
missing token, is no failed read. The pass ends, the bound and the failure
count stay, and the next pass reads the same page.

The scan marks a merge `partial` when it skips one of: a merge file over
60, a fix with 300 files or more, a changed diff that GitHub omits, or the
rest of an interval after 6 failed reads. Its week never reports a rate. The
bound `escape_scan.scan_until` persists before the reads, so a retry or a
restart reads the same interval. The scan covers merges of the last 35 days.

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
    candidate --> confirmed: planner files homelab:metrics:escape:KEY
    candidate --> candidate: a snapshot lists it in to_judge (shown_at)
    candidate --> unconfirmed: 24 h after shown_at with no filed proposal
    unconfirmed --> confirmed: a later proposal is filed
    confirmed --> case_added: the recorded review missed the defect
    confirmed --> case_skipped: a blocking finding on the head names it
```

The connector cannot prove a defect from git alone. A fix that names the
original PR is often a merge adaptation or a new feature. So the
delivery-metrics planner judges each candidate. It reads the fix commit and
its PR on GitHub, and proposes a replay case only when that text states a
defect that the original PR added. A filed proposal with fingerprint
`homelab:metrics:escape:<key>` confirms the defect. The key is
`<original PR>-<behaviour>`, as in `8318-home-644`. For the four seeded cases,
the connector records the replay match and closes the proposal before creating
a coder issue. Only proposals with a filed issue count toward the escape rate.

The 24-hour judgment window starts when the connector attaches the planner task that
received the snapshot listing the candidate in `to_judge`. The attachment
and `escaped_defect.shown_at` commit together. A candidate that waits
behind the list's bound stays a candidate, so its week stays open.

The coder of that proposal reads the `factory review` check run on the
original PR's head. If a blocking finding on that head names the defect, the
case enters `cases.json` with split `caught` and `caught_by` set to that
finding's ID. Otherwise it enters split `scored`. Each case has the original
PR's merge base and head, a one-sentence answer that names the defect and its
file, and the `escape` key. `score.py` refuses a second case for one key and
an escape case without an answer. A head with no recorded review gets no case
until a replay records one.

## Snapshot

The delivery-metrics snapshot has an `escapes` block
([`store/escapes.go`](store/escapes.go)):

- `by_merge_week`: one row for each of the last five UTC Monday weeks, by
  the original's merge. `escaped_defects` holds the confirmed, unconfirmed
  and rejected counts. `escape_rate` is confirmed defects per merged factory
  PR. Both are null until the week is complete: the week and its 14-day
  windows are over, every merge has a complete, full scan, and no candidate
  waits for judgment. `found_so_far` is a lower bound while the week is open.
- `to_judge`: up to 10 defects without a filed proposal. Candidates that
  no snapshot listed come first, then listed candidates, then unconfirmed
  defects. Each group lists the oldest found first.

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
the planner files its proposal. The reviews recorded on their heads found
none of the four: agent finding recall 0/4, check conclusion recall 0/4.

The TLA+ model of this flow is in
[`specs/escaped_defects`](specs/escaped_defects/README.md).

## Warnings image timestamp replay

PR #8973 also introduced a warnings-producer mtree entry without a timestamp.
On head `1850a8ee` against base `fc9de937`, the factory review succeeded
with “No blocking findings”. Its sole resolved finding concerned the chart's
network policy blocking regional feed requests. The review identified no
mtime or image digest defect. [Original check, run 142658079885](https://github.com/jomcgi-org/homelab/pull/8973/checks?check_run_id=142658079885)

For this timestamp case, the historical adjudication has a null matched ID,
an empty blocking ID list and a successful conclusion. Scoring that record
alone gives agent finding recall 0/1 and check conclusion recall 0/1.
The subsequent fix pinned the archive timestamp. It contributes no revert
to the change failure rate. [Timestamp fix](https://github.com/jomcgi-org/homelab/commit/3d84f3f078406eb3237ef18746ba55927ea8de22)
