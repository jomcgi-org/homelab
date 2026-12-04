# `kagent` alerts

| Alert | Fires when |
| --- | --- |
| `KagentSuspendTimedOut` | A `SuspendActor` call passed the controller's 120-second deadline. There is one alert for each controller pod, so one incident sends one message. The summary gives the count since the controller started. The alert ends an hour after the last timeout and sends nothing then |
| `KagentSessionsWedged` | A kagent-pg quiescence claim (session and executor) seen now was also there 45 min earlier, for 5 min (critical): the runbook owners' self-healing (HOME-1536) gave up or is down. One alert covers all claims, and the summary gives the count. It also catches a crashed suspend, which `KagentSuspendTimedOut` does not count. Check `factory_runbook_heal_total` and the runbook owner logs, then revert by hand |
| `AteActorSuspendFailed` | The Substrate API server counted a failed Actor suspend in the last 15 min (warning). The first failure of an error type after an API server start shows no increase, so the alert can miss it |

## IntsecPoolNoAcceptedSend

The kagent-pg exporter reads the creation time of the newest task for each INTSEC job's request IDs. A session without a task has yet to accept a send. Check the factory-intsec-triage or factory-intsec-audit CronJob schedule first. The audit normally runs weekly, so a one-hour silence is expected between scheduled audits.

For an expected run, inspect its Job logs for create, send and force-delete errors. Check the named pool's worker availability and gateway connectivity. After recovery, verify that the next scheduled job sends successfully and the pool's `cnpg_intsec_accepted_at` advances.
