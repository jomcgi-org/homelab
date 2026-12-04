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

Alertmanager sends `AlertNotificationsFailing` to Discord directly. Both
delivery paths use the webhook from the `factory-alerts-discord` 1Password
item. If Discord revoked the webhook, replace it in that item and verify
delivery through both paths.

During an Alertmanager outage, inspect `AlertmanagerScrapeDown` on the
Prometheus Alerts page. Discord delivery requires a reachable Alertmanager.
