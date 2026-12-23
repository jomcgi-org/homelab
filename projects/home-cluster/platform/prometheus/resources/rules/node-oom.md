# `node-oom` alerts

| Alert | Fires when |
| --- | --- |
| `NodeOutOfMemory` | The kernel killed a process in the last hour because the whole node had no memory left (warning) |

The rule reads cAdvisor's `container_oom_events_total` of the root cgroup.
cAdvisor counts a kill there only when no memory limit was the reason. A
container that reached its own limit gets `ContainerOOMKilled`. If the kernel
chose a process in a pod, both alerts fire.

`NodeMemoryHigh` waits for 30 minutes of high use, but a process can fill a node
in two minutes. The node then does not answer until the kernel has killed
something, which took seven minutes on 2026-12-22.

A kill that stops k3s itself sends no alert, because cAdvisor runs in k3s.
