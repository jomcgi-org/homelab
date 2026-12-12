# Running a second factory connector or reviewer

A second connector buys failover capacity. A second reviewer can start the same review twice. Keep one active reviewer until a successor can recover an interrupted review without repeating its external effects.

This audit follows the main source at `9fc68acec42b00466b6d09e577a2e3722aad9d8f`. The checks below describe proposed experiments. Failover times and duplicate rates remain unmeasured.

```mermaid
flowchart LR
  GH[GitHub] -->|delivers event| R[Receiver Service]
  R -->|selects pod| P[Receiver]
  P -->|commits receipt and facts| DB[(PostgreSQL)]
  DB -->|notifies listener| C[Connector writer]
  DB -->|notifies each listener| V[Reviewer]
```

## High priority. Elect one reviewer before adding a standby

The [reviewer Deployment](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/chart/templates/reviewer.yaml#L142-L148) specifies one replica and Recreate. That choice trades availability during replacement for exclusive operation during normal rollouts.

In [Engine.begin](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L1832-L1899), each process locks its own map, checks capacity and reserves the binding and head SHA. Two processes can both see an empty map and an absent check. Each can call `createPRCheck` with the same external ID. That ID correlates requests. The creation path has no shared reservation. The configured concurrency limit also applies once per process.

Start with one elected reviewer for all bindings. Give it a separate database lock and generation so it can operate alongside the connector. Gate scans, background workers and checkpoint writes on ownership. Cancel workers on loss. Persist the intended operation before sending a mutation. On takeover, reconcile an uncertain check creation against its head and external ID before issuing another. Election alone cannot withdraw a request already in flight.

This design costs a database session per active leader and leaves standby compute idle. It avoids partitioning shared review capacity. Test two independent engines against one repository fixture. Pause the first after the remote check is created, before its response arrives. Transfer ownership and resume both. Count check creations, review tasks and enqueue calls. Require one review and no enqueue before its gates pass.

## High priority. Preserve the connector's two fences during handover

[Store.TryAcquireWriter](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/store/store.go#L130-L165) takes a session advisory lock on a dedicated connection. Only the winner increments the writer epoch. [Writer.Tx](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/store/store.go#L191-L233) checks that epoch under a row lock on the same session. A competing pod retries acquisition before starting dispatch. The [acquisition loop](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/cmd/connector/main.go#L624-L651) also arranges worker shutdown before release.

The [connector Deployment](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/chart/templates/connector.yaml#L305-L316) already permits temporary overlap with one surge pod and zero unavailable pods. A ready standby can wait for ownership. Two permanent replicas shorten the wait for a replacement pod, but neither doubles dispatch throughput nor removes the shared database dependency.

The writer epoch fences database changes. The work item epoch fences reassignment of individual attempts. [Engine.record](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/dispatch/engine.go#L1912-L1928) persists both identities and a decision-specific message ID alongside the dispatched state. [Engine.sendNext and Engine.issue](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/dispatch/engine.go#L1954-L1994) commit before sending. If acceptance is ambiguous, the connector waits and reconciles. Repeating the message ID after receipt pruning could create another session.

Retain this hold on ambiguous sends. It can delay a run whose request never arrived. Test by dropping a response after remote acceptance, then terminating the writer connection. Require the successor to obtain a higher epoch, reject stale transactions and recover or hold the same attempt. Count remote session creations across both processes. Require one even after the remote receipt expires.

## Medium priority. Keep webhook receipt and work ownership separate

The [receiver autoscaler and Service](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/chart/templates/github-receiver.yaml#L76-L112) support multiple ingress pods. In [store](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/cmd/github-receiver/main.go#L259-L322), receipt insertion conflicts on redelivery. The losing transaction exits before updating facts. A transaction lock serializes version allocation through commit. Changed facts trigger a notification in that transaction.

The [connector listener](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/cmd/connector/main.go#L862-L879) and [reviewer listener](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/cmd/reviewer/wake.go#L602-L622) subscribe to the same channel. PostgreSQL wakes connected subscribers. Selecting one receiver pod does not select one reviewer. [consume](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/cmd/reviewer/wake.go#L159-L177) starts with reconciliation. [pgFacts.checkpoint and pgFacts.save](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/cmd/reviewer/wake.go#L523-L579) read a shared offset and advance it with GREATEST. Two reviewers can read the same offset before either saves it. Monotonic progress prevents regression but grants neither reader exclusive execution.

Keep receiver scaling independent. Let only the elected reviewer advance its offset after processing. Preserve periodic reconciliation for disconnected listeners. This retains the serialized fact write and can delay recovery by a reconciliation interval. Submit one delivery concurrently to two receiver instances. Verify one receipt and one fact transition. Disconnect the reviewer listener during commit, then restart it. Verify discovery of the head and one check creation.

## Low priority. Partition reviews only if capacity requires it

Per-head ownership could exploit both replicas. Use a durable unique claim for each binding and head, with a generation checked on every state transition. Preserve the [head sharing and cancellation rules](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L1363-L1405). Coordinate the global capacity limit separately. A claim per PR would split ownership when two PRs share a head.

Partitioning adds claim recovery, capacity accounting and reconciliation of remote mutations to every worker. Compare it with the single elected reviewer under the same backlog. Measure queue delay and active tasks. Present two PRs with the same head, close one during takeover, and require one surviving review. Adopt partitioning only if the measured capacity gain justifies those additional checks.
