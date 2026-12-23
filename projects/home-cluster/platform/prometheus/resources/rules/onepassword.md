# 1Password sync

| Alert | Fires when |
| --- | --- |
| `OnePasswordSyncFailing` | At least one OnePasswordItem is not Ready, or has no Ready condition, for an hour (warning). |

The 1Password operator copies each item into a Kubernetes Secret. While that
fails, the Secret keeps its old value, and the pods that use it keep working. A
rotated value does not arrive. A new Secret stays missing, and an `optional`
mount hides that.

One alert covers all items, because they share the operator, 1Password Connect
and the token. Its graph names each item.

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl get onepassworditems -A -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,READY:.status.conditions[0].status' | grep -v True
kubectl -n NAMESPACE get onepassworditem NAME -o jsonpath='{.status.conditions}'
kubectl -n onepassword logs deploy/onepassword-connect-operator --since=1h
```

The operator sets the Ready condition when a OnePasswordItem changes, when the
operator starts, and every 10 hours. Between these times it reads each item
every 10 minutes, but it only logs a failure of that read. So the alert can
come 11 hours after the first failure.
