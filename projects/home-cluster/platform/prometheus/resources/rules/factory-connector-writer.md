# `factory-connector-writer` alerts

The connector dispatches only while it holds the writer lock.
`factory_connector:writer_held:max` is 1 when a connector pod reports a
writer epoch above 0, and 0 otherwise, also when no pod exports metrics.

| Alert | Fires when |
| --- | --- |
| `FactoryConnectorNoWriter` | No connector has held the writer lock for 10 min (critical). Normal rollouts leave no writer for 1 to 7 min. |
| `FactoryConnectorWriterFlapping` | A connector held the writer lock for less than 70% of the last hour and gained or lost it 8+ times in that hour, for 10 min (warning). It catches a crash loop that holds the lock for a few minutes between exits, which resets the 10-min wait above. `FactoryConnectorNoWriter` inhibits it. |

The other connector alerts read connector metrics, and those are absent
while no connector runs. `PodCrashLooping` and `WorkloadUnavailable` restart
their wait each time the pod is briefly ready. So before this group, the
2026-12-05 outage (no writer 01:05Z to 04:05Z) sent no alert (HOME-1749).

Backtest, 2026-12-03 04:30Z to 2026-12-05 04:30Z:

| Window | No-writer runs of 10 min or more | Flapping (below 70% and 8+ changes) |
| --- | --- | --- |
| 2026-12-03 05:40Z to 08:00Z crash loop | 0 (runs of 5 to 6 min) | 06:00Z to 08:31Z (8 to 19 changes an hour) |
| 2026-12-05 01:05Z to 04:05Z migration failure | 1 (181 min) | none (2 changes) |
| All other times | 0 (longest 7 min) | none |

The connector keeps its last log line as the pod's exit message
(`terminationMessagePolicy: FallbackToLogsOnError`), so the runbook starts
from that message.
