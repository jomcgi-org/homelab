# Container memory alerts

| Alert | Fires when |
| --- | --- |
| `ContainerMemoryNearLimit` | A container's working set exceeds 90% of its memory limit for 30 minutes. Compare pod working sets with their limits in the alert namespace. |
| `ContainerOOMKilled` | A container records an OOM event. Check pod events and previous logs. The alert stays active for one hour after the increase leaves the five-minute window. |
