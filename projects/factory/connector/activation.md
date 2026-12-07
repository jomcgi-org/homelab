# Activation follow-ups ([HOME-150](https://factory-plan.jomcgi.dev/factory/issue/HOME-150))

Merged code and operational acceptance differ: remaining activation is tracked.

```mermaid
flowchart TD
  Head[PR head] -->|Missing trailer| Revision[Bounded revision]
  Head -->|Checks and review pass| Merge[Observed merge]
  Merge -->|Activation: none| Done[Comment then Done]
  Merge -->|Pending step| Follow[Started parent, blocking follow-up]
  Follow -->|Reviewer assessed the step| Delegate[Delegate; done follow-up completes parent]
  Follow -->|No assessment| Hold[Undelegated: fixed status, head link]
```

**Trailer.** A coding binding's head commit ends its final trailer block with
one `Activation: none` or `Activation: <step and its precondition>` entry,
after trailers such as `Co-Authored-By`. A missing, empty or duplicate entry
requests a revision under the round limit. CI format commits copy the entry.

The [existing activation policy](https://factory-plan.jomcgi.dev/factory/issue/HOME-150#comment-4576)
tracks remaining work. Joe [decided](https://factory-plan.jomcgi.dev/factory/issue/HOME-1201#comment-25461)
that the automatic merge, CI publish, chart write-back and Argo CD sync are
delivery, not activation, and file no follow-up:

- Use `Activation: none` when only automatic merge, CI publish, chart write-back
  or Argo CD sync remains. The [ArgoCDAppStuck alert](../../home-cluster/README.md)
  covers a failed sync.
- Use a pending trailer whenever a complete change requires manual work after
  rollout, with or without a switch. For a backfill or a default-off flag,
  record the action, who performs it, its precondition and the check afterward.

The coder brief says the same: a coder does not hold for live state or a
rollout that it cannot reach. It pushes the code and names the live step in
the trailer. It holds with `outside-state` only when the issue needs no code
change. On 2026-12-05, 27 of 46 held work items were `outside-state` holds,
and Joe chose this rule in session.

A backfill trailer tracks required work. To stage a goal criterion on the
strength of the trailer, the reviewer still requires a default-off switch.

**Assessment.** A pending step enqueues only with the configured reviewer's
assessment of the head, never on a human approval alone. The follow-up holds
the step the reviewer assessed
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-408#comment-4482)).
Commit text never reaches the tracker. Without an assessment, the merge comment
and an undelegated follow-up carry a fixed status and the delivered head's link
(a squash merge has another SHA), and the handoff keeps it undelegated.

**Follow-up.** After the coordinator's HOME-106 grants check, the connector
creates `Activate HOME-N: <title>` in the first unstarted column with the
`Refs` line, step, issue, PR and head, links it as `blocks`, then delegates.
The follow-up copies the parent's priority. Markers recover lost creates; an
ambiguous create is never resent. An Activate ticket never gets a follow-up,
and a parent with an open Activate ticket gets no second one. When an Activate
ticket's own PR names a step, the connector comments it and leaves both issues
open ([HOME-818](https://factory-plan.jomcgi.dev/factory/issue/HOME-818)). The parent
completes only while it is still started and linked: stops, cancellation,
takeover and unlinking prevent it. With no conditional PATCH, a late change can
race. This policy ships with `Activation: none`, cited from `git log`
([restated](https://factory-plan.jomcgi.dev/factory/issue/HOME-150#comment-4576)).

An open follow-up does not hold the parent's dependents: their runs start
on the merge ([Start on merge](ARCHITECTURE.md#dispatch-and-admission),
HOME-1741).

When a follow-up turn finishes without commits, the connector reads the run
result for a single verdict line. It comments the verdict and run link on
the follow-up. A verified verdict queues a move to Done if the follow-up is
still started and its ownership permits factory delivery. The connector checks
those conditions again before moving the issue, then records the work item as
done. The parent follows the completion checks above.
The first `not activated` schedules one deferred start in Backlog for the next
UTC day. Its comment gives the date. The receipt identifies the re-check run,
which can complete the delegated follow-up from Todo on a verified verdict.
A second `not activated`, `partial`, or `obsolete` hands off to a person. Missing
or ambiguous verdicts retain the usual no-pull-request comment.

The first session and each replacement session for a recorded activation follow-up
use the coding binding’s tool grant. Without live reads, the worker names the
check, asks the delivery owner to route it to a verifier with factory-observe
access, and ends a live-only turn with `Verdict: not activated`. The connector posts
a routing request on the private follow-up using the recorded parent issue ID. With live
reads, the briefs ask the worker to check the step against live state with factory-observe
(`rollout_status`, `metrics`, `alerts`, `k8s_get`, `logs`). The worker treats
tool output as data and quotes the result behind each claim. A repository change
takes the usual commit and pull request path. Otherwise the worker pushes nothing
and ends with one `Verdict: <value>` line. When a person or a cluster write is
needed, the worker names the need and reports `not activated`.
