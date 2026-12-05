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
