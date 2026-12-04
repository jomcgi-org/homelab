# `factory-connector` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryItsaplanOutage` | A connector dispatch phase has been failing on itsaplan for 10 min. A failure shorter than 10 min sends nothing. The runbook page lists the checks: connector and itsaplan API logs, the coordinator key counter ([HOME-385 procedure](../../../../../factory/deploy/notify.md#home-385-rollout-verification)) and the connector outbox. |
