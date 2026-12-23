# `cfgate` alerts

| Alert | Fires when |
| --- | --- |
| `CloudflarePublishFailing` | For 15 minutes, cfgate reports that it cannot publish the DNS records or the tunnel configuration, or its last recorded pass over them is 60 minutes old or older (warning). |

cfgate publishes each hostname of the edge routes to Cloudflare. Hostnames that
work keep working while it fails, so nothing else shows that a new one does not
take effect.

`status.conditions` of the resource named in the alert gives the reason of a
failed step. If every condition is `True` and `status.lastSyncTime` is old, the
controller stopped. cfgate tries a failed step again every 30 seconds, so a
repair needs no restart.

```bash
kubectl -n cfgate-system get cloudflaredns,cloudflaretunnel -o yaml
kubectl -n cfgate-system logs deploy/cfgate-controller-manager --tail=100
```

If [`CloudflareCredentialRefused`](cloudflare.md) also fires, start with the
token. A missing tunnel connector does not fire this alert:
[`WorkloadUnavailable`](workloads.md) covers it.
