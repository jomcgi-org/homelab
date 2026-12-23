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

Alertmanager sends `AlertRelayDown` and `AlertNotificationsFailing` to Discord directly. Provision
a separate Discord webhook for this receiver in the `direct-webhook-url` field of the existing
relay credential item. Rotate the relay’s `webhook-url` field independently. While
`direct-webhook-url` does not exist, this receiver posts to the relay's webhook, so a revoked
webhook then stops both paths.

The alert-relay polls Prometheus `/api/v1/alerts` every minute. When
`AlertmanagerScrapeDown` is firing, the relay posts directly to Discord using
its existing `webhook-url`. Each relay process shares delivery state with the
firing webhook and repeats the notification after 11.5 hours if the outage
continues. Check the Prometheus Alerts page for rule state and the alert-relay
logs for polling or delivery errors.

The relay skips a repeat of an unchanged alert for 11.5 hours. A route with a
shorter `repeat_interval` therefore gives no earlier reminder.
