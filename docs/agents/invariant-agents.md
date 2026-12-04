# Invariant agents

Two agents grow the invariant catalogue with rules that make the homelab
more secure or more reliable. Mythos owns security. Fable owns reliability,
and formal models are its main tool. This design records
[Joe's direction of 2026-12-03](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21577).
HOME-1438 and its children carry the work.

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
   negative control. The 15-minute triage (HOME-86) files a neutral HOME fix
   ticket.
2. The fix PR adds the invariant row as `live`, with the test that proves
   the fix
   ([threat model maintenance](../runbooks/threat-model-maintenance.md#close-a-finding)).
   `INVARIANTS.yaml` is public, so a row for an open finding is never added.
   The fix ticket stays neutral; the row arrives with the fix (HOME-1439).
3. A second mode reads one subsystem and its `unproven` security rows. It
   proposes the missing proof as test text, and a coder lands it (HOME-1440).
   When the guarantee does not hold, the gap is an open finding: it goes to
   the private INTSEC record and the neutral triage path, never to a public
   ticket.

Mythos stays on the INTSEC actor only. The chart refuses any other
allowlist entry for it.

## Reliability: Fable

Fable runs as a weekly job on its own broker actor (HOME-1442). It is a
planner schedule with its own Agent, and
[`fable.md`](../../projects/factory/connector/fable.md) is its prompt
contract (HOME-1459). The connector builds its `reliability-evidence` input:

| Input | Today |
| --- | --- |
| Alerts of the week that have a ticket | from the connector's database |
| Failed deliveries and stuck work | from the connector's database |
| Failures from the scheduled TLA+ check of `main` (HOME-1382) | open `invariant:` and `incomplete:` issues; none until the check runs |
| Divergences from `everystate conform`, which checks live logs against a spec (HOME-1379) | `unavailable`: not built |
| Hazards in the STPA `logic` lens | `unavailable`: no file exists |

`unavailable` means that no one looked. Fable never reads it as a pass.

Before it reads code, Fable runs the preflight tools in
`projects/factory/preflight` (#9342). `surface_scan` ranks stateful files that no
model and no `live` row covers. `preload_protocol` collects one file's call
graph, sentinels, packs and open rows. The tools use cheap models. They label
a model result `unavailable` when the route is missing, which means "no
model opinion".

For each input, Fable asks what must never happen again. It produces one of:

- a model fix, when the model assumption is wrong;
- a code bug ticket, when the code breaks the model;
- a new invariant with an operational proof;
- a new or larger model, only when an incident shows that a model would have
  caught it.

The expensive model only judges. Ordinary coders build the PRs.

The connector's parser enforces a repro gate on each proposal:

```
proposal ──► verdict?
   ├─ CONFIRMED_BUG + Bazel test label + 40-hex main commit
   │      ──► "Confirmed bug" ticket: the fix PR must contain that failing test
   ├─ FALSE_POSITIVE_OR_INTENT ──► "Model-assumption fix" ticket, normal review
   ├─ MODEL_ONLY ──► "Test seam" ticket: add the test, change no behaviour
   └─ missing, unknown, or a bug without its reproducer ──► rejected
```

A model fix is `FALSE_POSITIVE_OR_INTENT`. A code bug is `CONFIRMED_BUG`. A
new model, or a new invariant that `main` holds with no proof, is
`MODEL_ONLY`.

## How it fails

| Failure | Guard |
| --- | --- |
| A wrong or too-broad row is cheap to add and costs Joe a gated approval to remove. | Gate decision 1 below. |
| Rows without proofs accumulate. | Agents add `live` rows only. No new `designed` rows from agents. |
| A test proves nothing: it fails only when a string changes. | The negative control must fail when the mechanism is removed. |
| A reliability rule cannot be tested in CI. | Proof kinds are limited to the three above. |
| A row discloses an open security finding. | Security rows land only in the fix PR. |
| One incident gives a rule that blocks legitimate work. | The row names its source incident and scope. |
| An agent weakens a model to match buggy code. | Gate decision 2 below. |
| A model proves itself, not the code. | A model counts only with a replay test or a conform check. |
| A model never fails, so it proves nothing. | Each model has a witness and at least one broken config that must fail. |
| Large state spaces cost too much. | PR CI runs small bounds. The daily runner (HOME-1382) runs large bounds. |
| A new proof turns PRs already in flight red. | The adding PR fixes all of `main`. Queued PRs rebase as usual. |
| The count of rows looks like success. | Yield is the count of PRs that an invariant proof turned red for a real defect, and of incident types that came back after their row landed. |

Each job stops after four runs with neither an accepted row nor a
reproducer for a real defect. This replaces job 4's criterion in
[scheduled agents](scheduled-agents.md#4-check-state-machines-and-hostile-parsers)
and keeps its four-run breaker. Under Fable's repro gate the connector
counts only a `CONFIRMED_BUG` issue that reaches Done. A `MODEL_ONLY` or
`FALSE_POSITIVE_OR_INTENT` issue never clears the count, so an accepted row
alone does not. A Fable that lands only proofs stops after four runs, and an
operator resets its breaker
([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666),
[reset](../../projects/factory/connector/planner.md)).

## Order

```
Mythos rows in fix PRs ──► Mythos proofs for unproven rows      (now)
Fable job on alerts and deliveries (HOME-1442, HOME-1459)       (now)
   ▲ later inputs: HOME-1382 daily check, HOME-1379 conform, STPA logic
TLA+ rows in INVARIANTS.yaml ──► HOME-1385 registry as a view
```

Mythos starts now because its path works. Joe decided on 2026-12-03 to start
Fable before the daily check of HOME-1382
([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666)).
Fable starts with alerts, failed deliveries and stuck work. The check
failures and conform divergences join its evidence when they exist.

## Gate decisions

Joe accepted these on 2026-12-03 ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-1443#comment-21578)).

1. **Removal of agent-added rows.** For 30 days after an agent-added row
   lands, normal review can change or remove it. After that, the gate in
   `REVIEW.md` applies. A security row stays gated at all times (HOME-1444).
   A row is agent-added when the factory App or a session agent authored the
   PR that added it. Inside the window this rule wins over the tiers below.
2. **Weakening a model or a row.** The need is weighed against the risk:

   | Change | Need signal | Who decides |
   | --- | --- | --- |
   | Fix a model assumption, or tighten an invariant | any | normal review |
   | Weaken or remove a reliability or protocol invariant | red `main`, a stuck queue or a recorded counterexample | an arbiter agent, then Joe can veto |
   | Weaken a security invariant, the gate, or a public exposure (routes, authentication, data boundaries) | any | Joe |

   The arbiter (HOME-1445) is an independent high-effort model. It never
   decides on its own proposal. It must show that the invariant is wrong, not
   the code: a counterexample, a conform divergence or incident evidence. It
   records its reason, and Joe gets a notice with a veto window; a veto
   reverts the change. Changes to the arbiter's own policy stay gated. The
   arbiter loses its authority when Joe's overturn rate rises. HOME-1445
   sets the notice channel, the veto window and the overturn threshold.

   The arbiter runs from the reviewer service, after the service posts the
   head's review result
   ([contract](../../projects/factory/reviewer/review/arbiter.md)). The
   service opens one arbiter session for a head that weakens a model check
   or a protocol row, and records the answer. Its row test is mechanical. A
   row goes to the arbiter only when each of its `mechanism` paths is a
   directory that holds a TLA+ module, or a file in such a directory, at the
   merge base, `docs/THREAT-MODEL.md` does not cite its ID, and none of its
   `mechanism` paths is under the reviewer's `humanGatePaths`. Every other
   row stays with Joe. The arbiter runs in observe mode: the answer changes
   no review result, and the human gate in `REVIEW.md` still holds every
   weakened row
   ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-1438#comment-21666)).

   A row is a security row when `docs/THREAT-MODEL.md` cites its ID, or when
   it guards the gate, merge, review, authentication, credentials or a
   network boundary. When the class is not clear, Joe decides.
3. **Fable's actor.** Fable gets its own broker actor, with a Fable model
   allowlist entry for that actor only (HOME-1442).

This document approves no deployment and changes no gate. The `REVIEW.md`
changes for decisions 1 and 2 use the human gate.

## Stuck-state invariant

Each new model identifies unfinished work and checks a safety invariant
that a factory action advancing that work is enabled. Exempt human waits
with the shared HumanWait predicate in GitHubPR (hold label, round cap
reached or needs-human). Exclude stuttering, unrelated work and external
events from the enabled action. Supply a broken config that violates the
invariant. If the model has no waiting state, explain why in the spec.

For example, `QueuedHeadCanBeRemoved` in
[`GitHubPR.tla`](../../bazel/tla/packs/GitHubPR.tla) checks that any queued
entry can be removed while preserving the head. The
[stale-entry config](../../bazel/tla/packs/selftest/GitHubPR_bug_skip_stale_removal.cfg)
allows removal at the current head, then exposes the stuck entry after a push.
