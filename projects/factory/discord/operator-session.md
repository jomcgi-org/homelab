# Discord operator session

Joe chooses the outcome of a conversation in a dedicated operator session.
Each thread under a configured parent channel (`discord.operator.channels`) is
one session: one kagent session on the `bosun-operator` Agent, kept across
turns. Before assembling any agent input, the Discord bridge checks the
author’s Discord user ID against Joe’s configured ID. It builds context solely
from Joe’s own messages in that session, excluding bot and webhook events,
forwarded messages, reply previews, shared channel history and Bosun’s channel
memory. This session-specific exception to HOME-162 rules 1 and 4 leaves the
public Bosun path unchanged.

```mermaid
flowchart LR
  m["message in the operator server"] --> p{"channel placed?"}
  p -->|no| r["hold; read the parent channel once"] --> p
  p -->|"thread under an operator channel"| j{"Joe's own message?"}
  p -->|"other channel"| pub["public Bosun path"]
  j -->|no| x["drop: no ingest, no turn"]
  j -->|yes| s["thread session: no recall, no retain"]
```

- **Identity.** Joe’s ID is field `operator-user-id` of the bot’s 1Password
  item, mounted as an optional file, so the public repository does not hold
  it. Without the field the operator channels stay closed.
- **Session.** The session’s request ID derives from the thread ID, so a
  restarted bridge finds the same session. A deleted session moves the thread
  to the next generation. A session with no turn gets Joe’s earlier messages
  in the thread, under the same author rules.
- **Model.** The Agent has its own namespace and atespace, which the broker
  admits; the public Bosun atespace stays out. It runs Codex through the
  broker relay at `discord.operator.baseUrl`. The relay serves one grant
  (`broker.grant`) today. The secondary account needs HOME-328’s second
  grant; set `baseUrl` to its relay when it exists.

- **Triage.** Summarize the conversation into a homelab Backlog ticket, leave
  it unassigned and return its link. Filing it ends triage without a worker run.
- **Do it now.** Joe’s explicit request authorizes dispatch without an MFA
  confirmation. Create a trackable issue and put it at the top of the pending
  queue. Reserve at least one execution slot for Discord so ordinary
  `homelab-codex` work cannot consume it. If the reserved worker is busy,
  the urgent request waits for the next available reserved slot. The run
  follows the factory’s usual PR and review path.

One proposed way to reserve capacity is a second itsaplan agent user such as
`homelab-codex-now` in the homelab binding, with connector concurrency one
and one additional Codex worker. The reservation is decided. The identity
and worker layout remain open.

Implementation sequence, one PR per step:

1. Add the operator session to the bridge, bind it to the HOME-328 secondary
   grant and test author filtering across live messages and restored context.
2. Add triage filing and return the issue link. Verify that submitting the
   same Discord event twice creates one Backlog ticket and dispatches zero runs.
3. Select and provision the reserved capacity in the binding and connector.
   Test that a saturated ordinary queue leaves one slot available for Discord.
4. Wire “do it now” to priority dispatch and return the issue link. Exercise
   immediate dispatch, a busy reserved slot and event redelivery end to end.
