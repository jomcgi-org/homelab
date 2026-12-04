# Dependency admission with Start on merge

`admission.tla` models how admission treats a blocker whose delivery PR
merged while its activation step is still open (HOME-1741). Joe chose
"Start on merge"
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1741#comment-26436)):
such a blocker satisfies admission, and the blocker itself does not change.

```
blocker:  pr open ──Merge──▶ pr merged ─┬─ no step ──▶ completed
                                        └─ step ────▶ started + Activate follow-up open
                                                         │ Activate
                                                         ▼
                                                      completed
dependent: held ──Pass (every blocker satisfied)──▶ started
```

**Satisfied** is Done, or started with a merged PR, an open Activate
follow-up as its only open work, and no `human` or `needs-human` label.

## Properties

| Property | Plain English |
|---|---|
| `NoUnsafeStart` | The run never starts while a blocker has an open PR, is canceled, or carries a human label and is not Done. |
| `BlockerUnchanged` | A blocker with a step completes only after its follow-up completes. |
| `StartResolves` | A run whose blockers all merged, with none canceled or human-labelled, starts within `StallBound` passes. |
| `NoEarlyStart` | Witness only: TLC must reach a run that started while a follow-up was open. |

`StartResolves` is bounded progress, as in `session_merge.tla`, so that
everystate can check it. Each admission pass counts as one fair step.

## Broken protocols

| Config | Fails | Protocol |
|---|---|---|
| `admission_bug_wait_activation.cfg` | `StartResolves` | The behaviour before HOME-1741: wait until each blocker is Done. |
| `admission_bug_ignore_open_pr.cfg` | `NoUnsafeStart` | An open follow-up releases the run while a new PR for the blocker is open. |
| `admission_bug_ignore_human.cfg` | `NoUnsafeStart` | A human label does not hold the run. |

## Assumptions

- **A1.** One pass reads every direct blocker atomically. `admit` reads
  the root and its blockers again before release, and `sameBlockers`
  holds the run when the blocker set changed.
- **A2.** The model files the follow-up in the merge step. The connector
  files it later from an outbox item. Until then the blocker has no open
  follow-up, so `Engine.mergedAwaitingActivation` keeps the hold.
- The open-PR check reads PR titles and bodies, not commit messages. A PR
  that names the blocker only in a commit message does not hold the run.

The Go replay is `TestAdmissionModelReplay` in
[admission_replay_test.go](../../dispatch/admission_replay_test.go).
