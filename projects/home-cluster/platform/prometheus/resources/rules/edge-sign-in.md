# Edge sign-in

| Alert | Fires when |
| --- | --- |
| `EdgeKeyReadsFailing` | Prometheus sees failed reads of Authentik's signing keys for five minutes (warning). |
| `EdgeSignInRefused` | Authentik refused a token request, and no sign-in of the same policy succeeded in the next five minutes (warning). |

Grafana and the runbook pages need the same sign-in. While it is broken, use
this file and `kubectl` on the operator host.

```mermaid
flowchart LR
  browser["Browser"] -->|"returns with a code"| proxy["Edge proxy"]
  proxy -->|"token request, key read"| listener["Service edge-proxy:443"]
  listener -->|"HTTPRoute authentik"| server["authentik-server"]
  server -->|"queries"| database["authentik-pg"]
```

The proxies call Authentik through their own internal listener. So a fault of
its certificate, its route, Authentik or the database stops each new sign-in.

## `EdgeKeyReadsFailing`

A proxy reads the keys every five minutes, and once a second after a failed
read. It keeps the last keys, so an open session works until it ends, at most
ten minutes later. A proxy that starts during the outage has no keys and
refuses every signed-in request.

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl -n authentik get pods
kubectl -n edge get certificate
kubectl -n edge describe httproute authentik
kubectl -n edge logs -l gateway.envoyproxy.io/owning-gateway-name=edge -c envoy --since=15m --tail=-1 | grep 'Jwks async' | tail -n 5
```

## `EdgeSignInRefused`

Read the reason in the log of the proxies:

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl -n edge logs -l gateway.envoyproxy.io/owning-gateway-name=edge -c envoy --since=1h --tail=-1 | grep 'access token'
```

| Reason | Cause | Repair |
| --- | --- | --- |
| `invalid_client` | The client secret at the edge can differ from the one in Authentik. | Check the latest `authentik-secret-copy` Job. Try signing in again after it succeeds. |
| `invalid_grant` | The sign-in link was old, used before or made up. | Sign in again. If that works, nothing is broken. |

Every ten minutes, `authentik-secret-copy` corrects copies that differ from
`authentik-secrets`. If the latest Job failed, read its log.

```bash
kubectl -n authentik get jobs --sort-by=.metadata.creationTimestamp | grep authentik-secret-copy
kubectl -n authentik logs job/JOB_NAME
```

If the source lacks a key, restore it before a full sync. A full sync runs
`authentik-secret-init`, which generates a new value for each missing key.

The policy `edge-authentik-oidc` covers each hostname that has no policy of its
own. For another policy, this command names the route:

```bash
kubectl -n edge get securitypolicy POLICY -o jsonpath='{.spec.targetRefs}'
```

The alert ends at the next good sign-in of the policy, so sign in once after the
repair. If nobody does, it ends a day after the last refusal.

The proxies do not see what Authentik refuses on its own pages, such as a wrong
password. A token request without an answer, or with a 5xx answer, is no
refusal: then Authentik is down, and `EdgeKeyReadsFailing` reports it.
