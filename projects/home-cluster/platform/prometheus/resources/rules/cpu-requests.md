# CPU request alerts

A CPU request is a pod's share of CPU under contention, and the scheduler books it against the node. Idle CPU stays usable by any pod, so a request above use only blocks other pods. Set a request to about the 7-day p95 of use, with a floor of 10-50m. Never raise a request without usage evidence (HOME-1653).

| Alert | Fires when |
| --- | --- |
| `CPURequestAboveUse` | A Running container requests 0.25 cores or more, and more than 3 times the 7-day p95 of its 5-minute CPU rate, for 6 h. The group runs hourly. Lower the request in Git. |
