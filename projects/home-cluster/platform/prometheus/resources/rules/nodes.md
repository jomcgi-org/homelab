# `nodes` alerts

| Alert | Fires when |
| --- | --- |
| `AteFilesystemFilling` | A node's `/var/lib/ate` image is more than 85% full (warning). While `AteFilesystemCritical` fires on the same node, it sends no repeat and no resolved message |
| `AteFilesystemCritical` | A node's `/var/lib/ate` image is more than 95% full for 10 min (critical). Actor suspends fail when it is full. Grow the image with `nodes/cap-ate.sh` |
| `NodeDiskFilling` | A node's root filesystem is more than 72% full by `df` for 10 min (warning). The disk-pressure taint was observed at about 80%, image garbage collection starts at 85% and the kubelet evicts pods at 90%. It stays on for 15 min after usage drops. While `NodeDiskCritical` or `NodeDiskPressure` fires on the same node, it sends no repeat and no resolved message |
| `NodeDiskCritical` | A node's root filesystem is more than 78% full by `df` for 5 min (critical). It stays on for 15 min after usage drops. While `NodeDiskPressure` fires on the same node, it sends no repeat and no resolved message |
| `NodeDiskPressure` | A node has the `DiskPressure` condition or the `node.kubernetes.io/disk-pressure` taint for 2 min (critical). No new pod starts there |
| `PodsUnschedulable` | At least one pod has been unschedulable (the state of a `FailedScheduling` event) for 20 min |
| `NodeNotReady` | A node is not Ready for 5 min (critical). Check node heartbeats and kubelet logs. |
| `NodeMemoryPressure` | A node reports MemoryPressure for 5 min (warning). Inspect available memory and pod working sets. |
| `NodePIDPressure` | A node reports PIDPressure for 5 min (warning). Check process counts on the node and its pods. |
| `ClaudeScratchCleanupFailed` | Inspect the failed run with `journalctl -u claude-scratch-gc.service`. Correct the reported error and verify that the failure gauge returns to zero after the next run. |
| `NodeMemoryHigh` | A node has a working set above 90% of machine memory for 30 min (warning). Inspect the largest pod working sets. |
| `NodeIOStalled` | All runnable work on the node waits for IO for over 20% of wall time (two-minute rate sustained for five minutes). |

For `NodeIOStalled`, compare the full and some counters on the host in
`/proc/pressure/io` with the root cgroup's stalled and waiting series from
kubelet cAdvisor. Collection requires Linux PSI and kubelet PSI metrics.
Use `pidstat -d 1` during a checkpoint to identify competing writers and
check `journalctl -u k3s` for slow etcd operations and leadership loss.

The node installer sets the k3s service's IO weight to 1000 (systemd default 100). Check the backing
device's scheduler in `/sys/block/<device>/queue/scheduler`; weighted sharing requires a weight-aware scheduler such as BFQ
and the cgroup v2 IO controller. Weights apply among siblings at each level. On existing servers install
the updated `nodes/k3s-gogc.conf` at
`/etc/systemd/system/k3s.service.d/10-gogc.conf`, reload systemd and restart
one server at a time, checking etcd quorum and node readiness between servers.
Verify with `cat /sys/fs/cgroup/system.slice/k3s.service/io.weight`.
Compare peak full IO pressure and suspend timeouts over comparable checkpoint
loads before and after rollout. To revert, restore the previous drop-in and
repeat the rolling restart; historical pressure samples age out normally.
