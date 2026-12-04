# CPU throttle alerts

An agent worker has two CPU caps: the worker pod's CPU limit (cadvisor's `container_cpu_cfs_*`), and inside it the gVisor sandbox's `cpu.max` at the actor limit, kagent `runtimeDefaults.cpu`. The ate-exporter reads each sandbox leaf's `cpu.stat` (`ate_sandbox_cpu_*`). Both alerts pool each namespace's agent worker pods, so one busy pod in a large pool does not fire them. On 2026-12-04 the pooled 7-day ratios were 0.4% (pod) and 0.7% (sandbox) (HOME-1659).

| Alert | Fires when |
| --- | --- |
| `WorkerPoolCPUThrottled` | A pool of 3 or more agent worker pods was throttled at the pod CPU limit in over 5% of CPU periods over 1 h, for 2 h. |
| `SandboxCPUThrottled` | The gVisor sandboxes of a pool of 3 or more agent worker pods were throttled at the actor CPU limit in over 5% of CPU periods over 1 h, for 2 h. |
