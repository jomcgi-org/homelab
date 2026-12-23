# Container memory alerts

| Alert | Fires when |
| --- | --- |
| `ContainerMemoryNearLimit` | A container's working set exceeds 90% of its memory limit for 30 minutes. Compare pod working sets with their limits in the alert namespace. |
| `ContainerOOMKilled` | The kernel killed a container for lack of memory in the last hour. The alert stays active for 15 minutes after that hour, or after the pod is gone. |

`ContainerOOMKilled` reads the pod status, because cAdvisor drops its counter of
these kills together with the killed container. Kubernetes keeps only the last
state of a container, so a later restart for another reason hides the kill. If
the memory use was far below the limit, the node had no memory left, and
[`NodeOutOfMemory`](node-oom.md) fires as well.
