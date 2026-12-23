# Failed pods

| Alert | Fires when |
| --- | --- |
| `FailedPodsPilingUp` | A namespace has more than 100 Failed pods for 5 minutes (warning). It stays on for 15 minutes after the number falls. |

A Deployment replaces a pod that the kubelet evicts, and the Failed pod stays. If
the pod can run on one node only and tolerates its pressure taint, each
replacement fails there too until the node recovers. On 2026-12-19 two such
Deployments left 12,420 Failed pods in 65 minutes. The disk alerts cleared soon
after, but the pods stayed for 10 more hours.

Each Failed pod adds about 24 series to kube-state-metrics. All alerts that read
Kubernetes objects need that exporter, and the pile took it over its memory
limit. Kubernetes deletes finished pods by itself only when the cluster has more
than 12,500 of them.

This command counts the Failed pods for each controller, reason and node:

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl -n NAMESPACE get pods --field-selector status.phase=Failed --no-headers \
  -o custom-columns='OWNER:.metadata.ownerReferences[0].name,REASON:.status.reason,NODE:.spec.nodeName' |
  sort | uniq -c
```

Stop the cause first. An operator with write access then deletes the Failed pods,
because the sessions kubeconfig cannot:

```bash
kubectl -n NAMESPACE delete pods --field-selector status.phase=Failed
```
