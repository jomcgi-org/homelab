# Run provenance

Refs HOME-245. The connector database records the inputs of each new coder,
rework and reviewer run before dispatch. The six columns on `run` are `model`,
`reasoning_effort`, `arm`, `base_sha`, `prompt_hash` and `task_class`.

```mermaid
flowchart LR
    Chart[Agent and broker settings] --> C[Connector]
    Chart --> R[Reviewer]
    Issue[Issue labels] --> C
    Issue --> R
    C --> DB[(Connector Postgres)]
    R --> B[Broker: authenticated reviewer endpoint]
    B --> DB
    C --> K[kagent]
    R --> K
```

The connector seeds weighted coder assignment with the issue key and stores the
assignment in `work_item.first_arm`. Weight zero closes an arm to new items.
Each coder Agent shares the binding's guidance and harness. Its ModelConfig
selects the model and the broker endpoint for its effort. The default binding
has one control arm and uses the broker's default effort. The reviewer uses its
own fixed Agent.

On the third review round that is not a CI fix, or on the second CI fix round,
a trial item starts a fresh control session on its existing work branch. The
two thresholds count separately. For outcome attribution, group
work items by `first_arm` and count `escalated`. Join accepted delivery attempts through their run
to see the arm that actually handled each round.

HOME-575 uses option (a). Before dispatch with current binding settings, the dispatcher waits for the Agent to report the current generation reconciled, matching desired and successful revisions, and the expected inline system prompt. It sends to a session pinned to that verified revision. Coder continuations with a saved runtime use their original session receipt.

A session without an earlier snapshot can use current settings only if kagent
confirms its pinned revision is still current. Otherwise the connector records
a recovery hold. The existing operator fencing attestation permits a fresh
session with verified provenance; no retry guesses the old model.

For a new coder branch, `base_sha` is the resolved base branch commit. For an
existing work branch, including rework, it is the resolved work branch commit.
If a verified coder session retries before publishing its branch, it uses the
starting commit from that session's first accepted receipt. A missing branch
cannot move the retry onto a newer main commit; other read errors still hold it.
The task tells the coder to start its worktree at that exact commit. Reviewer
records use the base commit from which the service reads guidance; the PR head
under review is also present in the reviewer message ID. Goal checks use the exact PR head
that their read-only checkout inspects.

`prompt_hash` is lowercase SHA-256 of the rendered Agent system prompt, one NUL
byte, and the exact rendered task text. It includes issue context and revision
feedback, so it identifies the complete input, not just a template filename.
Each coder attempt stores its rendered text and six provenance values. Resends
after a connector restart check the runtime again. A changed runtime retires a
definitively unaccepted attempt and records a new message and receipt. The old
attempt remains readable. An ambiguous send is reconciled without replacement.
Run columns describe the first execution: only a run whose attempts were all
definitively unaccepted can replace its proposed snapshot. Engineering retries
retain their own attempt receipts. Rework has a separate run and snapshot.

`task_class` is a sorted JSON array of the issue label names, or `unclassified`
when there are no labels or no linked issue. Multiple labels remain distinct.
A missing label definition prevents dispatch until the read succeeds. Neither
model output nor PR labels classify the task.

The migration leaves every historical row null, including runs already admitted
when it applies. New claims may also be null while waiting for their first
send. Only provenance-aware coder run creators opt in. A run created during
rollback by a pre-provenance connector stays legacy across retries. Its retries
can record attempt receipts, but never a first-execution receipt for the run.
When upgrading from the former opt-out schema, existing runs without a
snapshot also stay legacy because their creator cannot be identified.

Reviewer tasks, including goal checks, use `origin = 'reviewer'`. Their rows
have connector state `closed` and reason `tracked_externally`: the reviewer
service owns execution and the GitHub check owns its outcome. This state does
not mean a review finished or passed. The broker authenticates the reviewer
ServiceAccount and checks the repository binding. Its existing accounting role
can call only the append function, with no direct table or sequence access.
The message ID deduplicates retries. Conflicting provenance for the same ID
fails instead of replacing the earlier record. A reviewer quota retry finalizes
its `/quota-N` suffix before writing its receipt, so the new task can record
changed inputs without overwriting the previous task's receipt.
Goal checks persist a lookup from the stable prompt MAC to a dispatch on the
reviewer's private audit volume. Each dispatch has a retry-stable nonce, a MAC
of all receipt inputs, and its own session, prepared before the first send.
The session request is idempotent. Preparing a session does not send a task.

```mermaid
stateDiagram-v2
    [*] --> Prepared: save message and receipt
    Prepared --> Prepared: recheck inputs and prepare isolated session
    Prepared --> Issued: persist possible acceptance before Send
    Issued --> Prepared: definitive refusal
    Issued --> Accepted: response or read matching task in own session
    Issued --> Issued: missing or unreadable task holds the check
    Accepted --> [*]: save reply, remove lookup, delete session
```

A prepared dispatch rechecks all receipt inputs before each send. Changed
inputs get a new message ID and session; the earlier receipt stays immutable.
An issued dispatch is never recovered by sending again. Recovery reads its
known task, or lists only its isolated session and verifies the opening message
ID. An unrelated task's history cannot block the check. A late accepted task
keeps its original receipt even after runtime or label changes.

Legacy indexes with a task ID remain readable. An index without a task ID or
session, or an issued session with no visible matching task, holds the check:
absence cannot prove that an earlier request did not execute. Lookups retain
the audit volume's 14-day expiry and are removed after the reply is saved,
before session deletion.

## Implementation evidence

| Requirement | Write path and regression coverage |
| --- | --- |
| Six values for coder and rework dispatch | `dispatch.prepareProvenance` and `store.RecordProvenance` write the run and attempt before `MarkIssued`; `TestCoderAndReworkRunProvenance` exercises dispatch. |
| Six values for reviewer dispatch | `review.recordProvenance` and `goalCall` require the broker receipt before sending; `TestReviewerMessageRecordsProvenanceBeforeDispatch` and `TestGoalReviewRequiresProvenanceBeforeSending` cover both task types. |
| Historical nulls and new database columns | `20261119040000_run_provenance.sql` adds nullable fields without a backfill; `TestProvenanceMigrationLeavesHistoricalRunsNull` applies the migration to an existing row. |
| Immutable reviewer receipts | The migration's `record_reviewer_run` function writes all six values; `TestReviewerProvenanceIsAppendOnlyAndIdempotent` reads them back and rejects conflicting input. |
| Reviewer quota retries | `TestReviewerQuotaRetryRecordsSentMessage` checks the receipt against the accepted message after a restart, with unchanged and changed runtime settings. |
| Coder failure before its first push | `TestCoderProvenanceRetryBeforeFirstPush` checks the session's recorded SHA after main advances, current effort with pinned session runtime, and holds on 403/503 reads. |

A retry's changed effort is read from its delivery attempt, not the run row,
and the coder's actual start commit is not verified yet.
[Joe deferred both](https://factory-plan.jomcgi.dev/factory/issue/HOME-245#comment-4034).

## Rollout verification

After the connector migration and updated services roll out, select one new
coder receipt and one new reviewer receipt. Confirm the reviewer message was
accepted by kagent in the reviewer service logs. This query must show six
non-empty inputs for each selected execution. For coder attempts, a null actual start means the connector has no successful checkout probe for the assigned branch. The connector reads the SHA from the matching shell command result in the task artifacts.

```sql
SELECT r.id, r.origin, r.trigger, r.issue_key, a.model, a.reasoning_effort, a.arm,
       a.base_sha, a.prompt_hash, a.task_class, a.id AS attempt_id,
       a.actual_start_sha, a.start_mismatch
FROM delivery_attempt a JOIN run r ON r.id = a.run_id
WHERE a.task_id IS NOT NULL AND a.model IS NOT NULL
UNION ALL
SELECT id, origin, trigger, issue_key, model, reasoning_effort, arm,
       base_sha, prompt_hash, task_class, NULL, NULL, NULL
FROM run WHERE origin = 'reviewer' AND model IS NOT NULL
ORDER BY id DESC, attempt_id DESC
LIMIT 20;
```

Also confirm that rows admitted before the migration still have null values.
The local PostgreSQL tests cover the migration and write paths. Live rollout
verification needs the deployed services and is a separate acceptance step.

### Activating and rolling back the Homelab trial

The first release ships arm support with one active control. HOME-444
defines one arm for each Codex setting on the cost-quality frontier: Sol
medium, Sol high, Astra medium, Astra high and Astra xhigh (control). The trial
arms have weight 0, so all new work goes to control. The complexity router
(HOME-811) assigns the trial arms by a rating of each item
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-444#comment-11016)). The arms stay
staged in `chart/files/coder-trial-values.yaml` until HOME-811 ships. The
Homelab coder pool scales to zero, and the chart refuses that with any
non-control arm. Once the deployment pin supports complexity routing and the coder pool minimum
is at least one, copy the staged arms and complexity map into both Homelab values files. The
scoped chart tests render this overlay.

To stop the trial, remove the binding’s `complexityMap` from both values files,
set every trial weight to zero, and retain their definitions
on the arm-capable release. New work goes to control. Assigned work continues
with its Agent, ModelConfig and broker effort endpoint. Trial resources carry
ArgoCD prune protection. Keep the compatible connector and broker running
while sessions are draining. Before considering a pre-support pin, stop new
admissions and let in-flight sends settle. Check every coder session, including
original control assignments, escalations, and replaced sessions awaiting
deletion. The connector does not store the relay URL on the attempt, so this
check conservatively includes sessions created before arm activation.

```sql
SELECT issue_key, first_arm, escalated, state, session_id FROM work_item
WHERE session_id IS NOT NULL
   OR (first_arm <> 'control' AND NOT escalated);

SELECT DISTINCT w.issue_key, a.kagent_namespace, a.context_id, a.state
FROM delivery_attempt a
JOIN run r ON r.id = a.run_id
JOIN work_item w ON w.id = r.work_item_id
WHERE a.state IN ('sending', 'ambiguous', 'accepted')
   OR (a.context_id IS NOT NULL AND NOT EXISTS (
       SELECT 1 FROM session_deletion d
       WHERE d.context_id = a.context_id AND d.confirmed_at IS NOT NULL));
```

Keep the zero-weight definitions available for completed items that may reopen.
For rollback of the activation, the support release without a complexity map and with zero trial weights is
the rollback target. A release predating arm support cannot serve the pinned
effort endpoints of existing sessions. Retain the support release if such
sessions or resumable trial assignments exist.

After activation, use accepted coder attempts to verify coverage. Each row
must have at least one run on the released configuration. Supply the rollout
timestamp as the psql variable `rollout`.

```sql
WITH arms(name) AS (VALUES ('control'), ('sol-medium'), ('sol-high'),
  ('astra-medium'), ('astra-high'))
SELECT arms.name, count(DISTINCT r.id) AS coder_runs
FROM arms
LEFT JOIN delivery_attempt a ON a.arm = arms.name AND a.task_id IS NOT NULL
  AND a.created_at >= :'rollout'::timestamptz
LEFT JOIN run r ON r.id = a.run_id AND r.origin IN ('itsaplan', 'connector')
GROUP BY arms.name ORDER BY arms.name;
```
