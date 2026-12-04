# `kagent` alerts

| Alert | Fires when |
| --- | --- |
| `KagentSuspendTimedOut` | A `SuspendActor` call passed the controller's 120-second deadline. There is one alert for each controller pod, so one incident sends one message. The summary gives the count since the controller started. The alert ends an hour after the last timeout and sends nothing then |
| `KagentSessionsWedged` | A kagent-pg quiescence claim (session and executor) seen now was also there 10 min earlier, for 5 min (critical). One alert covers all claims, and the summary gives the count. It also catches a crashed suspend, which `KagentSuspendTimedOut` does not count. `RevertSession` alone clears a crashed-suspend claim |
| `AteActorSuspendFailed` | The Substrate API server counted a failed Actor suspend in the last 15 min (warning). The first failure of an error type after an API server start shows no increase, so the alert can miss it |
