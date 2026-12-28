# Late usage converts a hold into a charge

Two [broker](../../control/lib/mesh/meter/broker.ex) pods race for one
signed `jti` with a two-unit cap. The model checks one reservation,
two one-unit attempts and one prepaid subject path. Either the tenant
or the customer can limit the grant.

```mermaid
sequenceDiagram
    participant Broker
    participant Ledger
    participant Outbox
    participant Provider
    Broker->>Ledger: Reserve against both prefixes and the claim
    Broker->>Ledger: Settle the authorization watermark
    Broker->>Outbox: Record attempt before dispatch
    Broker->>Provider: Dispatch
    Broker->>Ledger: Drain with unresolved attempt IDs
    Ledger->>Ledger: Fence the reservation
    Provider-->>Broker: Return measured usage
    Broker->>Outbox: Record completion
    Broker->>Ledger: Replay the original epoch and usage
    Ledger-->>Broker: Commit the debit and report fenced
```

The [ledger](../../adapters/meter/ledger.go) releases only the part of
the grant above the authorized watermark. On expiry, the journal still
identifies each attempt. After drain, the ledger also holds unresolved
IDs. A stale settlement can charge those IDs without clearing them.

The call also debits one budget envelope. A pool funds the envelope and one
sibling. `Allocate`, `Transfer` and `Reclaim` can run at each point of the
lease. `EnvelopeConservation` states that the pool allocated exactly what its
children hold, and that no move takes held units. With
`reclaim_ignores_holds`, a reclaim keeps only the measured spend and breaks it.
The standalone adapter does not implement these three RPCs yet.

The model treats each [Postgres transaction](../../adapters/meter/postgres.go)
as atomic. It represents settlement sequences by their order and assumes
one event per attempt. It excludes token validation and journal corruption.
For MESH-10, zero fallback permits offline calls only within the last
acknowledged watermark. Each authorization covers one or two units.

The witness requires a competing claim, an outage refusal and a fenced
debit for an attempt held at drain. With `no_jti_lock`, both pods read
an empty claim. Their grants must violate `SingleJtiCapRespected`.
The [budget race test](../../control/test/mesh/meter_budget_race_test.exs)
exercises the broker and adapter together.
