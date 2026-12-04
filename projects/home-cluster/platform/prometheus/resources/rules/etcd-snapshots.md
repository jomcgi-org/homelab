# `etcd-snapshots` alerts

| Alert | Fires when |
| --- | --- |
| `EtcdSnapshotStale` | The newest ready k3s etcd snapshot is older than 13 hours for 30 minutes. |
| `EtcdSnapshotMetricsMissing` | No ready snapshot exports a creation timestamp for 15 minutes. |

List snapshots with `kubectl get etcdsnapshotfiles.k3s.cattle.io`. Check the k3s server logs for snapshot errors. If ready objects exist but their metrics are missing, check the kube-state-metrics logs and its list/watch permission for this resource.
