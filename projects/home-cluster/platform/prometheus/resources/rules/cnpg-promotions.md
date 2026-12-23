# `cnpg-promotions` alerts

| Alert | Fires when |
| --- | --- |
| `CNPGStaleReplicaPromoted` | A replica became the primary, and it had not streamed from the old primary since its Postgres started (warning). It fires for up to a day and has no resolved message. |

A replica that restarts misses the writes of that time until it streams again.
CloudNativePG does not hold back a failover. So if the old primary stops
first, the replica becomes the primary as it is.

```mermaid
sequenceDiagram
  participant P as Old primary
  participant R as Replica
  P->>R: streams each write
  Note over R: its node restarts
  P->>P: accepts more writes
  Note over P: its node stops
  R->>R: starts, finds no primary, becomes the primary
```

Read the promotion line in the log of the new primary:

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl -n <namespace> logs <pod> -c postgres | grep 'proceeding with the promotion'
```

| The line says | Meaning |
| --- | --- |
| `This replica has all the data of the previous primary` | Nothing is lost. |
| `at least N bytes of WAL may not be on this replica` | Writes are lost. N is a hint: it leaves out the last seconds before the stop, and it can count the empty rest of a WAL file. |

The lost writes are from the time between the last stream and the stop of the
old primary. The graph on the page shows the last stream.

| Cluster | Look for |
| --- | --- |
| `authentik-pg` | New users, sessions and settings |
| `factory-db` | Issues and comments of the tracker, memories of the agents |
| `temporal-db` | Progress of workflows. The periodic passes of the factory repeat their work. |

The WAL archive keeps the writes of the old primary for three days. A scratch
cluster like [the restore drill](../../../../../factory/db/drill/recovery.yaml)
can recover them if its `recoveryTarget` has the old timeline as `targetTLI`.
That is `leaseTimeline` in the promotion line. This recovery is not tested.

To prevent the loss, reboot a node only by
[the steps in the README](../../../../README.md#bootstrap-and-rebuild).

## Limits

- The rule sees one sample every 30 seconds. A replica that streamed for less
  time, or while Prometheus was down, alerts too. The promotion line decides.
- A replica that lost its stream and kept running does not alert. It reads the
  WAL archive, so it is some minutes behind, and `CNPGReplicaMissing` reports it.
- A primary that stops without warning can lose its last moments, because
  replication is asynchronous. No alert reports that.
