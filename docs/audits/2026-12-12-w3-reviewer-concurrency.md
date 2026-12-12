# Where a reviewer waits

A free review slot does not guarantee prompt dispatch. The reviewer discovers work and writes its initial check before a goroutine starts the review. This audit traces the source at main revision `9fc68ace`. The ranks describe the scope of a possible delay. Production latency and frequency remain unmeasured.

```mermaid
sequenceDiagram
    participant S as Scan
    participant G as GitHub
    participant W as Review worker
    participant K as kagent
    S->>G: Read candidate and required checks
    Note over S: Reserve slot for binding and head
    S->>G: Create check for new review
    S->>W: Start review
    W->>K: Send message
    W->>K: Poll recorded task
    W-->>S: Release slot on exit
```

## High priority: bound delays before dispatch

In polling mode, `Engine.Run` calls `Tick` before reading its ticker. A slow tick delays the next scan. Within a tick, the engine visits bindings in order. Required-check reads in `begin` run on that same path, even before the slot check. Increasing worker concurrency cannot shorten those reads. [Run][run], [tick][tick], [begin][begin]

The event-driven path handles urgent replies differently. In `consume`, a reply cancels the active scan and waits for its goroutine before starting focused work. Other notifications coalesce. The wait preserves serial access to scan state. Its duration depends on how quickly the current operation observes cancellation. Workers use the service context so an interrupted scan can leave a review running. [consume][wake], [ScanContext and workerContext][contexts]

Most reconciliations already process PRs in chunks and drain facts between chunks. Periodic full passes still visit every binding. [Reconciliation loop][chunks]

Measure scan time by binding. If full passes delay later bindings, split discovery while retaining a complete snapshot at the end. Smaller batches increase bookkeeping and require preserving incomplete snapshots. Check with two bindings and a fake GitHub read that blocks until cancellation. Deliver a reply during the first read. Assert that focused work runs next, the existing worker survives, and reconciliation eventually visits the second binding.

## Medium priority: distinguish a call deadline from an attempt deadline

The reviewer constructs `A2A` without an HTTP override. Its default client gives SendMessage and GetTask 60 seconds per request. CancelTask adds a 15-second context deadline. The separate session client gives reads 30 seconds and reverts or deletes 150 seconds. [Client construction][clients], [A2A constants][constants], [callProjected][http], [CancelTask][cancel], [session RPC deadlines][session]

The engine defaults an attempt to 45 minutes. It passes the worker context to Send and GetTask, records Sent after Send returns, and checks elapsed time in the loop. A poll started near expiry can therefore finish after the nominal deadline. Unsettled session cleanup also has its own path before dispatch. [New][defaults], [review dispatch][dispatch], [task read][read], [attempt expiry][expiry], [cleanup handoff][cleanup]

Give status reads the smaller of their call budget and the remaining attempt time. Keep cleanup on its own bounded context. This shortens slot occupancy near expiry but can discard a late terminal response. Test with a fake clock and a blocked final read. Check the recorded task identity before retrying, and verify that an unresolved session cannot dispatch a replacement.

## Medium priority: account for reservations during GitHub writes

Under one mutex, `begin` checks the binding and head for duplicates, checks the global concurrency limit, then inserts the reservation. It releases the mutex before GitHub I/O. A slow initial check write occupies a slot and stalls discovery. Create and recovery-update failures explicitly release state. Once the worker starts, deferred cleanup calls `done`. That method removes the key, updates the gauge, records the freed head and sends a nonblocking notification. [Reservation][reserve], [write and worker launch][launch], [done and Freed][done]

Retain the reservation across the write to prevent duplicate starts. Measure reservation-to-worker time separately from review duration before moving writes into workers. Moving them would let scans progress, but would require handling concurrent write failures and partial queue updates. With capacity one, block the initial write, then fail it. Check that the gauge returns to zero and the next eligible head can start. Repeat with a recovery update failure.

## Low priority: keep GitHub retries specific to the failure

The reviewer configures broker tokens and an ETag cache. Its GitHub HTTP client defaults to 30 seconds per exchange. Token retrieval has a separate 30-second HTTP timeout on a cache miss. Neither interval bounds a whole scan. [Client construction][clients], [Client.once][once], [BrokerTokens fetch][token]

`Client.send` invalidates the repository token and tries once more after a 401. A 403 takes this path only when the caller enables retryForbidden. Each attempt repeats the rate-limit check and any caller guard. A transport error or 5xx returns to the caller. The reviewer leaves RateLimit unset, so the shared client's nil check allows the request. [Client.send][send], [RateLimit.check][limit]

Exercise these boundaries before adding retries. A delayed retry could recover a transient read but spend another request while later candidates wait. Replaying a write after a lost response could duplicate a successful operation. Script a 401 followed by success and assert two guard calls and one invalidation. Repeat with an ordinary 403 and a 503 and assert one request each. Drop the response after accepting a write and assert that the client sends it once.

[run]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L571-L586
[tick]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L668-L710
[begin]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L1781-L1800
[wake]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/cmd/reviewer/wake.go#L271-L325
[contexts]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L650-L667
[clients]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/cmd/reviewer/main.go#L168-L191
[constants]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/kagent/a2a.go#L225-L243
[http]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/kagent/a2a.go#L313-L352
[cancel]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/kagent/a2a.go#L485-L493
[session]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/kagent/session.go#L126-L175
[defaults]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L485-L498
[dispatch]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L2502-L2516
[read]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L2548-L2561
[expiry]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L2713-L2729
[cleanup]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L2470-L2499
[reserve]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L1832-L1865
[launch]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L1891-L1960
[done]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/review/engine.go#L1401-L1433
[once]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/github/client.go#L484-L535
[token]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/github/tokens.go#L115-L131
[send]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/github/client.go#L463-L482
[limit]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/connector/github/rate_limit.go#L21-L37
[chunks]: https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/reviewer/cmd/reviewer/wake.go#L377-L427
