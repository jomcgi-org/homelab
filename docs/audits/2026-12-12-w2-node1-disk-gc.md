# Workstation disk pressure and automated cleanup

On November 23, disk pressure on the workstation left 22 pods pending. On November 28, root usage reached 88%. Idle session scratch held 43 GiB and recently used Go cache files held 14 GiB. These observations make workstation cleanup the first place to check when pressure returns. [Incident history][incident] · [Scheduling impact][sizes]

The largest typical consumers in the runbook are test directories and session scratch at 22 GB each, Go at 17 GB, worktrees at 14 GB, and Bazel at 8.5 GB. Those figures describe different workloads and dates. Adding them to the November 28 figures would count some files twice. The runbook gives no comparable byte count for containerd or the local volumes. Their current order on the workstation remains unverified. [Directory inventory][sizes]

## High priority: attribute growth on the affected filesystem

The root alert measures bytes. It cannot identify the writer or detect inode exhaustion. The workstation shares its NVMe disk with etcd, Garage and Postgres. Slow API calls can therefore reflect competing writes even when free space holds steady. [Alert inputs][sizes] · [Workload placement][placement]

Record `df -h /`, `df -i /` and the node's DiskPressure condition at the same time. Use `findmnt -T` on each large directory to identify its filesystem. With operator access, run the runbook's one-filesystem `du` scan outside peak load. Map local-path directories to PVs, claims and pods before assigning bytes to services. Compare the same directories after a timer interval. The scan costs reads on the shared disk. Restrict repeat scans to the growing directories. [Inventory commands][sizes] · [Timer interval][timer]

## High priority: use the existing workstation policies

The six-hour sweep defaults to dry run when invoked directly. It trims Go files older than three days, then trims oldest first to a 4 GiB cap. The cap covers recently reused files that age alone would retain. The README marker protects the cache selection and the fuzz corpus stays. Bazel cleanup visits only seven-day-old entries under `ac` and `cas`. Shorter limits buy space at the cost of rebuilds. Run the script as the workspace owner and compare its candidate bytes with the next service journal and root free space. `report_files` sums file lengths, so its estimate can differ from blocks recovered. [Defaults and cache selection][defaults] · [report_files and Go selection][go] · [Bazel and totals][bazel] · [Service installation][timer]

Test Postgres directories can outlive the test process. The sweep selects caller-owned direct children named `pgdata*` or `tmp*` after 12 hours. The manual runbook also checks `PG_VERSION` for `tmp*`; the script accepts a broader set. `sweep_dir` checks for recent descendants and calls `keep_reason` for process use, nested mounts and bind sources. It checks use again before removal. The caller sees only accessible processes and its own mount namespace. Keep these checks and the refusal to run as root. Compare dry-run candidates with their owners' workloads before tightening the age limit. Leave worktrees to human review with `git worktree list`. [Candidate selection][testdirs] · [Process visibility and root checks][guards] · [keep_reason and sweep_dir][sweep] · [Manual selection][manual]

Session age alone can include a suspended session. After the documented cutover, the general sweep skips the managed scratch root. The hourly path locks session state, requires a completion marker or legacy eligibility, and skips active markers. Removal also requires a clear host observer reply. This preserves resumable work at the cost of retaining ambiguous sessions. Check marker transitions with a controlled session before enabling the timer. Compare the service journal with `claude_scratch_freed_bytes` and `claude_scratch_cleanup_failed` after a run. Reverting Git leaves installed units and hooks behind. Deleted scratch cannot be restored by reverting. [Session selection][sessions] · [Observer gate][sweep] · [write_metrics][metrics] · [Cutover and rollback][cutover]

## Medium priority: verify containerd image collection

Pulls add image content and unpacked layers. Running containers retain referenced layers. Shared layers make a sum of image sizes a poor estimate of recoverable blocks. The configured kubelet starts unused-image collection at 70% and aims for 60%. Collection can exhaust eligible images before reaching that target. The hard nodefs eviction threshold is 10% available. Lower thresholds could increase pulls during restarts while leaving growing volumes untouched. [Kubelet arguments][kubelet]

Check the effective kubelet arguments and compare `sudo k3s crictl imagefsinfo` with `sudo k3s crictl images` across a collection cycle. Check kubelet events for collection failures. If root usage keeps rising while image storage stays flat, return to the directory inventory. Keep manual prune under operator control and leave containerd's layer directories to the runtime. [Operator prune procedure][prune]

## Medium priority: bound Garage growth at the bucket

The general Garage keeps two copies across three nodes. Archive writes consume replicated space, with placement determining the workstation's share. Snapshot Garage uses one copy and targets agent nodes. A snapshot per suspension can generate frequent writes. The snapshot lifecycle expires two actor prefixes after one day at midnight UTC, giving objects 24 to 48 hours on disk before scheduled expiry. Shortening expiry gives users less time to resume a suspended session. Applying it to database archives could break recovery. [Placement][placement] · [Replication][replicas] · [Snapshot lifecycle][expiry]

Check pod placement and map both data and metadata claims before attributing growth to the workstation. Check Garage membership and resync health. Compare object ages in eligible prefixes across two midnight runs and track claim usage separately. Verify an unexpired session resumes. Keep physical blocks and metadata outside the host sweep. [Membership check][membership] · [Garage alerts][alerts]

## Low priority: change Postgres retention only after testing recovery

Table and index growth consumes database volume space. Writes also generate WAL. A stalled archive can retain WAL locally while successful archives and base backups consume Garage space. The factory database archives WAL and takes daily compressed backups with three-day retention. Changing archive retention trades recovery history for object storage. It cannot remove live relations. [Archive configuration and checks][backup]

Compare database size and the largest relations over time with `pg_database_size` and `pg_total_relation_size`. Check `pg_stat_archiver` for advancing successes and new failures. Compare WAL directory growth with archive progress and replication-slot retention. Resolve a stalled archiver before adjusting backup expiry. Verify the next daily backup completes and the weekly restore drill reads its test row. Keep database files, WAL and backup objects under their respective controllers. [Archive prerequisites and restore drill][backup]

[incident]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L333-L341
[sizes]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L2355-L2375
[placement]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L160-L208
[timer]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L344-L366
[manual]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L2388-L2406
[cutover]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L2421-L2453
[prune]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L2454-L2456
[replicas]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L769-L778
[expiry]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L807-L839
[membership]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L739-L753
[alerts]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L1993-L1996
[backup]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/README.md#L932-L948
[defaults]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/node-disk-gc.sh#L4-L51
[go]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/node-disk-gc.sh#L251-L315
[bazel]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/node-disk-gc.sh#L599-L620
[testdirs]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/node-disk-gc.sh#L537-L551
[guards]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/node-disk-gc.sh#L25-L38
[sweep]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/node-disk-gc.sh#L410-L535
[sessions]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/node-disk-gc.sh#L553-L596
[metrics]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/node-disk-gc.sh#L200-L215
[kubelet]: https://github.com/jomcgi-org/homelab/blob/ba3d982a9b123809bdccaccd4d48b834a56b5bdf/projects/home-cluster/nodes/k3s-config.yaml#L70-L76
