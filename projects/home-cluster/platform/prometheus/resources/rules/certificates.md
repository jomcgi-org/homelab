# Certificates

| Alert | Fires when |
| --- | --- |
| `CertificateNotRenewed` | The renewal time of a Certificate passed 24 hours ago, and cert-manager did not renew it (warning). |
| `CertificateNotReady` | A Certificate is not Ready, or has no Ready condition, for 15 minutes (warning). |

cert-manager renews a certificate before it expires. If the renewal fails, the
old certificate stays in use, and the Certificate stays Ready until the old one
expires. So `CertificateNotRenewed` comes first, and its message gives the time
that is left. When the certificate expires, `CertificateNotReady` replaces it.

| Certificate | Renewed before expiry | When it expires |
| --- | --- | --- |
| `edge/factory-auth-internal-tls` | 30 days | The edge serves `factory-auth.jomcgi.dev` inside the cluster with it. Sign-in fails at the edge. The API server and the services cannot read Authentik's signing keys. |
| `edge/factory-auth-internal-ca` | 1 year | It signs the certificate above. The effect is the same. |
| `cnpg-system/barman-cloud-client`, `cnpg-system/barman-cloud-server` | 15 days | CloudNativePG cannot call the Barman plugin. `factory-db` and `temporal-db` get no failover and no new backup. |

The CertificateRequest gives the reason of a refusal:

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl -n NAMESPACE describe certificate NAME
kubectl -n NAMESPACE describe certificaterequests
kubectl -n NAMESPACE get issuers
kubectl -n cert-manager logs deploy/cert-manager --tail=200
```

After a failed attempt cert-manager waits 1 to 32 hours. A change of the
Certificate's `spec` starts an attempt immediately. So does
[`cmctl renew`](https://cert-manager.io/docs/reference/cmctl/#renew). Do not
delete the Secret to force an attempt: cert-manager still waits, and the users
of the certificate lose it.
