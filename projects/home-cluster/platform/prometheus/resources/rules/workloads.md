# Workload health

| Alert | Fires when |
| --- | --- |
| `WorkloadUnavailable` | A Deployment, StatefulSet or DaemonSet has fewer ready replicas than desired for 15 minutes. |
| `PodCrashLooping` | A container of a non-Job pod has been in CrashLoopBackOff for 15 minutes. A run of under 5 minutes between two crashes does not restart the 15 minutes. Each pod has its own alert. |

For **WorkloadUnavailable**, inspect the named controller with `kubectl -n NAMESPACE describe WORKLOAD`. Check its events and pod selector. Describe an unready pod to identify scheduling failures, image pull errors or failing readiness probes.

For **PodCrashLooping**, run `kubectl -n NAMESPACE logs POD -c CONTAINER --previous` and inspect the last termination reason with `kubectl -n NAMESPACE describe pod POD`. A pod that replaces the named pod gets its own alert, so check its workload with `kubectl -n NAMESPACE get pods` before closing the incident. Several alerts at once usually have one cause, such as a service that all the pods call.

After addressing the cause, verify the controller reaches its desired ready count and the affected containers stay running.
