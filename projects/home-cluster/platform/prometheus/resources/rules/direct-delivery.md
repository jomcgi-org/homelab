# `direct-delivery` alerts

| Alert | Fires when |
| --- | --- |
| `AlertDirectDeliveryFailing` | A direct Discord post failed in the last 15 min |

Alertmanager posts `AlertRelayDown` and `AlertNotificationsFailing` to Discord
itself ([`relay`](relay.md)). `AlertDirectDeliveryFailing` goes through the
relay, so it arrives while the direct path is broken.

The count covers every receiver with a `discord_configs` entry in
[`alertmanager.yml`](../../stack/alertmanager.yml). The Alertmanager log names
the receiver and the error.

The alert clears 15 min after the last failure. A clear alert does not show
that the path works, because Alertmanager uses it only for those alerts. After
a fix, [send a test alert](../../../../README.md#alerts) on the direct path.
