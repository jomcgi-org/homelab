# Session merge healer model

A TLA+ model of how the connector closes the HOME issue of a merged session
PR (HOME-1572, [session_merge.go](../../dispatch/session_merge.go)). TLC and
everystate check it in CI.

**A clean model check proves the model, not the Go code.** The Go replay
test ([session_merge_replay_test.go](../../dispatch/session_merge_replay_test.go))
runs the same traces against the real engine, store and fakes. A change to
this protocol updates the model and the replay traces in the same PR.

## What is modelled

```
   Merge ──webhook fact (or lost)──┐
   start, every Interval passes ───┴─▶ scan ─▶ row pending (once per PR, issue)
                                                  │ deliver: read the issue
                  closed, human-owned ◀── skip ───┤
                                                  ├─ no step ─▶ comment, Done
                                                  └─ step ─▶ Activate follow-up
                                                       └─ completed ─▶ comment, Done
```

- **References.** A `Closes KEY` line in the PR body or a commit message
  closes the issue. A `Refs KEY` line is related-only and closes nothing:
  one session issue often takes several PRs. Lines in fenced code blocks
  do not count.
- **Activation.** An `Activation:` line other than `none`, in the PR body or
  the head commit, leaves a step. No line counts as none.
- **Environment.** GitHub loses or repeats webhook facts. People take,
  close or reopen issues, and finish or cancel follow-ups, at any time.
  Another path (a factory merge, or an earlier PR) can file an Activate
  follow-up; an open one blocks Done like the PR's own step.
- **Crash.** An attempt records a started move, then a crash can stop it
  before or after the move commits. The next attempt writes nothing. It
  skips a closed issue. An open issue becomes `error`, which
  `FactorySessionMergeStuck` surfaces, because the connector cannot tell a
  lost move from a person's reopen.

## Assumptions

| ID | Assumption |
|---|---|
| A1 | One delivery attempt reads the issue and writes it atomically. In the code a person can act in the milliseconds between `GetIssueByNumber` and `MoveIssue`. The closing comment posts one attempt before the move, so a person who takes the issue between those attempts can still get the comment, but not the move. |
| A2 | The closed-PR listing shows each merge within the overlap (24 h). |

## Properties

| Property | Plain English |
|---|---|
| `NoDoneWhilePending` | The healer never moves an issue to Done while its activation step is open. |
| `HumanUnchanged` | The healer never writes an issue that a person owns. |
| `MovedOnce` | The healer moves an issue to Done at most once, and never moves a closed issue. |
| `RelatedUnchanged` | The healer never closes an issue that a PR names only in a `Refs` line. |
| `MergedResolves` | A merged issue with no open step reaches Done, or is surfaced to a person, within `StallBound` passes, also after a lost webhook. |

The CI configs check one issue with a scan every pass, in seconds.
`session_merge_large.cfg` checks two issues with a scan every two passes
(31,679,673 distinct states, about 42 min on four cores) and is manual.
Joe's assignment and the PR author (HOME-1706) multiply its states by 16.

`NoPeriodicHeal` is the non-vacuity witness: TLC must reach a merge that
only a periodic scan heals.

## Broken protocols

| `Bug` | Breakage | Caught by |
|---|---|---|
| `no_scan` | Scans at start and on webhook facts only, as before the periodic scan | `MergedResolves` |
| `ignore_activation` | Done over an open activation step | `NoDoneWhilePending` |
| `ignore_human` | No ownership guard | `HumanUnchanged` |
| `no_dedupe` | A repeated event queues a settled pair again | `MovedOnce` |
| `close_related` | A `Refs` line closes the issue | `RelatedUnchanged` |
