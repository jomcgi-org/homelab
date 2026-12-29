# Idle rounds

A review, rebase or split round can close with the PR still at the head it
was asked to change. Its events are then consumed, so no event starts
another round on that head. [Round implementation](dispatch/delivery.go)

```mermaid
flowchart TD
    A[Round closes, PR still at its head] --> B{Retry available on this head?}
    B -->|yes, idleRetry on| C[Repeat the round in a new session]
    C --> D[Coder pushes and confirms with git ls-remote]
    B -->|second idle review| F[Apply review cap outcome]
    B -->|other idle retry| E[PR parks: one issue comment, idle counter]
```

Review follow-ups spend one review round. If the follow-up also closes on
the same head, the connector retires the remaining review budget and applies
the review cap outcome. [Review dispatch](ARCHITECTURE.md#review-rounds)

For rebase and split rounds, when the head’s checks finish or it still conflicts, the connector repeats
the round up to twice per PR head (binding key `idleRetry`, default true). The
retry uses the same prompt in a new session and spends no round from any
bound. Its prompt says that the last round pushed nothing and asks the
coder to confirm its push with `git ls-remote`. An activation follow-up and
a held PR get no retry.

If both rebase or split retries are idle, the PR parks. One issue comment says it waits
for new feedback or a person, and `factory_connector_idle_review_rounds_total`
counts it. `factory_connector_idle_round_retries_total` counts retries.
In v2, [WorkItemWorkflow](../v2-architecture.md#workitemworkflow) handles
later rounds and hands the PR to a person when a round leaves no usable patch.

After confirming a refused push for a parked rebase or split head and
verifying the guard accepts pushes again, the delivery owner can create and
apply the GitHub PR label `recover-<full head SHA>`. The next eligible poll
starts one more round on that head. The label does nothing on a review
head: below the cap an idle review round gets its counted follow-up. At the
cap it gets no free retry: the PR gets the review-cap marker, and a report
says a person decides what follows. After
the cap outcome closes a PR, the label cannot restart its old head. Holds
still apply. Removing and reapplying the label
spends no additional retry. The owner can delete the label after use.

**Why.** On 2026-12-03 a push guard refused coder pushes for 12 h. The
coders reported success, and 83 PRs parked after one idle round each with
no alert.
