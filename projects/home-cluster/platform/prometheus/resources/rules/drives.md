# `drives` alerts

| Alert | Fires when |
| --- | --- |
| `NodeDriveWorn` | An NVMe drive has used 80% of its rated life or more for 10 min (warning). While `NodeDriveFailing` fires for the same drive, it sends no message |
| `NodeDriveFailing` | An NVMe drive reports a warning of its own for 10 min, or it counts data errors that it could not correct (critical). The warning `temperature` does not count |
| `NodeDriveHealthMissing` | A node's kubelet answers, but Prometheus has had no drive health from the node for 1 h (warning). `NodeDriveWorn` and `NodeDriveFailing` cannot fire for that node |

A drive stays worn until somebody replaces it, so Alertmanager repeats the
first two alerts every five days.

```mermaid
flowchart LR
  drive[NVMe drive] -->|health log, every 10 min| udisks2
  subgraph node[each node]
    udisks2 -->|D-Bus system bus| exporter[drive-exporter pod]
  end
  exporter -->|every 30 s| Prometheus
```

The rated life is the drive's own estimate (`percentage used` in its health
log). It counts the writes against the writes that the maker rates the drive
for, and it can go above 100%. A drive can work on after that. One server's drive
reported `degraded` at 99%, with all its spare blocks left and no data error
(23 December 2026).

`drive-exporter` reads only NVMe drives. A SATA drive has no series, and
`NodeDriveHealthMissing` fires for a node that has no NVMe drive.
