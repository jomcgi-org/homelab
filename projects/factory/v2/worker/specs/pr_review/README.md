# PR review model

A TLA+ model of the review of one PR by Factory v2, from its first webhook to
its close ([pr_review.go](../../workflows/pr_review.go),
[activities.go](../../review/activities.go),
[verify.go](../../review/verify.go)). TLC and everystate check it in CI.

**A clean model check proves the model, not the Go code.** The Go replay test
([pr_review_replay_test.go](../../workflows/pr_review_replay_test.go)) runs the
same traces against the real workflow and the real review-apply activities. It
also runs 600 seeds of random faults and events. A change to this protocol
updates the model and the replay traces in the same PR.

## What is modelled

```
 webhook or reconcile pass
   │
   ▼
 read ── closed ─▶ end
   │
   ├─ required check pending without a CI record ─▶ wait
   ├─ stored code review ────────────┐
   └─ gate ─▶ slot ─▶ code turn ─────┤
                                     ▼
                             need a goal turn?
                               │             │
                              yes            no
                               ▼             │
                      slot ─▶ goal turn      │
                               │             │
                               ▼             │
 read ◀── input changed ─── publish ◀────────┘
                               │
                               ▼
                              wait
```

The code input (`basisHash`) covers the head, title, description, files,
trusted comments and rules. Only the separate goal prompt gets issue text.
The run keeps the goal turn for a head and goal digest. A stored code review
never supplies it. A change of either input at publication starts a new read.

Both turns wait for checks and quota and stop on a new head. An invalid
answer retries that turn. A tracker outage retries the round and keeps both
committed turns. An issue edit sends no signal. A comment on the PR or an
edit of its description wakes the run.

`Spec` covers a PR without a list. `GoalSpec` covers a PR with one readable
list, up to three tries and one webhook in flight. It uses the same code
review and publish actions and omits holds, close and merge groups. The Go
replay also covers missing issues, unreadable lists and private output.

| The PR at the publish | `factory review` |
|---|---|
| it is closed, or the head, code input or goal digest changed | nothing, and the run reads the PR again |
| 3 turns in a row gave no report | fails: no review report |
| a blocking code or goal finding, or a violation of a TLA+ model | fails: changes requested |
| a person must approve the head, or holds it | fails: waits for a person |
| a required check did not pass | fails: waits for CI |
| none of these | passes, and so does the merge group |

A `candidate_ci_v1` record says that the CI attester ran `pr-checks` for this
exact commit before the push (RFC 5). It lets the turn start before GitHub has
the result. The publish does not read it: a pass still needs the required checks
of GitHub.

The merge queue does not wait for a new turn, which can take hours. So the run
reads the holds before a turn, and again at each signal during it. When a person
must approve now, a check that passes fails at once (`gate`).

- **Step.** One action is the end of what the run waits for, with the workflow
  code up to its next wait. Temporal runs that code as one workflow task.
- **State.** The model names no commit. Each value is about the present head and
  input of the PR, so the state space is finite for any number of pushes, edits
  and webhooks.
- **Environment.** People push, edit, comment, approve, hold, close and open the
  PR. CI ends, and the merge queue starts and ends a group. Each can come before
  each step of the run.
- **Record.** A head has a CI record or none (`attested`). Each lookup can fail,
  which also covers a record that comes late or expires. Then the run waits for
  the checks.
- **Webhook.** It can come late, or get lost. A pass reads each open PR and its
  merge group every 10 minutes. It wakes the run when `updated_at` is newer than
  the last read, when the run waits for CI on an open PR, or when the group has
  no check.
- **Fault.** An activity can fail before or after its effect. A turn can give no
  complete report. The provider can be out of quota (`StageFault`): then the run
  starts no turn, and a turn whose call it refused does not count.

## Properties

| Property | Plain English |
|---|---|
| `IdleIsCurrent` | A run that waits or ended heard of each change, or its check is right. |
| `PassIsEarned` | A pass needs a clean code review, a met goal when required, green checks on GitHub and no hold. |
| `GoalOnce` | The run starts no goal turn if it has the answer for this head and digest. |
| `GoalSettled` | After the run handles the last change it heard of, the check reflects both reviews or says there was no report. |
| `HoldShows` | While a turn runs, a PR that needs a person has no check that passes. |
| `ChangesHaveDefect` | The check asks the author for changes only for a finding. |
| `ReviewedOnce` | No turn starts for an input that has a review. |
| `ChecksFirst` | No turn starts for a head without a pass of the required checks on GitHub or a CI record. |
| `TurnsBounded` | After 3 turns without a report the next turn is a rare retry. |
| `TurnKept` | A late webhook does not cancel the turn of the PR's head. |
| `SlotFreed` | A turn that ended has no row in the review admission. |
| `CheckCatchesUp` | Liveness: when the PR stops to change, its check becomes right. |

`NoRepairedPass` is the non-vacuity witness: TLC must pass a PR after a turn
without a report, and its merge group. The replay also checks `IdleIsCheap`: a
reconcile pass costs no read of a PR that did not change.

## Broken protocols

Each config introduces a defect and names the invariant that must fail.
HOME-2573 fixed `misses_group`. HOME-2813 covers `skips_goal`.

| `Bug` | Breakage | Caught by |
|---|---|---|
| `fails_outage` | An activity that fails 3 times ends the run, and its signals are gone | `IdleIsCurrent` |
| `silent_end` | The turns give no report, and the check does not say so | `IdleIsCurrent` |
| `drops_input` | The run publishes the review of an older input and rests | `IdleIsCurrent` |
| `sticky_close` | A webhook of a close ends the run, and the PR is open again | `IdleIsCurrent` |
| `undrained_end` | The run ends with a signal in its channel | `IdleIsCurrent` |
| `polls_ci_only` | The pass wakes the run only for CI, so a lost webhook stays lost | `IdleIsCurrent` |
| `misses_group` | The pass does not look at the merge queue, so a lost webhook of a group stays lost | `IdleIsCurrent` |
| `late_group` | A late webhook of an old merge group drops the next one | `IdleIsCurrent` |
| `forgets_model` | A review that is used again loses its model violations | `PassIsEarned` |
| `opens_gate` | A read that fails counts as no hold | `PassIsEarned` |
| `late_hold` | A hold on a PR that passes waits for the end of the next turn | `HoldShows` |
| `blames_author` | An outage of the verifier or of GitHub becomes a finding | `ChangesHaveDefect` |
| `stages_newer_input` | The key of the review is of an older input than its prompt | `ReviewedOnce` |
| `hold_rereviews` | The review of a held head is not used after the release | `ReviewedOnce` |
| `misses_review` | An outage of factory-artifacts looks like no stored review | `ReviewedOnce` |
| `forgets_turn` | An outage at the publish loses a turn that ended | `ReviewedOnce` |
| `unbounded_turns` | Each turn without a report starts the next one | `TurnsBounded` |
| `skips_ci` | A turn starts before the required checks pass, and without a CI record | `ChecksFirst` |
| `trusts_record` | A CI record counts as the required checks at the publish | `PassIsEarned` |
| `skips_goal` | A clean code review passes without a required goal turn | `PassIsEarned` |
| `stale_head` | A late webhook moves the run back to an old head | `TurnKept` |
| `leaks_slot` | A release that fails leaves the slot to a dead turn | `SlotFreed` |

`CheckCatchesUp` has no broken protocol, because everystate accepts only a
failed invariant.

## Assumptions

| ID | Assumption |
|---|---|
| A1 | A turn ends before the lease of its slot: the time of the model and 30 minutes for the other steps (`reviewLeaseMargin`). For a resident reviewer the lease also has the wait for a lost actor (`residentWakeWait`). The replay checks the sum. |
| A2 | An outage of factory-artifacts at the end of a turn is shorter than 24 hours. After a longer one the row stays in the admission. |
| A3 | A read of GitHub shows each change whose webhook came before it. |
| A4 | `updated_at` moves with each change except the end of a check. Two changes in one second look like one. |
| A5 | GitHub shows the commit of a merge group before the last attempt of a publish. After it the run writes a log line, and the group waits for the next pass (`groupIsGone`). |
| A6 | GitHub ends the merge group of a PR at each push, so a group never has an older head than its PR. |
| A7 | A CI record is true: only the CI attester can write one, and the lookup compares the commit, tree, merge base and profile ([candidate_ci.go](../../review/candidate_ci.go)). |

## Not modelled

- The run's comment moves `updated_at`, so the next pass costs one more read of
  the PR.
- A required check that runs again after it passed. The run then starts no turn,
  and a stored review gets the check "Waiting for required checks".
- The findings of the last head. The review's comment keeps them for the next
  head, and the replay covers it (`later head`).
- The wait for Claude quota. factory-broker says when a call is next worth a try
  (`shed_until`), and the run reads the PR again then, or at a signal. The model
  has a run that reads the PR again (`dirty`), and the replay covers the time.
- The pause after a round that did not finish. The next signal ends it, which
  the replay covers.
- A review that factory-artifacts does not take, and the count of the turns
  without a report, end with the run. A PR that closes and opens again can cost
  these turns again.
- factory-artifacts keeps a review for 24 hours. The same input after that time
  costs a new turn.
- A stored review that the publish refuses. The run does not use it again, and
  pays for a turn.
- A change of the rules on main. The next round of the PR has a new input.
- A push to a head that the run knows. The publish reads the PR, so the turn of
  the other head costs money and publishes nothing.
- The check of an ended merge group. The run does not hear which group ended, so
  each publish reads the commits of the last five (`maxEarlierGroups`).
- The verified authorship of a maintainer PR. A hold ends it, so the held PR has a
  new input and costs one more turn. After the release, the earlier review is
  used again.
- The authorship pass, shadow mode, Semgrep, two PRs with one head, and the
  order of the admission.
- Continue-as-new, which the replay covers.
- The resident reviewer. A turn has the same start and end in an actor that stays,
  and [pr_review_resident_test.go](../../workflows/pr_review_resident_test.go)
  covers the actor. Which files a later head needs is in
  [delta_test.go](../../review/delta_test.go).
- The rollout. A run of an older worker keeps the steps that its history has
  (`pr_review_open_run.json` in [replay_test.go](../../workflows/replay_test.go)).

## Results

| Config | Bounds | Distinct states | Time |
|---|---|---|---|
| `pr_review.cfg` | 2 turns, 2 webhooks on the way | 851,354 (depth 42) | 23 s |
| `pr_review_live.cfg` | 1 turn, 1 webhook on the way | 167,599 (depth 41) | 42 s |
| Witness and broken protocols | 1 or 2 of each | TLC stops at the violation | 1 s to 2 s each |
