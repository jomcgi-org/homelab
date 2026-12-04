# `relay` alerts

| Alert | Fires when |
| --- | --- |
| `AlertRelayDown` | No ready relay replica for 5 min |
| `AlertNotificationsFailing` | A relay webhook notification failed in the last 15 min |
| `AlertmanagerScrapeDown` | No healthy Alertmanager scrape target for 5 min |

For a failed notification, check Alertmanager logs for the webhook receiver and
error, then check alert-relay logs for the downstream Discord response. For a
failed scrape, inspect the alertmanager job on the Prometheus targets page and
check that the alertmanager Service has a ready endpoint on port 9093.
