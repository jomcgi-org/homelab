# `kagent` alerts

| Alert | Fires when |
| --- | --- |
| `KagentSuspendTimedOut` | A `SuspendActor` call passed the controller's 120-second deadline. There is one alert for each controller pod, so one incident sends one message. The summary gives the count since the controller started. The alert ends an hour after the last timeout and sends nothing then |
| `KagentSessionsWedged` | A kagent-pg quiescence claim (session and executor) seen now was also there 45 min earlier, for 5 min (critical): the runbook owners' self-healing (HOME-1536) gave up or is down. One alert covers all claims, and the summary gives the count. It also catches a crashed suspend, which `KagentSuspendTimedOut` does not count. Check `factory_runbook_heal_total` and the runbook owner logs, then revert by hand |
| `AteActorSuspendFailed` | The Substrate API server counted a failed Actor suspend in the last 15 min (warning). The first failure of an error type after an API server start shows no increase, so the alert can miss it |

## IntsecPoolNoAcceptedSend

The exporter compares the newest dispatch session's creation time (from its UUIDv7 ID) with the newest accepted task time for the pool. The warning fires after a dispatch session has gone unmatched by an acceptance for one hour. A failed scheduled Job also supplies its start time, including when session creation fails before a row exists. A later accepted task clears either signal. A later successful CronJob run clears the failed-Job signal even if the run was idle. Weekly audit gaps and triage runs with no changed issues create no dispatch session.

A dispatch creates its session before cleaning up earlier sessions, so a cleanup failure leaves an unmatched attempt. The kagent-pg setup Job reads the two job ServiceAccount UIDs after the factory chart grants access. On first install or after either account is recreated, verify the software-factory revision, both ServiceAccounts and their metrics RoleBindings. Setup fails until both creators resolve and Argo CD retries the sync. After account recreation, resync kagent-pg to refresh the stored creator IDs. Check both resolution messages in the setup init-container log, then both CNPG timestamp series per pool before verifying the Prometheus rule. Reverting the manifests leaves the creator view and SQL functions in the database. The protobuf helper grants no access to session rows.

For an expected run, inspect its Job logs for create, send and force-delete errors. Check the named pool's worker availability and gateway connectivity. After recovery, verify that the next scheduled job sends successfully and the pool's `cnpg_intsec_accepted_at` advances.

If force deletion reports a claimed idle operation, have the delivery operator verify the session and executor claim using the suspend-timeout runbook. For a crashed suspend, run its RevertSession step as the affected session creator (factory-intsec-triage or factory-intsec-audit). Confirm the claim has cleared before retrying the job. [Suspend-timeout recovery](https://factory-runbooks.jomcgi.dev/KagentSuspendTimedOut)
