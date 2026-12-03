# Broker operations and factory identities

## Git credentials

Both brokers check the mounted App ID against the configured ID before minting.
The author broker rotates the coder's repository token in its binding namespace.
The review broker rotates the reviewer's and planner's read-only git credentials.
These Secret writes use the same binding list as the admission policy. RBAC can
restrict updates by Secret name, but a create permission covers the resource
type. Admission checks the broker identity, target namespace, Secret name and
type on writes. [Admission policy](../chart/templates/broker-admission.yaml)

The reviewer dispatcher obtains its installation token through
`/github/reviewer-token`. PR comment operations use `/github/reviewer-comments`
so the comment credential stays inside the review broker. Deploy values enable
`commentContentsWrite` for resolving threads. The reviewer and planner actors
receive only the git credential. [Review broker](../chart/templates/review-broker.yaml)
and [deployment values](../deploy/values.yaml)

## Model access and task pins

The author broker reuses the Codex
OAuth code in `projects/shared/go/tokenbroker`, with the grant Secret prefix
(`factory-broker-grant-`), metric prefix (`factory_broker_`) and refresh
window configured per consumer. No Lease: grant
writes are newer-only and a `refresh_token_reused` answer rereads the Secret
and retries once, using a newer durable grant when available. Repeated reuse
stops further provider calls for that token and exposes `refresh_blocked` in
the grant state metric and admin responses. Valid cached access tokens remain
usable. The operator can await a pending writer or complete a new device login
if the replacement was lost. Storage reads cannot distinguish a lost rotation
from a successful rotation whose writes keep failing, so elapsed time never
promotes this state to `login_required`. Relay failures remain recoverable 503s
without causing the connector to persist a credential block. A newer stored
grant with a different refresh token or a completed device login clears the
reuse state, even after a prolonged persistence failure.

The Codex and Claude relays authenticate the actor before using the provider
credential. For a task pin, the author broker instead forwards the actor token
to the dispatcher selected by namespace. The dispatcher verifies the token
again and looks up the main commit recorded for the actor's active task.
[Actor verification and owner lookup](../taskpin/http.go)

### Factory front page

`factory.jomcgi.dev` shows Needs you, In flight, Shipped recently, then the
tool links (#7959). The connector serves `GET /status` on port 8082, separate
from metrics. Needs you lists Joe's tasks: open (backlog, unstarted or started,
not archived) issues assigned to `@joe` with no delegate, such as HOME-20 to
HOME-23. Agents never pick these up; delegating one is an explicit handoff, and
the page's reads start no runs. Joe's member ID comes from each bound project's
scaffold on every refresh. In flight is the store's active, blocked, review and
merging work items, and Shipped recently its ten latest merges. One itsaplan
list per project reads the 500 latest updated titles, including archived
issues. These list reads run alongside GitHub with a two-second deadline.
The connector looks up displayed issues outside a returned list by ID.
Concurrent GitHub batches across bindings read checks, the reviewer check
(or review decision) and queue state. No issue bodies, check output,
transcripts or tokens enter the response.

The itsaplan contract is pinned to v1.10.0 commit `6c7c2fe2`: the
[project route](https://github.com/croffasia/itsaplan/blob/6c7c2fe2cb9d810d29c68e054de25876b47434f8/apps/api/src/modules/projects/index.ts#L143)
returns assignees with `userId`, nullable `username` and `kind`, and the
[issue listing](https://github.com/croffasia/itsaplan/blob/6c7c2fe2cb9d810d29c68e054de25876b47434f8/apps/api/src/modules/issues/index.ts#L462)
filters by `assigneeUserId` (at most 500) but not by a null delegate, which the
connector checks. Without a member `joe`, `needsYou` is null and only Needs you
shows as unavailable. On 2026-11-16 HOME's assignees included `joe` (`member`).

Needs you entries with a valid `## Choices` section carry a `choices` array
of labels in display order. The first is recommended. The parser follows
CommonMark fenced code, indented code and HTML block starts, and it rejects
choice lines that do not start at column 0. A section that CommonMark still
renders differently from a flat top-level numbered list, such as a tag line
right after a thematic break or setext underline, is a known gap that
HOME-644 owns
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-439#comment-7511)). On the same port,
`POST /decide` accepts `{"key":"HOME-42","choice":1}` with a one-based choice
number. Send the status item's `choiceRevision` in double quotes in the
`If-Match` header. An edited or reordered list returns 409. This endpoint
is staged. HOME-440 wires the front page and HOME-441 wires the Discord bridge,
including their token mounts and submission clients. Both callers require
projected ServiceAccount tokens with audience `factory-decide` and subjects
`system:serviceaccount:factory-landing:factory-landing` and
`system:serviceaccount:factory-discord:discord-bridge`. The connector reads
the current choices and the previous delegate, signs in as `joesessions`,
comments and restores the delegate. A successful pick returns 204.

**Why the revision check has a gap.** itsaplan comment and PATCH writes take
no revision precondition. The connector reads the issue again right before
each write, and a pick from an edited list replaces an older decision comment.
An edit that lands between that read and the write can still apply a pick to
the edited list. Joe accepted this gap
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-439#comment-7031)).

Status polling starts after writer acquisition. Every request, retries
included, checks the writer epoch, commits a `status_read` attempt, checks the
epoch again and only then reads with `X-Request-ID`. If an epoch check or the
journal write fails, nothing is sent. The message ID hashes method, URL and
query; retries and takeover keep it and count attempts. HTTP/1 without
connection reuse prevents unjournaled retries. TLS offers only `http/1.1`:
when the client also offered `h2`, GitHub chose HTTP/2 and closed each
HTTP/1.1 read, so `/status` returned 503 from its rollout in #7973 until
HOME-317. Writer loss cancels status and dispatch together.

A GraphQL query reads at most 25 PRs (75 connections, one
[point](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#predicting-the-point-value-of-a-query)),
at most four per refresh with one auth retry each: at most 960 of the
5,000 points per hour. An over-budget refresh fails closed. The snapshot
refreshes every 30 seconds (20-second deadline, eight concurrent reads, at
most 100 live items and ten merges) and expires after 30 seconds. Above 100
live items, it shows the latest 100 admissions and the exact total. A truncated
upstream listing, a failed refresh or a stopped poller clears it, and
`/status` returns 503. Each failed refresh logs `status refresh failed` with
its stage (`needs_you`, `work_items`, `github_budget`, `github`, `titles` or
`other`) and a timeout flag, but no upstream error text. Visitors trigger no
upstream reads; the credential-free landing server proxies only this snapshot,
with a two-second timeout.

**Why.** The connector already has the store and coordinator read access. The
factory chart owns the connector Service and its ingress policy. The edge's
sign-in and route stay unchanged.

#### Control centre design

Factory-landing opens to Needs you on mobile. Four labelled links switch pages.
Cards stack in one column and open full-width detail. Wider screens can show
the list beside the selected item. [Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-956#comment-13667)

| Page | Data and interaction |
| --- | --- |
| Needs you | HOME assignments and ordered choices from the connector status snapshot. Open the issue or pick a choice from its displayed revision. |
| Now | Active connector work items, PR checks and current sessions. Open private transcript detail for a single coder or reviewer session. |
| Queue | Pending HOME delegations, connector admission state and GitHub merge queue state. Show what each item is waiting for. |
| Health | Connector snapshot age, writer availability and factory service health from monitoring. Show the last successful refresh when a source is unavailable. |

For Now, the proposed connector feed reads redacted kagent session events.
Landing streams them in sequence to the authenticated detail view, resumes
after the last displayed event on reconnect and closes on session completion.
Keep transcript content out of the shared status snapshot.

For every action below, landing must match the edge-authenticated subject to
Joe's configured Authentik subject and check the origin. The connector must
verify the projected token's audience and exact landing subject
`system:serviceaccount:factory-landing:factory-landing`. Tokens stay on the
server. Project a separate single-audience token file for each action. Each
landing handler uses its fixed token file. Each connector endpoint accepts
only its listed audience and rejects tokens for every other action.
Send the revision Joe saw in a quoted `If-Match`. On conflict, refresh
and require a new selection. The [pick proxy](../../factory-landing/server.mjs)
exists today. All other write routes and their audiences below are proposed.

| Action | Connector endpoint | Token audience | Revision and effect |
| --- | --- | --- | --- |
| Pick | `POST /decide` | `factory-decide` | Compare the shown choiceRevision with the current choice list before recording the pick. |
| Steer | `POST /steer` | `factory-steer` | Match the shown work-item revision and active coder session ID. Record the direction on HOME before delivering text only to that coder. |
| Stop | `POST /stop` | `factory-stop` | Match the shown revision and active session ID before recording the request on HOME and stopping that session. A replacement session requires a fresh request. |
| Delegate | `POST /queue/delegate` | `factory-queue-delegate` | Match the HOME issue revision and confirm it is eligible and unclaimed before recording the delegation. |
| Change priority | `POST /queue/priority` | `factory-queue-priority` | Match the pending item's revision before setting its HOME priority. |
| Defer | `POST /queue/defer` | `factory-queue-defer` | Match the pending revision and record the selected earliest admission time. |
| Cancel | `POST /queue/cancel` | `factory-queue-cancel` | Atomically withdraw the identified delegation only if its current revision equals the displayed `If-Match` revision and it is still pending and unclaimed. A changed revision rejects cancellation even while the item remains pending. |
| Retry failed work | `POST /health/retry` | `factory-health-retry` | Match the failed attempt ID and revision, then enqueue one retry. Replaying the request returns the recorded result. |
| Pause admission | `POST /health/pause` | `factory-health-pause` | Match the admission-state revision before pausing new admissions. Let running work finish. |
| Resume admission | `POST /health/resume` | `factory-health-resume` | Match the paused admission-state revision before admitting eligible work again. |

On Queue, show the available actions on each pending item. On Health, link a
failed attempt to its diagnostics and present Retry only when the connector
reports it as retryable. Show the admission control beside its current state.
Confirm cancellation and admission changes with the affected scope visible.
The connector must enforce eligibility at write time and audit the operator,
target, revision and result for every accepted mutation.

Each step fits one PR:

1. Build the four read-only pages against the status snapshot, marking unavailable fields.
2. Supply queue and health detail in the connector read model.
3. Add authenticated live transcript detail with cursor recovery.
4. Connect the revision-bound pick flow to Needs you.
5. Add queued steering using the [pinned session-control spike and admission test](https://github.com/jomcgi-org/homelab/blob/9e031385175b4e5b38cf3913f0876a8cf31273a6/projects/factory/connector/session-control.md). A busy coder refuses a second send. Show the direction as queued, bind it to the HOME issue and coder attempt, and deliver it at the next turn boundary with a stable message ID. Expire it on handoff and keep the text out of the review prompt.
6. Add revision-bound stop. Persist stop intent before cancelling the bound task, poll until terminal, then delete the owned session. Keep showing stopping during reconciliation and verify worker capacity after cleanup before claiming the worker is free.
7. Implement Delegate and Change priority end to end. Test each route with its own token, every other action token, the wrong landing subject and a concurrent claim before enabling both controls.
8. Add Defer and Cancel to pending items. Race each against admission. Change priority after displaying Cancel and verify that the stale revision leaves the delegation pending.
9. Add Retry to Health and verify that duplicate clicks create one retry. Reject a queue token on the health route.
10. Add Pause and Resume with a revision check. Verify that stale tabs cannot reverse a newer decision and that resuming admits eligible work.
