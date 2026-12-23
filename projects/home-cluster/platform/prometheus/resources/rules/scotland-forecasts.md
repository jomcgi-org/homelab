# scotland-forecasts alerts

| Alert | Fires when |
| --- | --- |
| `ScotlandForecastStale` | The walks or the stars forecast behind the public answers has been 12 hours old for 15 minutes (warning). A pod of the connector without a forecast counts as 48 hours old |

The walks writer fetches every 2 hours and the stars writer every 3 hours.
Answers end 48 hours after the fetch. At 12 hours they still cover the next 36.

The connector measures the age of the forecast that it serves. So the alert
covers each step, also a CronJob that is suspended or missing:

| Step | Walks | Stars |
| --- | --- | --- |
| Writer | `hikes`, CronJob `hikes-refresh` | `stars-forecast`, CronJob `refresh` |
| Switch in `deploy/application.yaml` | `suspendWriters` | `refreshEnabled` |
| Mirror in `factory-public` | `factory-public-hikes-mirror` | `factory-public-stars-forecast-mirror` |
| Connector | `scotland-connector` | `scotland-connector` |
