# Workload health

| Alert | Fires when |
| --- | --- |
| `WorkloadUnavailable` | A Deployment, StatefulSet or DaemonSet has fewer ready replicas than desired for 15 minutes. |
| `PodCrashLooping` | A non-Job container name in a namespace is in CrashLoopBackOff for 10 minutes. Replicas share one alert. |

For **WorkloadUnavailable**, inspect the named controller with `kubectl -n NAMESPACE describe WORKLOAD`. Check its events and pod selector. Describe an unready pod to identify scheduling failures, image pull errors or failing readiness probes.

For **PodCrashLooping**, list pods with `kubectl -n NAMESPACE get pods`. For an affected pod, run `kubectl -n NAMESPACE logs POD -c CONTAINER --previous` and inspect the last termination reason with `kubectl -n NAMESPACE describe pod POD`. Check other pods with the same container name before closing the incident.

After addressing the cause, verify the controller reaches its desired ready count and the affected containers stay running.
