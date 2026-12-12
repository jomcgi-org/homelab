# Where a kagent session spends time between turns

A follow-up turn can reuse a running worker. Once the session suspends, the next send requires a restore. On each worker node, atelet writes checkpoints under `/var/lib/ate`. A reviewer can run on the workstation, so measurements need the worker node as well as the Harness. [Worker placement and checkpoint path][placement]

## High priority: measure bytes and time for the same checkpoint

A node with a 32 GiB ate filesystem reached 97 to 100 percent usage. Its snapshot directory held 15 to 23 GiB and its actor directory held 3 to 12 GiB. These figures describe concurrent state on one node. They cannot establish a typical checkpoint size. The sizing script now defaults to a quarter of the backing filesystem, bounded at 32 and 64 GiB. [Filesystem sizing and historical usage][capacity]

The atelet overlay sets `--snapshot-upload-delay=1m` to let checkpoints accumulate. After five minutes, `--snapshot-detach-delay=5m` allows atelet to detach a checkpoint with a durable remote copy. The first minute is a scheduling delay. Neither flag measures Garage transfer time or guarantees when local space becomes free. [DaemonSet patch][patch] · [Rendered argument test][test]

For a disposable session, record local allocated bytes per checkpoint and the total object bytes Garage acknowledges for that checkpoint. Exclude golden tags, staged assets and earlier generations. Record checkpoint completion, first upload attempt and final successful completion. The first interval measures waiting. The second includes transfer, retries and completion. Divide acknowledged payload bytes by the second interval to get effective throughput. Report failed attempts separately so slow failures stay visible. Repeat for coder and reviewer sessions at idle and under concurrent suspends. Report sample counts, median and p95 for bytes and seconds within each group.

This pairing costs more collection work than sampling directory usage. It distinguishes large payloads from a queue or a slow store. The atelet scrape keeps only `ate_actor_restore_duration_seconds_count`. The dashboard counts restores with phase `total`. That count supplies neither upload throughput nor a restore percentile. Time the next send through first harness response as a separate user-visible check. [Scrape filter][scrape] · [Restore panel][panel]

## High priority: classify a timeout before changing its deadline

The deployment documents a dedicated two-minute `substrate.snapshotTimeout` for `SuspendActor`, replacing the ordinary 30-second call deadline. This bounds how long kagent waits. Adding the background upload delay to that budget would assume the RPC waits for Garage completion. The cited configuration establishes no such dependency. [Controller behavior][controller] · [Upload scheduling][patch]

A RUNNING actor with a persistent claim can indicate failure before Substrate acquires the lease. A SUSPENDED actor can indicate completion after kagent stops waiting. A full ate filesystem can crash the actor during `CallAteletSuspend`. Extending the deadline holds callers longer and cannot free disk or repair a failed lease acquisition. [Actor states and recovery][recovery]

Check for the same session and executor 150 seconds apart. The claim table has no claim timestamp. Compare actor state, worker identity, available disk and suspend errors before interpreting the result. Verify that creator recovery clears a SUSPENDED actor's claim with its durable snapshot. For CRASHED actors, check free space before the next suspend. The reaper handles an actor stuck SUSPENDING by deleting its worker after five minutes. Track outstanding claims separately from successful RPC latency. [Claim sampling][claim] · [Recovery checks][recovery]

## Medium priority: tune the idle delay per Harness

The deployment carries support for `spec.idleSuspendDelay`. Zero or unset allows immediate suspend. Another turn resets the timer, and a checkpoint of the held turn ends it. Actual suspend can lag expiry by one recovery interval. The CRD accepts zero through one hour. Discord templates conditionally render the field, and the chart configures ten-minute holds. [Controller behavior][controller] · [Harness schema][schema] · [Discord setting][idle] · [Harness template][template]

Keep ten minutes as the comparison point for a chat Harness. The repository reports harness restarts of 14.7 to 16.6 seconds during active chats. That historical range does not measure Garage reads. Replay observed inter-turn gaps against five, ten and fifteen minutes. Count the additional warm turns and occupied worker-minutes for each candidate. Longer holds benefit turns inside the extra window and consume capacity even when no follow-up arrives. Compare p95 send-to-response time, Pending workers and restores per turn on one Harness before expanding a change. [Reported restart cost][restart] · [Worker placement][placement]

## Low priority: change detach timing only after measuring remote restores

Earlier detach can release scarce disk after a durable upload. It also removes a local copy that could serve a subsequent restore. The snapshot Garage stores one copy across two nodes. Losing one node makes its partitions unavailable. Coder and reviewer actor objects can expire 24 to 48 hours after upload. An expired session may start fresh, which belongs in a separate latency group. [Detach conditions][patch] · [Garage availability and expiry][store]

First verify both Garage roles and the bootstrap read/write grant. Compare a disposable session resumed before detach with one resumed after confirmed detach. Verify session continuity in each case. Record local disk reclaimed and send-to-response latency alongside remote bytes read. Keep the existing delay unless the disk saving justifies the measured restore cost. This audit changes documentation only. Reverting it removes the report and leaves stored snapshots and runtime settings intact. [Store readiness][ready]

[placement]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/README.md#L201-L210
[capacity]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/nodes/cap-ate.sh#L4-L17
[patch]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/substrate/resources/kustomization.yaml#L181-L195
[test]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/substrate/resources/resources_test.py#L65-L77
[scrape]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/prometheus/resources/prometheus.yml#L251-L264
[panel]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L1210-L1219
[controller]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/deploy/values.yaml#L125-L135
[recovery]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/README.md#L2550-L2587
[claim]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/README.md#L2507-L2516
[schema]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/crds/api.kagent.dev_harnesses.yaml#L178-L188
[idle]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/values.yaml#L712-L714
[template]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/discord-explorer.yaml#L121-L125
[store]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/README.md#L813-L839
[ready]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/README.md#L844-L855
[restart]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/docs/forks.md#L49
