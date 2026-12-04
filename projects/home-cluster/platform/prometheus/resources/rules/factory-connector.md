# `factory-connector` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryItsaplanOutage` | A connector dispatch phase has been failing on itsaplan for 10 min. A failure shorter than 10 min sends nothing. The runbook page lists the checks: connector and itsaplan API logs, the coordinator key counter ([HOME-385 procedure](../../../../../factory/deploy/notify.md#home-385-rollout-verification)) and the connector outbox. |
| `FactoryPlannerBreakerOpen` | A planner schedule's breaker has been open for 24 h. The rule reads the gauge over 20 min, so the sample gap of a connector rollout does not restart the wait (HOME-1634). Inspect the schedule's recent runs and reset it ([planner.md](../../../../../factory/connector/planner.md)) |
