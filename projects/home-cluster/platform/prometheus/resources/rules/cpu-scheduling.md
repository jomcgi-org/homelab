# CPU scheduling alerts

| Alert | Fires when |
| --- | --- |
| `CPURequestsBlockScheduling` | Pods are unschedulable for 20 min while the cluster uses under 50% of its CPU and a node has over 90% of its CPU requested. kube-state-metrics has no scheduling reason, so confirm "Insufficient cpu" in the FailedScheduling events. `PodsUnschedulable` fires too. Lower the requests that `CPURequestAboveUse` names. |
