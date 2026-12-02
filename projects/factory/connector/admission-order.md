# Admission order ([HOME-822](https://factory-plan.jomcgi.dev/factory/issue/HOME-822))

With a saved ranking, unindexed runs inside the due window go first.
Indexed candidates follow in saved triage order.
Other candidates follow the order below. Only runs with no delivery attempt are ordered, so a resume of a
running session keeps its slot and place. `blocked_by` holds are unchanged: a
held run takes no slot, whatever its rank. The reviewer queue has its own order
([HOME-685](https://factory-plan.jomcgi.dev/factory/issue/HOME-685), HOME-406).

```mermaid
flowchart LR
  A["Run with no attempt"] --> D{"dueDate on or before<br/>today + 3 UTC days?"}
  D -- yes --> T1["1 Due: nearest date first,<br/>overdue first"]
  D -- no --> S{"Waited 7 days<br/>or more?"}
  S -- yes --> T2["2 Starved: oldest first"]
  S -- no --> T3["3 Priority:<br/>urgent, high, medium, low, none"]
  T1 --> W["Ties: priority, then wait age,<br/>then last poll, then run ID"]
  T3 --> W
```

Wait age is the time since the connector claimed the run. Priority and
`dueDate` come from the issue read of the run's last admission poll; the pass
adds no reads. A run not yet read, such as a new claim or any run after a
restart, ranks as `none` for its first pass, and a changed priority applies on
the next pass. A slow read of a new claim never delays older holds.
`DueWindow` (72 h) and `StarveAfter` (168 h) set the two bounds.

**Triage queue.** With a saved triage ranking,
at most `triageQueue` (default 15) indexed runs pass one admission pass,
taken in rank order, Joe's pins included ([triage](triage.md) "Queue").
The queue is the last check, after the terminal-state checks, so a run
takes a place only when it passes every other check, read live from
itsaplan (blockers, start date, brief, workflow state). Other ready runs
hold with one fixed reason, and a held run takes
no slot, so the claim phase keeps claiming and the queue sees the whole
delegated board. A run whose issue
is not indexed yet is never held by the queue. A run whose
issue has a later `startDate` holds until that date.

**Claim pool.** Only claimed runs are ordered. itsaplan hands out runs in its
own order, and the claim phase asks for more only while the agent's active
runs number fewer than its concurrency. An active run is one that runs, or
one released from its holds that waits for a slot. A run held on a blocker
or on its admission read counts as no slot. A tick claims at most concurrency + 1.
So the order sees the running runs, a few released runs and the held ones.
Three limits follow:

- A new claim arrives at a free slot, so a new urgent run can lose that one
  slot to a ranked run. It wins the next, once its first read ranks it.
- A delegated run enters the order only after the runs ahead of it in
  itsaplan's queue are claimed, and none are claimed while released runs wait.
- A deep queue of unblocked runs is therefore ordered only within the few
  runs itsaplan has handed out. Ordering the whole queue needs a claim-ahead
  bound, which costs one itsaplan read pass per claimed run (HOME-822).

**Why.** Admission used last-poll order, so on 2026-11-24 low work could run
before urgent work: 115 of 132 delegated Todo tickets (39 high, 76 medium,
17 low) had waited 3 days or more. A starved run still runs after a bounded
wait, and a due date jumps the queue.

