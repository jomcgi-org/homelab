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

When a follow-up turn finishes without commits, the connector reads the run
result for a single verdict line. It comments the verdict and run link on
the follow-up. A verified verdict queues a move to Done if the follow-up is
still started and its ownership permits factory delivery. The connector checks
those conditions again before moving the issue, then records the work item as
done. The parent follows the completion checks above.
`partial`, `not activated` and `obsolete` leave the follow-up open. Missing
or ambiguous verdicts retain the usual no-pull-request comment.
