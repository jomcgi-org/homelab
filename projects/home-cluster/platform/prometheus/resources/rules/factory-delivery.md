# `factory-delivery` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryIdleRoundsParked` | More than 3 review, rebase or split rounds parked in the last hour. A parked round closed with the PR still at its head, and its one retry in a new session also pushed nothing. The PR then waits for new feedback or a person ([runbook](../../../../../factory/deploy/notify.md#factoryidleroundsparked)) |
| `FactoryMergeQueueNeedsPerson` | A factory PR left the merge queue and no automatic step remains: the same head reached its re-queue cap of 2, a review or rebase round cap was reached, or a round pushed nothing on a removed or conflicting head ([runbook](../../../../../factory/deploy/notify.md#factorymergequeueneedsperson)) |
| `FactoryKagentSendRefused` | kagent refused every send of one open run attempt (not accepted or placement wait) for more than 1 h. `FactoryConnectorStalled` misses this case when other runs get accepted sends ([runbook](../../../../../factory/deploy/notify.md#factorykagentsendrefused)) |
