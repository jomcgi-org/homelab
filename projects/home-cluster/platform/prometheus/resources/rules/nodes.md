# `nodes` alerts

| Alert | Fires when |
| --- | --- |
| `AteFilesystemFilling` | A node's `/var/lib/ate` image is more than 85% full (warning). It stays on for 15 min after usage drops. While `AteFilesystemCritical` fires on the same node, it sends no repeat and no resolved message |
| `AteFilesystemCritical` | A node's `/var/lib/ate` image is more than 95% full (critical). It has no hold time, because sandboxes fill the image in short bursts. It stays on for 15 min after usage drops. Forks and suspends fail when the image is full. Grow the image with `nodes/cap-ate.sh` |
| `NodeDiskFilling` | A node's root filesystem is more than 72% full by `df` for 10 min (warning). The disk-pressure taint was observed at about 80%, the kubelet removes unused images from 70% on and it evicts pods at 90%. It stays on for 15 min after usage drops. While `NodeDiskCritical` or `NodeDiskPressure` fires on the same node, it sends no repeat and no resolved message |
| `NodeDiskCritical` | A node's root filesystem is more than 78% full by `df` for 5 min (critical). It stays on for 15 min after usage drops. While `NodeDiskPressure` fires on the same node, it sends no repeat and no resolved message |
| `NodeDiskMetricsMissing` | The kubelet of a node answers the cAdvisor scrape but reports no root device for 15 min (warning). `NodeDiskFilling` and `NodeDiskCritical` cannot fire for that node |
| `NodeDiskPressure` | A node has the `DiskPressure` condition or the `node.kubernetes.io/disk-pressure` taint for 2 min (critical). Below 10% free on the root filesystem, the taint blocks most new pods. It clears after about five minutes with at least 12% free |
| `PodsUnschedulable` | At least one pod has been unschedulable (the state of a `FailedScheduling` event) for 20 min |
| `NodeNotReady` | A node is not Ready for 5 min (critical). Check node heartbeats and kubelet logs. |
| `NodeMemoryPressure` | A node reports MemoryPressure for 5 min (warning). Inspect available memory and pod working sets. |
| `NodePIDPressure` | A node reports PIDPressure for 5 min (warning). Check process counts on the node and its pods. |
| `ClaudeScratchCleanupFailed` | Inspect the failed run with `journalctl -u claude-scratch-gc.service`. Correct the reported error and verify that the failure gauge returns to zero after the next run. |
| `NodeMemoryHigh` | A node has a working set above 90% of machine memory for 30 min (warning). Inspect the largest pod working sets. |
| `NodeIOStalled` | All runnable work on the node waits for IO for over 20% of wall time (two-minute rate sustained for five minutes). The worker nodes are left out: CI keeps their disks busy, and they have no etcd. |

For `NodeIOStalled`, compare the full and some counters on the host in
`/proc/pressure/io` with the root cgroup's stalled and waiting series from
kubelet cAdvisor. Collection requires Linux PSI and kubelet PSI metrics.
Use `pidstat -d 1` during a checkpoint to identify competing writers and
check `journalctl -u k3s` for slow etcd operations and leadership loss.

The node installer stages `nodes/k3s-io.conf` in the k3s drop-in directory
as `30-io.conf.disabled`. On existing servers copy it there before the trial.
Confirm the backing device uses a weight-aware scheduler such as BFQ and
the cgroup v2 IO controller is enabled. Inspect `systemd-cgls`: weights
divide bandwidth among siblings, so record where competing writers run.

With the baseline configuration, record the node, checkpoint count and bytes,
elapsed time, suspend timeouts, and peak full IO pressure during the window.
For a one-hour window use the following Prometheus query.

```promql
max by (node) (max_over_time(rate(container_pressure_io_stalled_seconds_total{job="kubelet-cadvisor",id="/"}[2m])[1h:30s]))
```

On one server with healthy etcd quorum, enable the policy by copying the
staged file to `/etc/systemd/system/k3s.service.d/30-io.conf`. Run
`systemctl daemon-reload` and restart k3s. Verify node readiness, etcd
health and weight 1000 in `/sys/fs/cgroup/system.slice/k3s.service/io.weight`.
Repeat the baseline measurement on that server with comparable checkpoint
load before extending the rollout. Record both windows and results in the
tracker. If stalls persist or peers regress, remove the active copy, reload
systemd and restart k3s. The staged file and historical metrics remain.
