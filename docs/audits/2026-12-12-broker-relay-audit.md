# Factory broker relay audit, 12 December 2026

This audit traces the handlers and shared store at [revision e9241b4](https://github.com/jomcgi-org/homelab/tree/e9241b4dd23b78086727b710edad26fb042f83a2). Severity reflects the consequence in code. The tests below describe acceptance criteria for future fixes.

## High priority: preserve the newest quota observation in memory

Concurrent responses can reach the recorder in a different order from their observation timestamps. `Relay.serve` timestamps the observation before it calls the recorder (`projects/factory/broker/relay/relay.go:395-400`). While the worker is busy, `quotaRecorder.recordAccount` replaces the pending status unconditionally. The worker takes only that last status (`projects/factory/broker/relay/relay.go:885-900,906-927`).

An older allowed reading can therefore displace a newer rejection before either reaches storage. The next admission can miss the quota block. The reverse order can prolong a block. The durable store already compares observation time, receipt time and a deterministic tie breaker in `replaceIfNewer` and `compareRecords` (`projects/shared/go/tokenbroker/quota/quota.go:330-358`). It cannot recover a reading the recorder discarded.

Use the store's ordering when replacing the pending status. Preserve the separate per-account plan updates. Gate the worker in a unit test, enqueue a newer rejection followed by an older allowed reading, then release it. Assert the durable status and timestamp match the rejection.

## Medium priority: let canceled refresh waiters release their slots

`Relay.serve` holds the authenticated subject's slot and a global slot until the handler returns (`projects/factory/broker/relay/relay.go:282-293`). `Relay.init` defaults to eight slots per subject. `acquireActor` and `releaseActor` serialize updates and remove idle subjects (`projects/factory/broker/relay/relay.go:110-144`).

The grant manager calls `RefreshAccessToken` in `projects/factory/broker/grant/manager.go:281,314`. When another call already owns the refresh, the waiter sleeps on a condition variable without checking its context. A canceled waiter retains its capacity until refresh completes. The owner deliberately detaches the refresh from request cancellation so it can persist a rotation (`projects/shared/go/tokenbroker/broker/broker.go:183-218`).

Give each refresh a completion channel and let waiters select on their own context. Keep the owner's persistence context. Block a fake adapter, cancel a second caller and assert it returns before releasing the adapter. Verify one rotation and one saved result.

## Medium priority: give Claude actors independent admission limits

`Claude.serve` checks the actor's model allowlist and quota state before acquiring a shared slot (`projects/factory/broker/relay/claude.go:155-174`). Overlapping work from one authorized subject can occupy the entire Claude pool. Other eligible subjects then receive a busy response. The Codex handler already bounds each subject separately (`projects/factory/broker/relay/relay.go:127-144,282-293`).

Reuse the subject counter for Claude and retain its global limit and body reservation. Test with a small pool and two synthetic identities. Verify the first reaches its subject limit while the second still receives a slot. Check both counters after cancellation.

## Low priority: recognize carriage-return event boundaries

`streamResponse` forwards response bytes while a separate observer inspects them (`projects/factory/broker/relay/relay.go:634-662`). For server-sent events, `tokenObserver.write` searches for LF and trims a preceding CR. It joins data fields and clears overflow at a blank line (`projects/factory/broker/relay/tokens.go:130-183`). A stream using CR alone never takes that line-dispatch path. Clients receive the bytes while the observer can miss completion usage.

Recognize CR as a delimiter and consume one optional following LF across reads. Feed the observer the same completion with LF, CRLF and CR framing. Split each fixture at every byte offset and assert exactly one identical usage callback.
