# `kagent` alerts

| Alert | Fires when |
| --- | --- |
| `KagentSuspendTimedOut` | A `SuspendActor` call passed the controller's 120-second deadline. There is one alert for each controller pod, so one incident sends one message. The summary gives the count since the controller started. The alert ends an hour after the last timeout and sends nothing then |
