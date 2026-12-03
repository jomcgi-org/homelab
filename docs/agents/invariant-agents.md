# Invariant agents

Two agents grow the invariant catalogue with rules that make the homelab
more secure or more reliable. Mythos owns security. Fable owns reliability,
and formal models are its main tool. This design records
[Joe's direction of 2026-12-03](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21577).
HOME-1438 and its children carry the work, and HOME-1443 holds the open
decisions.

## The value is in the proof

An `INVARIANTS.yaml` row is a statement, a mechanism and a proof. The proof
makes a broken guarantee into a red PR. A row without a proof is a wish:
29 `unproven` and 9 `designed` rows exist on 2026-12-03. So each agent
delivers a proof with each row, not only a sentence.

A proof counts only when it fails if the mechanism is removed. Each agent
supplies that negative control with its proposal.

## One catalogue, three kinds of proof

```
                 ┌──────────── INVARIANTS.yaml (one catalogue) ────────────┐
                 │   row = statement + mechanism + proof                    │
                 └──────────────────────────────────────────────────────────┘
  SECURITY (Mythos)        RELIABILITY: operational      RELIABILITY: protocol
                           (Fable)                       (Fable)
  test + negative          admission policy, chart       TLA+ invariant + broken
  control                  render test, or alert with    config that must fail
                           a promtool test               + Go replay test
                                                                │
                                         live logs ──► conform ─┤
                                                                ▼
                                          divergence: is the model wrong,
                                          or the code? Fable decides.
```

TLA+ invariants get catalogue rows (HOME-1441). The row's `test` names the `tlc_test`
and replay targets. The state-machine registry (HOME-1385) is a view over
those rows, not a second list.

## Security: Mythos

Mythos extends the INTSEC path that exists:

1. The weekly audit (HOME-235) finds and proves a finding with a test and a
   negative control. The daily triage (HOME-86) files a neutral HOME fix
   ticket.
2. The fix PR adds the invariant row as `live`, with the test that proves
   the fix
   ([threat model maintenance](../runbooks/threat-model-maintenance.md#close-a-finding)).
   `INVARIANTS.yaml` is public, so a row for an open finding is never added.
   The fix ticket stays neutral; the row arrives with the fix (HOME-1439).
3. A second mode reads one subsystem and its `unproven` security rows. It
   writes the missing proof, or a ticket for a guarantee that the code claims
   and no test proves (HOME-1440).

Mythos stays on the INTSEC actor only. The chart refuses any other
allowlist entry for it.

## Reliability: Fable

Fable runs as a weekly job on its own broker actor (HOME-1442). Its inputs:

- incidents and alerts of the week;
- failed deliveries and stuck work;
- failures from the scheduled TLA+ check of `main` (HOME-1382);
- divergences from `everystate conform` on live logs (HOME-1379);
- hazards in the STPA `logic` lens.

For each input, Fable asks what must never happen again. It produces one of:

- a model fix, when the model assumption is wrong;
- a code bug ticket, when the code breaks the model;
- a new invariant with an operational proof;
- a new or larger model, only when an incident shows that a model would have
  caught it.

The expensive model only judges. Ordinary coders build the PRs.

## How it fails

| Failure | Guard |
| --- | --- |
| A wrong or too-broad row is cheap to add and costs Joe a gated approval to remove. | Decision 1 below. |
| Rows without proofs accumulate. | Agents add `live` rows only. No new `designed` rows from agents. |
| A test proves nothing: it fails only when a string changes. | The negative control must fail when the mechanism is removed. |
| A reliability rule cannot be tested in CI. | Proof kinds are limited to the three above. |
| A row discloses an open security finding. | Security rows land only in the fix PR. |
| One incident gives a rule that blocks legitimate work. | The row names its source incident and scope. |
| An agent weakens a model to match buggy code. | Decision 2 below. |
| A model proves itself, not the code. | A model counts only with a replay test or a conform check. |
| A model never fails, so it proves nothing. | Each model has a witness and at least one broken config that must fail. |
| Large state spaces cost too much. | PR CI runs small bounds. The daily runner (HOME-1382) runs large bounds. |
| A new proof turns PRs already in flight red. | The adding PR fixes all of `main`. Queued PRs rebase as usual. |
| The count of rows looks like success. | Yield is the count of PRs that an invariant proof turned red for a real defect, and of incident types that came back after their row landed. |

Each job stops after four runs with no accepted row and no caught defect,
the same breaker as in [scheduled agents](scheduled-agents.md#ranked-portfolio).

## Order

```
Mythos rows in fix PRs ──► Mythos proofs for unproven rows      (now)
HOME-1379 everystate ──► HOME-1382 daily check ──► Fable job     (after)
TLA+ rows in INVARIANTS.yaml ──► HOME-1385 registry as a view
```

Mythos starts now because its path works. Fable waits for conform output and
the daily check, so it has evidence to read.

## Decisions for Joe

HOME-1443 records Joe's choices.

1. **Removal of agent-added rows.** Today a change or removal of a row needs
   Joe's approval of the head (`REVIEW.md`). Options: a 30-day window in
   which an agent-added row can be removed with normal review (recommended);
   always gated; never gated for agent-added rows.
2. **Weakening a model or a row.** Joe asked for a balance between need and
   risk, with an escalation path ([direction](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21577)). Proposed tiers:

   | Change | Need signal | Who decides |
   | --- | --- | --- |
   | Fix a model assumption, or tighten an invariant | any | normal review |
   | Weaken or remove a reliability or protocol invariant | red `main`, a stuck queue or a recorded counterexample | an arbiter agent, then Joe can veto |
   | Weaken a security invariant, the gate or anything public | any | Joe |

   The arbiter is an independent high-effort model. It never decides on its
   own proposal. It must show that the invariant is wrong, not the code: a
   counterexample, a conform divergence or incident evidence. It records its
   reason, and Joe gets a notice with a veto window; a veto reverts the
   change. Changes to the arbiter's own policy stay gated. The arbiter loses
   its authority when Joe's overturn rate rises.
3. **Fable's actor.** Fable needs a new broker actor with a Fable model
   allowlist entry and its own weekly job.

This document approves no deployment and no gate change. Each gate change
uses the human gate in `REVIEW.md`.
