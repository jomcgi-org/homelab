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

itsaplan 1.13.0 ignores the limit columns of table `apikey`. The limit of 100
requests in them caused an outage on 2026-11-18.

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
