# GitHub webhook receiver

```mermaid
flowchart LR
    repo[jomcgi-org/homelab repository webhook] --> edge[Cloudflare]
    edge --> hook["POST /webhooks/github · signature required"]
    hook --> db[(factory-db)]
    db --> reviewer[Independent reviewer]
    db --> connector[Connector]
```

## Authenticate before storing

One plain repository webhook on `jomcgi-org/homelab` sends all events with
one secret. Joe chose it over two App webhooks on 2026-12-03
([HOME-1096](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096)).
The 1Password Operator delivers the secret from the `factory-github-webhook`
item (`githubReceiver.webhookItem`) to the receiver. The webhook sends all
events as JSON. The receiver stores `pull_request` (with labels and draft
state), `pull_request_review`, `check_run`, `check_suite`, `status`,
`merge_group` (with the PR number from its queue ref), `push` and
`issue_comment` on PRs, and answers 204 to other signed events without
storing them. Each fact records `received_at`, so consumers can measure the
time from an event's commit to their action. Bound the request body to 25 MiB while reading,
including chunked requests. Before parsing JSON, compute HMAC-SHA256 over
the exact request body bytes and compare the digest in constant time with
the hex digest in `X-Hub-Signature-256` (required prefix `sha256=`).
Validate the allowed repository and the event shape. Repository webhooks
send no installation, so the receiver does not check one. Require a valid delivery GUID in `X-GitHub-Delivery`.
Return empty responses with fixed status codes (413 for oversize, 401 for
signature failure, 400 for malformed input, 503 for storage failure).
GitHub does not retry a failed delivery, and each CI run sends a burst of
check and status events. Each pod bounds the request bytes it holds (64 MiB),
not the request count, and a request waits up to 5 s for room before 503.
The receiver is stateless and receipts are idempotent, so it scales out: an
HPA keeps 2 to 6 replicas on CPU, and a PodDisruptionBudget keeps one up
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096#comment-21505)).
Keep payloads, private issue text, signatures and internal errors out of
public responses and PR comments. Store only the fields consumers need.

## State and wakeups

In one PostgreSQL transaction insert a receipt unique on the delivery GUID
(the `app` column holds the constant 0), update the affected state and signal its consumers. A receipt conflict
is a successful no-op. Acknowledge with 204 after commit. Failure rolls back
the receipt with the state so a redelivery can succeed. A redelivery or a
second event about the same change can arrive with a new GUID, so upserts
also use GitHub object keys.

- Key a PR by (repository ID, PR number). `pull_request` records lifecycle,
  base and current head SHA. Key head facts by (repository ID, full SHA).
  `pull_request_review` records review ID, state and reviewed commit under
  the PR. Apply a review to the head it covered.
- Under the head key, upsert `check_run` and `check_suite` by their respective
  IDs and `status` by (context, creator login, read from the webhook `sender`), retaining the latest status ID
  per pair so consumers can select the trusted creator. `merge_group`
  tracks the queue's synthetic head and its lifecycle separately from PR heads.
  For `push` to `refs/heads/main`, advance the stored ref only when its
  current SHA matches the delivery's before SHA. Reconcile gaps from GitHub.
- Serialize updates per object. Compare source versions or update times before
  replacing facts. Ignore older versions and identical repeats. On ambiguous
  ordering, mark the object for a GitHub refresh before acting. A delayed
  check on a superseded SHA updates only that SHA's facts.
- Advance a durable change version only for a state transition. Use transactional
  PostgreSQL NOTIFY so wakeups become visible after commit. Each consumer reads
  changed rows against its own checkpoint, rechecks the current head and existing
  gates, and advances its checkpoint after idempotent processing. On restart
  or a missed signal, replay from the checkpoint. The receiver has no review
  or enqueue authority. See [Merge authority](../ARCHITECTURE.md#merge-authority).

## Reviewer wakeups

With `reviewer.githubStateWakeups`, the reviewer LISTENs on `github_state`
and reads facts above its row in `github_consumer_checkpoint`. Joe chose
webhook-native GitHub interactions on 2026-12-03
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096#comment-21500)).

```mermaid
flowchart LR
    n[NOTIFY github_state] --> d[wait 250 ms for the burst]
    d --> f[read facts above checkpoint]
    f --> m{map to PRs}
    m -->|PR numbers, head SHAs| t[focused tick: reread only those PRs]
    m -->|merge group with no PR| r[full reconcile]
    t --> c[save checkpoint]
    t -->|a PR unread| u[retry it from memory every 30 s]
    r --> c
    p[poll interval] --> r
    s[review slot frees] --> t
```

A fact is a hint, not state: the focused tick rereads each named PR from
GitHub and applies the existing gates, so a stale or repeated fact costs one
read and acts on nothing old. The reviewer's own check runs and comments do
not wake it. A focused tick lists the open PRs, for shared heads, but reads
no other PR's review state, and other PRs' merge groups get no conclusion
until their own fact or the next reconcile. When a review ends, a focused
tick on that head and on heads that waited for a slot enqueues the pass or
starts the next review. The checkpoint moves after each batch; a PR that a
pass could not read waits in memory for a retry every 30 s, so one
unreadable PR never hides newer facts. The reconcile runs at start and
every `reviewer.intervals.poll`; it repairs missed deliveries and covers
unread PRs after a restart. A full pass over 100+ open PRs takes minutes,
and the engine runs one pass at a time, so the reconcile rereads the open
PRs in chunks of 10, newest first, and handles new facts between chunks. Every sixth
reconcile is one full pass, which also refreshes the queue snapshot. GitHub's merge queue read can lag
a `merge_group` event, so the group's PR gets two more focused ticks 15 s
and 45 s later. One reviewer replica consumes facts; its engine state is
in memory ([HOME-1435](https://factory-plan.jomcgi.dev/factory/issue/HOME-1435)
tracks sharing work across replicas).

## Connector wakeups

With `connector.githubStateWakeups`, a NOTIFY on `github_state` starts a
connector tick at once (after 250 ms for the rest of a burst). The tick's
first GitHub phase reads facts above the `connector` row in
`github_consumer_checkpoint`. In one transaction it makes each open owned
PR that a fact names due for its delivery and human-gate polls, and moves
the checkpoint. PR, review, comment and merge group facts name a PR by
number; check and status facts name its head or merge group SHA. The polls
then read GitHub and apply the existing gates in the same tick, so a fact
schedules work and never acts by itself. `connector.intervals.reviewPoll`
stays as the reconcile for missed deliveries. The connector stays a
single writer; [HOME-1435](https://factory-plan.jomcgi.dev/factory/issue/HOME-1435)
tracks consumers that share work across replicas.

## Routing and recovery

Stage through GitOps under the [repository boundaries](../../../AGENTS.md#boundaries).
Provision the database schema, scoped roles and the signing secret first.
Deploy the receiver with network policy allowing ingress from the edge proxy
and database access from the receiver. Verify signed, duplicate and invalid
deliveries internally. The [platform edge policy](../../home-cluster/platform/REVIEW.md)
requires Authentik except on routes Joe names. On 2026-12-03 Joe approved
this route as one
([HOME-1096](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096)):
`https://github-hooks.jomcgi.dev/webhooks/github` has no Authentik. The edge
admits only POST to that exact path from GitHub's `hooks` ranges
(`https://api.github.com/meta`), and the receiver still requires a valid HMAC
signature. Other methods and paths answer 404; callers outside GitHub's ranges
get 403 ([route and policy](../../home-cluster/platform/edge/chart/templates/github-hooks-route.yaml)).
Compare stored facts with GitHub,
then enable consumer wakeups. Both consumers reconcile active PRs, heads,
queue groups and main against GitHub roughly every 10 minutes to repair
missed deliveries. To roll back, restore polling, disable the repository
webhook and remove the route before withdrawing the receiver. Receipts and projected
state remain in factory-db for inspection.
