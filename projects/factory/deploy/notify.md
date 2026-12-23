# Agent notifications

Bosun's Discord bridge accepts `POST /notify` and posts one message in a
Discord channel. No program sends a notification now. Only the v1 connector had
code to send one, and this path was never on. `author-apply` has the token and
the network route, but no code that posts.

- **Caller.** The bridge checks the ServiceAccount token (audience
  `bosun-notify`) with a Kubernetes `TokenReview`. It admits only
  `author-apply` in namespace `factory`
  ([values](../../bosun/deploy/values.yaml)).
- **Channel.** `bridge.policy.notificationChannels` in the values of Bosun maps
  a name, such as `homelab`, to a Discord channel ID. The map is empty, so the
  bridge answers 403 to each request.
- **Fields.** A request holds `Channel`, `Level` (`info`, `warn` or `error`)
  and `Text` with `Key`, `Title` and an optional `Status`, `Count` and `Link`.
  Titles, states and links come from a fixed vocabulary
  ([`client.go`](../connector/notify/client.go)). Only the daily report
  (`Delivery`) takes free words: a project name and an outcome of at most 180
  bytes. A post mentions nobody.
- **Once a day.** Each post ends with a `ref` line, which is a hash of the
  channel and the key. The bridge first reads the messages of the UTC day, at
  most 1,000, and skips a key that it already posted. So a restart of the
  caller or of the bridge repeats no post.
- **Discord permissions.** Bosun needs View Channel and Read Message History in
  the channel. If the bridge cannot read the history, it answers 502, and the
  caller tries again.

To use this path, add the code that posts to `author-apply` and the channel ID
to the values of Bosun.

## HOME-385 rollout verification

itsaplan counts the requests of each API key in the memory of its API process.
After 1,200 requests in a minute it answers 429. Database `itsaplan` can hold
another limit, and no row means 1,200:

```sql
SELECT value FROM app_setting WHERE key = 'apiKeys';
```

The Sync hook of the factory chart still writes 1,000 requests in 1,000 ms to
table `apikey` ([`itsaplan-jobs.yaml`](../chart/templates/itsaplan-jobs.yaml)),
but itsaplan 1.13.0 ignores it. The upstream limit of 100 caused an outage on
2026-11-18.

## Alerts of the v1 connector

The next four alerts read metrics of the connector, so they cannot fire now
([HOME-2513](https://factory-plan.jomcgi.dev/factory/issue/HOME-2513)). Each
entry names the part of factory v2 that does the same work.

### FactoryConnectorStalled

No run started, although the queue had work. In v2 the pass
`itsaplan-reconcile` starts the runs
([ScheduledPassWorkflow](../v2-architecture.md#scheduledpassworkflow)).

### FactoryUnresolvedPRCreate

GitHub did not answer whether it opened a PR. In v2 `author-apply` opens the PR
([WorkItemWorkflow](../v2-architecture.md#workitemworkflow)).

### FactoryIdleRoundsParked

More than three revision rounds ended without a push in one hour. In v2
`author-apply` pushes, and a coder turn has no push credential
([WorkItemWorkflow](../v2-architecture.md#workitemworkflow)).

### FactoryMergeQueueNeedsPerson

A PR left the merge queue, and no automatic step remained. In v2 the delivery
step handles a removal
([WorkItemWorkflow](../v2-architecture.md#workitemworkflow)).

## BosunDiscordGatewayDisconnected

Check the bridge target on the Targets page of Prometheus. Then read the logs of
the bridge pod in namespace `factory-discord`. Repeated errors for the gateway
URL point to the access to the Discord API. For connection errors, check the
outbound WebSocket access of the bridge and the Discord status page. The bridge
tries again by itself. A READY or RESUMED event sets the gauge to 1 again.

## BosunDiscordBridgeMissing

Check the pod status and the events in namespace `factory-discord`. If the
bridge restarts, read the logs of the previous container for a fatal gateway
close code. If the pod runs, look for discovery and scrape errors of the bridge
target on the Targets page of Prometheus.
