# Home cluster

For the request path, storage layout and planned changes, see the [cluster architecture](ARCHITECTURE.md).

## Layout

```
projects/home-cluster/      this directory: bootstrap scripts, nodes/, the root kustomization,
                            and the hand-applied root (factory-root-application.yaml, root/)
  platform/<component>/     Application, resources/ and, for a first-party chart, chart/
projects/factory/           the software factory, with its databases (db/, temporal-db/) and buckets/
projects/<service>/         services: grimoire (data/), home-assistant, hindsight, hindsight-discord, ...
```

`factory-root` syncs [root/](root/). Its `factory`
Application syncs this directory, and
[platform/kustomization.yaml](platform/kustomization.yaml) lists every
Application. The [platform index](platform/README.md) describes each
component.

## Operator inputs

Before bootstrap, provide the following inputs.

1. **1Password Connect server** `factory` with read access to the `k8s-homelab`
   vault. Its credentials file and an access token are the inputs to
   `bootstrap-gitops.sh`. They are credentials for the secret broker itself, so
   they cannot come from the broker.
2. **1Password item** `k8s-homelab/factory-cloudflare-api-token`, with a field
   `CLOUDFLARE_API_TOKEN` holding a Cloudflare API token that has:
   Account: Cloudflare Tunnel:Edit; Zone `jomcgi.dev`: DNS:Edit and Zone:Read.
3. **DHCP reservations** for node-1 (192.168.4.80), node-2 (192.168.4.81) and node-3 (192.168.4.76).
   Dedicated k3s agent (`worker-1`, `worker-2`) and storage (`storage-1`) nodes
   also use router DHCP reservations; `bootstrap-nodes.sh` reads their IPv4
   addresses from operator SSH `HostName` entries, adds those of the agents that
   the cluster has, and writes
   `/etc/factory/firewall-peers.d/10-agents.nft` via `nodes/firewall-peers.sh`.

## GKE hub (retired)

Joe retired the GKE hub `homelab-hub` on 2026-11-25
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-262#comment-12127)).
Every workload is scaled to zero and both node pools hold zero nodes. History
is a Postgres snapshot restore, not a live copy. The hub's Authentik, MCP
gateway, agent tools, embeddings, reminders, changelogs, NHS digests and
Trips are dropped. `jomcgi.dev/*` belongs to the site Worker, so a retired
path returns the site's 404 page
([HOME-261](https://factory-plan.jomcgi.dev/factory/issue/HOME-261)).

Kept state, all in project `h0melab`:

| State | Where |
| --- | --- |
| Final database backups, taken 2026-11-25 | `gs://h0melab-cnpg-backups` (`authentik-pg`, `context-forge-pg`, `monolith-pg`), with WAL archive |
| Disk snapshots | `hub-retire-*-20261125`, label `purpose=hub-retire`, one for each of the five PV disks |
| Volumes | Five PVs, reclaim policy Retain, unattached |
| Other buckets | `h0melab-ember-bases`, `h0melab-grimoire-sourcebooks` |

To restore, resize both node pools (`core-e2` to 1 node; `ember-bricks` to
autoscaling 1 to 3), set `cnpg.io/hibernation=off` on the three CNPG
clusters and scale `argocd-application-controller` to 1. Argo CD then
restores the replicas from git. To read old data without the hub, restore a
backup into a throwaway CNPG cluster.

`auth.`, `private.`, `friends.` and `mcp.jomcgi.dev` have no DNS records.
#8720 deleted the hub directories; tag `hub-final` keeps them. Still to
remove: the hub's Cloudflare tunnel and the monitors for the hub health paths
([HOME-865](https://factory-plan.jomcgi.dev/factory/issue/HOME-865)).

## Bootstrap and rebuild

The scripts run from node-1, with SSH and root access on the nodes.
After a failure, correct the cause and run the step again. Step 3 stops when the
cluster has an ArgoCD Application, because ArgoCD owns the cluster from then on.
To restore or rotate the two 1Password Secrets after that, run step 3 with
`--secrets-only`. The host firewall admits only the node IPs and the
tailnet, so reach node-1 over Tailscale and run them there; another LAN
machine cannot reach the nodes.

```bash
# 1. Wipe a node's previous install (destructive; confirm with its hostname).
ssh node-2 'sudo bash -s -- --yes node-2' < projects/home-cluster/nodes/reset-node.sh

# 2. Install or upgrade k3s and gVisor on all nodes; writes ~/.kube/factory.yaml.
projects/home-cluster/nodes/bootstrap-nodes.sh

# 3. Hand the cluster to ArgoCD (once).
OP_CREDENTIALS_FILE=~/factory-1password-credentials.json \
OP_CONNECT_TOKEN=... \
  projects/home-cluster/bootstrap-gitops.sh

# 4. Generate Agent Substrate's CAs, JWT keys and snapshot-store key (once).
projects/home-cluster/bootstrap-substrate.sh
```

Nodes register after step 2 but stay NotReady: there is no CNI yet. Step 3
installs Cilium first, then creates the two 1Password bootstrap Secrets,
installs Connect and ArgoCD from this repository's charts, and applies
`factory-root-application.yaml`. From then on, merged changes under
`projects/home-cluster/platform/` deploy automatically, and ArgoCD adopts the
Cilium, Connect and ArgoCD installs. On a new cluster, `argocd-server` starts
late: it waits for the trust bundle that the `edge` Application makes.

For the HOME-463 rollout, wait for the collector DaemonSet with the audit
pipeline to roll out. On each node, allocating the `/var/lib/ate` image
alongside the original tree must leave more than 10% of nodefs free. The
image is 25% of the root filesystem, at least 32 GiB and at most 64 GiB.
To set one node's size, run `ATE_IMAGE_GIB=<n> bash nodes/cap-ate.sh` on
that node as root. The tree must fit in the formatted image in both bytes
and inodes. The bootstrap checks capacity before stopping k3s. A smaller
existing image grows online (`fallocate`, `losetup -c`, `resize2fs`) after
the same host check. A larger existing image keeps its size. Run step 2 from the first node, check that each server
rejoins healthy before continuing, then verify audit events from each
server in Honeycomb.

To upgrade k3s or gVisor, change the pins in `nodes/install-node.sh` and rerun
step 2. etcd loses its quorum when two of the three servers are down, so step 2
changes one server at a time:

```mermaid
flowchart TD
  ask[Ask each server for its cluster]
  install[Install one server]
  check[Wait for its API and a new heartbeat]
  agents[Install the agents and storage nodes, one at a time]
  stop[Stop, and leave the other nodes as they are]
  ask -->|all answer: the next one| install
  ask -->|one does not answer: that one| install
  ask -->|more do not answer: one whose k3s is stopped| install
  ask -->|not one cluster, or no safe next server| stop
  install --> check
  check -->|works| ask
  check -->|not after some five minutes| stop
  ask -->|all are installed| agents
```

An installation can block for 15 minutes or more when etcd has no quorum. After
you repair the node that stopped a run, rerun step 2.
`AGENTS="" STORAGE_NODES=""` skips the dedicated nodes. The firewalls still
admit a skipped node until its Node is deleted.

If the first server lost its etcd data, step 2 stops before it changes another
server, because an installation would start a second cluster there. When its unit
starts again, k3s does the same by itself, or it crashes. Bring the server back
into the old cluster:

1. Run `sudo systemctl disable k3s` on it, and reboot it. Its containers survive
   a stop of k3s, and they must be gone before their replacements start.
2. Delete its Node from a working server. k3s then removes the old etcd member.
3. Delete `/var/lib/rancher/k3s/server/db/etcd` on it.
4. Join it to the working server with `nodes/install-node.sh join`. The token is
   in `/var/lib/rancher/k3s/server/token` of that server.
5. Rerun step 2.

If another server lost its etcd data, k3s refuses to join it with "duplicate
node name found". Do steps 1, 2 and 3 on it, then step 5.

KSM is off on every node (`nodes/ksm-off.sh`, `nodes/factory-ksm.conf`): the
script writes 0 to `/sys/kernel/mm/ksm/run` and installs a `systemd-tmpfiles`
entry that does the same at each boot. Node-1 has the `qemu-system-common`
package, whose `qemu-kvm.service` turns KSM on at boot (`KSM_ENABLED=AUTO`), so
there the script also installs a drop-in (`nodes/factory-ksm-qemu.conf`) that
writes 0 after that unit's init. `install-node.sh` runs the script. To change
only KSM on a running node, copy the three files to it and run `sudo ./ksm-off.sh`.
To undo, delete `/etc/tmpfiles.d/factory-ksm.conf` and
`/etc/systemd/system/qemu-kvm.service.d/10-factory-ksm.conf`, run
`systemctl daemon-reload`, and write 1 to the sysfs file.

Every node caps Intel P-state turbo boost at 75% (`~3.3 GHz` on i5-12500T) and
sets `energy_performance_preference` to `balance_power` (`nodes/thermal-cap.sh`,
`nodes/factory-thermal.conf`). The script writes both sysfs values immediately
and installs a `systemd-tmpfiles` drop-in that applies them at every boot so the
micro chassis stay cool under sustained Bazel/RBE bursts. To apply only the
thermal cap on a running node, copy `thermal-cap.sh` and `factory-thermal.conf`
to it and run `sudo ./thermal-cap.sh`. To undo, delete
`/etc/tmpfiles.d/factory-thermal.conf`, write `100` to
`/sys/devices/system/cpu/intel_pstate/max_perf_pct`, and write
`balance_performance` to
`/sys/devices/system/cpu/cpu*/cpufreq/energy_performance_preference`.

Every node disables PCIe ASPM (`nodes/aspm-off.sh`, `nodes/factory-aspm.cfg`).
Dell's BIOS enables `ASPM L1`, `L1.1` and `L1.2` on the Realtek RTL8168h NIC
while setting the ACPI FADT `NO_ASPM` flag, which stops `r8169` from clearing
ASPM (`can't disable ASPM; OS doesn't have ASPM control`) and causes TX
watchdog hangs and host lockups under heavy traffic. `aspm-off.sh` installs
`/etc/default/grub.d/99-factory-aspm.cfg` with
`pcie_aspm=force pcie_aspm.policy=performance` and runs `update-grub` when the
drop-in changes. Reboot one server at a time by the steps below for the kernel
flags to take effect, then check that `sudo lspci -vv -d 10ec:8168` reports
`ASPM Disabled`. To apply only the ASPM fix on a running node, copy
`aspm-off.sh` and `factory-aspm.cfg` to it, run `sudo ./aspm-off.sh`, and reboot
that node by the same steps. To undo, delete
`/etc/default/grub.d/99-factory-aspm.cfg`, run `sudo update-grub`, and reboot.

Every server installs the Ubuntu 24.04 HWE kernel (`nodes/hwe-kernel.sh`,
`linux-generic-hwe-24.04`) to move past the GA `6.8.0-155` kernel series, which
suffered silent hard lockups and `r8169` TX timeouts on joining servers even
with ASPM disabled. Reboot one server at a time by the steps below. To undo,
select the previous `6.8.0-*` entry in GRUB and remove
`linux-generic-hwe-24.04`.

Reboot one node at a time by these steps. Two reboots without them on
21 December 2026 lost the newest writes of `temporal-db` (HOME-2556).

1. Wait until every server is Ready, so etcd keeps quorum without this node, and
   until Garage has [both copies](#replication-and-consistency) of each partition.
2. Wait until this query is 1 for `authentik-pg`, `factory-db` and
   `temporal-db`: `max by (cluster) (cnpg_pg_wal_senders_streaming)`. After a
   restart of its node, a replica is stale until it streams again.
3. Drain the node: `kubectl drain <node> --ignore-daemonsets --delete-emptydir-data`.
   The drain first moves each Postgres primary to its replica, and waits while
   the replica does not stream.
4. Reboot the node. When it is Ready again, run `kubectl uncordon <node>`.

Joining servers stream kernel messages (`KERN_INFO` and above, loglevel 6) to
the first server over UDP port 6666 (`nodes/netconsole-setup.sh`,
`nodes/factory-netconsole.service`), where `factory-netconsole-recv.service`
(`nodes/factory-netconsole-recv.py`) records them in the systemd journal so
panics, lockups and MCEs survive silent host freezes. The host firewall admits
UDP 6666 only from `@nodes` on `enp*`. Read captured logs on the first server
with `journalctl -u factory-netconsole-recv -n 100`. To undo, disable and remove
`factory-netconsole.service` (joining servers) or `factory-netconsole-recv.service`
(first server) and run `sudo modprobe -r netconsole`.

Every node arms its hardware watchdog (`iTCO_wdt` on Intel PCH, `sp5100_tco` on
AMD FCH) with a 60 s systemd runtime timeout (`nodes/watchdog-load.sh`,
`nodes/factory-watchdog-load.service`, `nodes/factory-watchdog.conf`) and panics
into a 10 s automatic reboot on kernel soft or hard lockups
(`nodes/99-factory.conf`). Ubuntu's versioned
`/usr/lib/modprobe.d/blacklist_linux_*.conf` deny-lists watchdog modules from
`systemd-modules-load`, so `factory-watchdog-load.service` runs
`/usr/local/libexec/factory-watchdog-load.sh` on boot and reloads systemd to arm
`/dev/watchdog0`.
`kernel.hung_task_panic` stays 0 so transient NVMe I/O stalls do not cause false
reboots. `install-node.sh` installs these files; to apply only the watchdog and
sysctl settings on a running node without restarting k3s, copy the four files
to it and run:

```bash
sudo install -m 0644 99-factory.conf /etc/sysctl.d/99-factory.conf
sudo sysctl --system >/dev/null
sudo rm -f /etc/modules-load.d/factory-watchdog.conf
sudo install -D -m 0755 watchdog-load.sh /usr/local/libexec/factory-watchdog-load.sh
sudo install -D -m 0644 factory-watchdog-load.service /etc/systemd/system/factory-watchdog-load.service
sudo install -D -m 0644 factory-watchdog.conf /etc/systemd/system.conf.d/factory-watchdog.conf
sudo bash watchdog-load.sh
sudo systemctl daemon-reload
sudo systemctl enable factory-watchdog-load.service
```

To undo on a node, disable and remove
`/etc/systemd/system/factory-watchdog-load.service`,
`/etc/systemd/system.conf.d/factory-watchdog.conf` and
`/usr/local/libexec/factory-watchdog-load.sh`, run
`sudo systemctl daemon-reload`, and revert `/etc/sysctl.d/99-factory.conf` with
`sudo sysctl --system`. The loaded watchdog module (`iTCO_wdt` or `sp5100_tco`)
stays loaded until reboot (with `/sys/class/watchdog/watchdog0/state` set to
`inactive`).

To turn off zram swap and pod swap, remove them from `nodes/` first. Then, on
each node, delete the files that `install-node.sh` installed, because a rerun
does not remove them, and release the device:

```bash
ssh node-2 'sudo rm -f /etc/systemd/zram-generator.conf \
  /var/lib/rancher/k3s/agent/etc/kubelet.conf.d/50-swap.conf \
  /etc/systemd/system/k3s.service.d/10-gogc.conf &&
  sudo systemctl daemon-reload && sudo swapoff /dev/zram0'
```

Rerun step 2 to restart k3s without them. Without the generator configuration,
no zram swap starts at the next boot.

Every node caps persistent `systemd-journald` disk usage at 500 MiB via
`nodes/factory-journald.conf` (`/etc/systemd/journald.conf.d/factory-journald.conf`).
To apply only the journal cap on a running node, copy the file and run
`sudo systemctl restart systemd-journald`. To undo, remove the drop-in and
restart `systemd-journald`.

To change only the host firewall, check the new `nodes/factory-firewall.nft` on
each node with `sudo nft -c -f factory-firewall.nft`. Then copy it to
`/etc/factory/firewall.nft` and run `sudo systemctl reload factory-firewall`;
k3s keeps running. A reload swaps the rules in one nft transaction, so a file
that does not load leaves the running rules in place. The next boot reads that
file again, and starts without the firewall. Do not use `restart`: it deletes
the table first. Rerunning step 2 also checks and applies the file, but
restarts k3s on each server, one at a time. To turn the
firewall off on a node, run
`ssh node-2 'sudo systemctl disable --now factory-firewall'`. Stopping the unit
deletes only its own table. Add a node IP to the `nodes` set in
`nodes/factory-firewall.nft` before the node joins.

A lost cluster is rebuilt with steps 2 to 4. If the off-site backup mirror was
active, first do step 1 of its
[restore guide](platform/backup-mirror/README.md#after-the-loss-of-the-cluster).
Without that step, the databases start empty. The rebuild recreates everything in
Git and new Substrate keys, but not Substrate's state: its PostgreSQL (actors,
templates, atespaces) and its actor snapshots have no backup yet, so they are
lost with the cluster or with the node holding their volume. The Substrate
CRDs, namespaces and snapshot volume are marked `Delete=false`, so deleting
or renaming the ArgoCD Application does not remove them.

Kubernetes Secrets are encrypted at rest (`secrets-encryption: true` in
`nodes/k3s-config.yaml`). etcd snapshots are encrypted with the cluster token
on each server (`/var/lib/rancher/k3s/server/token`); keeping a copy off the nodes is part of
the [backup plan](ARCHITECTURE.md#direction).

## Agent nodes

Agent workloads run only on agent nodes, the nodes with the label
`factory.jomcgi.dev/agents=true`. Joe asked for this on 2026-12-03. On that
day, coder and reviewer workers, atelet snapshot uploads and session
restores ran on the operator workstation node. They filled the I/O of its
single NVMe disk, which also serves etcd, a two-copy Garage replica and a
Postgres replica. etcd slowed, and `kubectl exec`, `port-forward` and
API-to-kubelet calls failed.

The agent nodes are the joining servers and dedicated k3s agents (`worker-1`, `worker-2`). Dedicated storage nodes (`storage-1`) join as k3s agents labelled `factory.jomcgi.dev/storage=true` and tainted `factory.jomcgi.dev/storage=true:PreferNoSchedule` without the agent-pool label (`FACTORY_AGENT_NODE=false FACTORY_STORAGE_NODE=true`), keeping coder, Bazel, and ordinary Deployment workloads off storage disks. The first server, the operator workstation node, is not an agent node. The three servers stay k3s servers and embedded etcd members; dedicated agents and storage nodes join via `install-node.sh agent` with `nodes/k3s-agent-config.yaml` and systemd drop-ins under `/etc/systemd/system/k3s-agent.service.d/`.

```mermaid
flowchart LR
  subgraph WS["operator workstation node (no label)"]
    ws1[k3s server + etcd]
    ws2[Garage two-copy replica, Postgres replicas]
    ws3[T3 relay, operator sessions]
    ws4[DaemonSets: Cilium, collector, ate-exporter, drive-exporter, atelet]
  end
  subgraph AG["agent nodes: factory.jomcgi.dev/agents=true"]
    ag1[k3s server + etcd]
    ag2[WorkerPool workers: coder, reviewer, planner, Bosun, Discord, INTSEC, Fable, Arbiter, spikes]
    ag3[Bosun browser]
    ag4[snapshot Garage, one pod per node]
    ag5[Garage two-copy replicas, Postgres replicas, DaemonSets]
  end
  CP[Substrate API, controller, PostgreSQL; factory services] -.->|any node| WS
  CP -.->|any node| AG
```

| Workload | Placement | Set in |
| --- | --- | --- |
| Factory WorkerPools and the Bosun browser | required label | `workers.agentNodeLabel` in the [factory chart](../factory/chart/values.yaml) |
| Reviewer WorkerPool (`homelab-reviewer`) | preferred label (weight 100): agent nodes first, the workstation node when they are full | `agents.reviewer.worker.agentNodes: preferred` in the [factory chart](../factory/chart/values.yaml) (Joe, 2026-12-04, [HOME-1659](https://factory-plan.jomcgi.dev/factory/issue/HOME-1659#comment-25241)) |
| Substrate spike pools (`microvm-spike`, `gvisor-fork`) | required label | [microvm-spike.yaml](platform/substrate/resources/microvm-spike.yaml), [kvm-pool.yaml](platform/substrate/gvisor-fork/kvm-pool.yaml) |
| atelet DaemonSet | every node | Substrate terminates an actor through the atelet on the node it last ran on. Without one there, `DeleteActor` fails with `no atelet pod found on node` and the session stays DELETING (HOME-1516). With no worker on the node, the atelet starts no actor |
| Snapshot Garage (`garage-snapshots`) | required storage label (`storage-1`) | [garage-snapshots.yaml](platform/garage/resources/garage-snapshots.yaml) |
| ate-api-server, ate-controller, Substrate PostgreSQL, kagent, factory services | any node | no change |
| ate-exporter | every node | It reads `/var/lib/ate`, which keeps old state on a node that left the pool |
| drive-exporter | every node | It reads the health of the node's own drives |

A label, not a taint on the workstation node: a taint keeps out every pod
without a toleration, so the Garage and Postgres replicas and each
DaemonSet there would need one. The label limits only the agent workloads,
which this repository owns. The affinity is
`requiredDuringSchedulingIgnoredDuringExecution`: with no agent node, agent
pods stay Pending; they never fall back to the workstation node. Only the
reviewer pool falls back. A reviewer worker on the workstation node does
the same disk work as on an agent node: the local atelet checkpoints each
idle session to `/var/lib/ate`, uploads the snapshot, and restores it on the
next send.

The labels and storage taint in Git: `nodes/k3s-agent-pool.yaml` and
`nodes/k3s-storage-pool.yaml` are k3s drop-ins. `install-node.sh` installs them
to `/etc/rancher/k3s/config.yaml.d/` when `FACTORY_AGENT_NODE=true` or
`FACTORY_STORAGE_NODE=true`. k3s applies `node-label` and `node-taint` only
when a node registers, so a node that is already in the cluster gets the live
label and taint from `kubectl`.

Make the live labels and storage taint match Git. Run this on the operator
workstation node, with a kubeconfig that can patch nodes:

```bash
ws="$(hostname -s)"
kubectl get nodes -l '!factory.jomcgi.dev/storage' -o name | grep -vx "node/${ws}" |
  xargs -I{} kubectl label {} factory.jomcgi.dev/agents=true --overwrite
kubectl label node "${ws}" factory.jomcgi.dev/agents-
kubectl taint nodes -l factory.jomcgi.dev/storage=true \
  factory.jomcgi.dev/storage=true:PreferNoSchedule --overwrite
kubectl get nodes -L factory.jomcgi.dev/agents,factory.jomcgi.dev/storage \
  -o custom-columns='NAME:.metadata.name,AGENTS:.metadata.labels.factory\.jomcgi\.dev/agents,STORAGE:.metadata.labels.factory\.jomcgi\.dev/storage,TAINTS:.spec.taints'
```

### First rollout

1. Label the agent nodes (the command above). Without the label, every
   agent WorkerPool pod stays Pending after the sync.
2. Sync. Each WorkerPool rolls its workers onto agent nodes. `atelet` stays on
   every node, including the workstation node, so `DeleteActor` can terminate
   actors on any node (HOME-1516). Sessions on a worker that is replaced crash
   and recover through the reaper (factory ARCHITECTURE.md, "Worker reaper").
3. The snapshot Garage goes from three pods to two. Its PVCs use
   `local-path`, so a PV stays on the node that first ran the pod. If a pod
   stays Pending because its PV is on the workstation node, delete that
   pod's two PVCs and then the pod. The StatefulSet makes new volumes on an
   agent node. Also delete the PVCs of `garage-2`, which no pod uses now:

   ```bash
   kubectl -n garage-snapshots get pod,pvc -o wide
   kubectl -n garage-snapshots delete pvc meta-garage-<n> data-garage-<n>
   kubectl -n garage-snapshots delete pod garage-<n>
   kubectl -n garage-snapshots delete pvc meta-garage-2 data-garage-2
   ```

   No snapshot is lost: Substrate does not use this Garage before its
   cutover. If `garage status` shows a layout that names a node that is
   gone, replace that node as [Object storage](#object-storage) describes.
4. Check: `kubectl get pods -A -o wide -l ate.dev/worker-pool` shows only agent
   nodes (except `homelab-reviewer` when agent nodes are full), and
   `kubectl -n ate-system get pods -l app=atelet -o wide` shows one pod on
   every node.

The `/var/lib/ate` image on the workstation node stays mounted for the local
`atelet`, which handles any fallback reviewer actors or `DeleteActor` cleanup
on that node.

### Join or leave the pool

- **Join.** Label the node (`kubectl label node <name>
  factory.jomcgi.dev/agents=true`). For a rebuilt joining server,
  `bootstrap-nodes.sh` adds the label. Then set the snapshot Garage's
  `replicas` and `NODES` in `garage_init.py` to the new number of agent
  nodes, and assign the new Garage node in its layout (garage-init does not
  change an existing layout).
- **Leave.** Remove the label (`kubectl label node <name>
  factory.jomcgi.dev/agents-`). `atelet` stays running on that node so
  `DeleteActor` can finish cleanup (HOME-1516). Delete the worker pods on that
  node (`kubectl delete pod -A -l ate.dev/worker-pool --field-selector spec.nodeName=<name>`):
  their pools start them on the other agent nodes. Running pods otherwise
  stay, because the affinity is checked only at scheduling. To keep a
  joining server out after a rebuild, change `bootstrap-nodes.sh`.

## Retire a lost factory node

Before fencing, open an authorized SSH session on a surviving factory k3s
server (for example, node-2 when retiring node-1). The bootstrap kubeconfig
points to node-1. Use the surviving server's local API and credentials for
the entire procedure. In that shell run:

```bash
factory_kubectl() { sudo k3s kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml --server=https://127.0.0.1:6443 "$@"; }
factory_kubectl get --raw=/readyz
factory_kubectl get nodes -o wide
```

Proceed only if readiness returns `ok` and the Node names and addresses match
the factory inventory. Keep this shell open for the commands below.

1. Match the factory Node to the physical host using inventory. Disconnect its
   power and keep it disconnected, or verify power-off through independent
   management and prevent restart. Record the host identifier, fencing method,
   verification time and operator in the incident.
2. Before removing the Node, capture its name and UID, the affected pod names,
   namespaces and UIDs, and the recovery hold for each affected issue. Set
   `NODE` and `ISSUE` to the identified Node name and issue key.

   ```bash
   factory_kubectl get node "$NODE" -o custom-columns=NAME:.metadata.name,UID:.metadata.uid
   factory_kubectl get pods -A --field-selector "spec.nodeName=$NODE" -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,UID:.metadata.uid
   factory_kubectl -n factory exec deploy/factory-connector -- connector recovery inspect "$ISSUE"
   ```

   Match the hold's session and historical attempts to the workers. Record how
   every possible execution copy, including copies under historical principals,
   was fenced and how retired or in-flight dispatchers were quiesced.
   **Stop before Node deletion or recovery confirmation if any fence is unproven.**
   A `NotReady` Node, missing pod or `READY` session can coexist with a running worker.
3. Verify the Node still has the recorded UID, then remove the fenced Node with
   `factory_kubectl delete node "$NODE"`. Keep the host and old dispatchers fenced.
4. Inspect again. For each affected `pending` hold, verify its snapshot still
   matches the evidence and wait until `NotBefore`. Set `HOLD_ID` and `HASH` from
   its exact `ID` and `Fingerprint`, and `EVIDENCE` to the incident reference.
   Choose `ACTION=retry` for replacement or `ACTION=cancel` to close the target
   without replacement.

   ```bash
   factory_kubectl -n factory exec deploy/factory-connector -- \
     connector recovery confirm-fenced "$HOLD_ID" --fingerprint "$HASH" \
     --action "$ACTION" --by "$USER" --evidence "$EVIDENCE" --confirm-all-copies-fenced
   ```

   Inspect again to verify the connector revalidated the `attested` hold and
   marked it `consumed`. If the fingerprint changes, reconcile the new snapshot
   with the fencing evidence before confirming. Keep old copies fenced after consumption.

## Node disk cleanup

Build and test leftovers on the node-1 workstation filled its root filesystem
on 2026-11-23, and the kubelet tainted the node for disk pressure.
The disk filled again on 2026-11-28 (88%): the Go cache was 14 GiB of
recently used files, and idle Claude Code session directories held 43 GiB.
[`nodes/node-disk-gc.sh`](nodes/node-disk-gc.sh) removes only Go build cache
files, Bazel disk cache files, old test directories (`/tmp/pgdata*` and
`/tmp/tmp*`), and idle Claude Code session directories
(`/tmp/claude-<uid>/<project>/<session>`). It does nothing until you pass
`--apply`. Run it as the node operator, never as root:

```bash
projects/home-cluster/nodes/node-disk-gc.sh          # list what it would remove
projects/home-cluster/nodes/node-disk-gc.sh --apply  # remove it
```

On node-1 a timer runs it with `--apply` every 6 h. Install or update it:

```bash
sudo install -D -m 0755 projects/home-cluster/nodes/node-disk-gc.sh /usr/local/libexec/node-disk-gc.sh
sudo install -m 0644 projects/home-cluster/nodes/node-disk-gc@.service \
  projects/home-cluster/nodes/node-disk-gc@.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now node-disk-gc@"$USER".timer
journalctl -u node-disk-gc@"$USER" -n 20   # the last run
```

Options `--go-days` (3), `--tmp-hours` (12), `--bazel-days` (7) and
`--scratch-days` (3) set the age limits. A session directory goes only when no
file in it changed in `--scratch-days`. `--go-max-gib` (4) caps the Go cache:
Go refreshes a file's time each time a build uses it, so the script then
removes the oldest files until the cache fits. Each option is a whole number of
at most 6 digits, and `--tmp-hours` and `--scratch-days` must be at least 1.
The check is exact: with `--go-days 3`, a file 2.9 days old stays. The Go fuzz
corpus (`fuzz/`) always stays. `GOCACHE`, `BAZEL_DISK_CACHE`, `GC_TMP_DIR` and
`GC_SCRATCH_DIR` (default `<GC_TMP_DIR>/claude-<uid>`) set the paths. A session
root that is missing, not owned by the caller, or holds the home directory is
skipped. Only `<project>/<session>` directories match, with a project name that
starts with `-` and a UUID session name, so other trees in the root (such as
`bundled-skills/` or a virtualenv) stay. Session directories get the same
in-use and mount checks as test directories. A Claude Code session does not
keep its scratchpad open, so a session idle for more than `--scratch-days`
loses its scratch files. The timer runs with the default `GOCACHE`. The script uses real paths: it resolves `GC_TMP_DIR` first, and it
skips a Go cache or Bazel disk cache that is the home directory or holds it
(the Bazel path must also be named `disk_cache` after symlinks). `HOME` must be an
absolute path.

A test directory stays when any of these is true. The script checks every
process that the caller can read:

- A file in it is newer than the age limit.
- A process has a file in it open, or has it as its working directory or
  executable.
- A process maps a file from it (`/proc/PID/maps`), such as a library.
- A command-line argument or an environment value (for example `TMPDIR`)
  names it.
- A process has bound a unix socket path in it (`/proc/net/unix`).
- A postgres process names it.
- A mount point is the directory or lies under it (`/proc/self/mountinfo`).
- It is the source of a bind mount: another mount of the same filesystem shows
  the directory, or a path inside it, or a path that holds it. A mount of the
  whole filesystem counts, so the script keeps too much, never too little.
- Its name holds a newline.
- It holds a subdirectory that the caller cannot read. With `--apply`, the
  script opens each one with `chmod`, runs the age check again, and puts the
  old modes back if it keeps the directory. A dry run keeps it and says so.

The scan runs again right before each removal when the last scan is more than
2 s old. Removal does not cross a mount point. If it cannot remove a directory,
it prints `failed: <directory>` and goes on.

Known gaps:

- The script cannot see a process that another user runs.
- It cannot see a process that holds a directory only by a relative path (a
  unix socket bound with a relative path, or a relative argument after a
  `chdir`).
- It cannot see a process that is not dumpable (a setuid program).
- It reads its own mount table, so it cannot see a mount in another mount
  namespace.
- It matches command-line and environment text as written, so text that names
  the directory through a symlink does not match. Open files, working
  directories and mappings are real paths, so they do.

The script refuses to run as root, with no exception. It reads its user ids
from `/proc/self/status`, so neither the environment nor a program named `id`
can change them.

## Repo root sync

The repo root on the session host (`~/repos/homelab`) stays clean on `main`.
Sessions work in worktrees, so nothing else moves the root, and it goes stale.
[`nodes/repo-root-sync.sh`](nodes/repo-root-sync.sh) fetches `origin/main` and
fast-forwards the root. It skips, and prints why, when the root is not on
`main`, has tracked changes, or is in a merge or rebase. It never merges,
resets or stashes. Untracked files do not block it. A timer runs it every
5 minutes as a user unit, so no root access is needed:

```bash
install -D -m 0755 projects/home-cluster/nodes/repo-root-sync.sh ~/.local/libexec/repo-root-sync.sh
install -D -m 0644 -t ~/.config/systemd/user \
  projects/home-cluster/nodes/repo-root-sync.service projects/home-cluster/nodes/repo-root-sync.timer
systemctl --user daemon-reload
systemctl --user enable --now repo-root-sync.timer
journalctl --user -u repo-root-sync -n 20   # the last runs
```

Run these from a worktree, not the root. Set `REPO_ROOT` to sync another path.
To remove the timer, run `systemctl --user disable --now repo-root-sync.timer`,
delete the installed unit files and script, and run `systemctl --user daemon-reload`.

## Network policy

Ordering matters inside an Application. A pod that starts before its policy
exists is dropped until the policy lands; for a Job that can mean failing
outright. Envoy Gateway's certgen Job is a Helm pre-install hook, which ArgoCD
runs before any ordinary resource, so its policy is a PreSync hook as well.
Authentik's policies carry an earlier sync wave than its secret Job.

A backend behind the edge Gateway needs an egress rule on the Envoy proxy
(`projects/home-cluster/platform/edge/chart/templates/network-policy.yaml`) and an
ingress rule from the proxy in its own namespace.

To see what a policy drops:

```bash
KUBECONFIG=~/.kube/factory.yaml kubectl -n kube-system exec ds/cilium -c cilium-agent -- \
  hubble observe --verdict DROPPED -f
```

That shows one node; run it against each agent pod for the whole cluster.

## Dependency updates

Follow [Renovate operations](platform/renovate/chart/README.md) for the current
credential, the manual run and the required checks.

## factory.jomcgi.dev

Keep the edge OIDC Secret populated throughout a rollout and retain the permanent sentinel route while changing application routes.

To publish another hostname, change these together in one PR: the hostname
list in `projects/home-cluster/platform/edge-tunnel/resources/route.yaml`, the
`factory-edge` provider's `redirect_uris` in
`projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-auth.yaml`, the app's
HTTPRoute on `edge/edge` and its namespace in `routeNamespaces`, its hostname
ownership rule in `edge-admission`, and the proxy egress and backend ingress policies. A route
that needs the access token uses the shared OIDC template in a policy in
`edge`, with a ReferenceGrant in the backend namespace. Token forwarding
stays off the gateway-wide policy.

To take the edge down, pause the automated sync of `factory-root` and
`factory`, which would make a deleted Application again. Delete the
`edge-tunnel` Application first, so nothing is published while the rest goes,
then `authentik` and `edge`, and `edge-admission` last. Keep
`cloudnative-pg`, which also runs the other databases. If Envoy Gateway's
controller goes before its Gateway, the `edge` GatewayClass keeps its
finalizer; clear it by name. The admission policies and bindings, the
`authentik-pg` database and `authentik/authentik-secrets` (which holds
`AUTHENTIK_SECRET_KEY`) carry `Delete=false`, so deleting their Applications
leaves them. Delete the `factory-edge-*` guards by name once the edge is gone,
and the database and the Secret once nobody needs the accounts. Keep the
`factory-t3-*` guards while T3 runs, because they protect its sockets. The
namespaces and CRDs stay behind.

The `factory-edge` tunnel, DNS object, Gateway and GatewayClass carry
`Prune=false,Delete=false`, because cfgate removes the tunnel or its records
from Cloudflare when they go. To remove them too, delete the `factory-edge`
Application first, or its self-heal makes them again. Keep the cfgate
controller running. Then delete `cloudflaredns/factory`,
`cloudflaretunnel/factory` and `gateway/cloudflare-tunnel` in
`cfgate-system`, in this order, and `gatewayclass/cfgate` last.

### Authentik first run

Authentik starts with no admin password, and the internet cannot reach the
setup flow. Set it up through a port-forward:

```bash
KUBECONFIG=~/.kube/factory.yaml kubectl -n authentik port-forward svc/authentik-server 9000:80
# open http://localhost:9000/if/flow/initial-setup/ and set akadmin's email and password
```

Then sign in at https://factory.jomcgi.dev. The first sign-in enrols a
second factor; choose TOTP. A WebAuthn key enrolled over the port-forward is
bound to `localhost` and fails on factory-auth.jomcgi.dev. The admin and user
interfaces are reachable only through the port-forward.

### T3 browser access

Node bootstrap installs the socket units on node-1. After verifying that the
admission guard is live, run
`sudo bash projects/home-cluster/nodes/install-t3-socket.sh --activate`
on node-1. The installer creates an empty `t3-relay` group at GID 65532 for
the relay and starts the socket without restarting k3s.

Publish the hostname in the tunnel only after the relay Deployment is
available, the socket accepts connections, and the production admission guard
denies a non-relay socket mount.

The relay mounts only the dedicated socket directory and has no network egress.
T3 listens on `127.0.0.1:3773`. Tailscale Serve uses that listener for mobile.

Before use, check that unauthenticated requests to the UI, API and WebSocket
start sign-in, and that an authenticated `factory-operators` account without
`authentik Admins` receives 403. Confirm that an admin can pair and reconnect
from the browser, and that mobile pairing still works. To withdraw the
cluster relay, use `sudo systemctl disable --now t3-cluster.socket` and
`sudo systemctl stop t3-cluster.service`. Revert the Git change to withdraw
the route and DNS.

### kubectl through Authentik

| Authentik group | Access |
| --- | --- |
| `authentik Admins` | `cluster-admin` |
| `factory-kube-viewers` | Reads workloads, events and pod logs in the namespaces that `kube-access/resources/viewers.yaml` lists. No Secrets, ConfigMaps, exec, port-forward or writes. Lists namespaces and nodes |

To give a person read-only access, add their account to
`factory-kube-viewers` in the Authentik admin interface (through the
port-forward in "Authentik first run"). Do not list members in the
repository, because it is public. To remove access, remove them from the
group. Their current token stops working at the edge and the API server
within ten minutes, when kubelogin refreshes it.

Each person's kubeconfig:

```yaml
apiVersion: v1
kind: Config
clusters:
  - name: factory
    cluster:
      server: https://factory-kube.jomcgi.dev
users:
  - name: factory-authentik
    user:
      exec:
        apiVersion: client.authentication.k8s.io/v1
        command: kubectl
        args:
          - oidc-login
          - get-token
          - --oidc-issuer-url=https://factory-auth.jomcgi.dev/application/o/factory-kubectl/
          - --oidc-client-id=factory-kubectl
          - --oidc-extra-scope=email
          - --oidc-extra-scope=profile
          - --oidc-extra-scope=offline_access
        # Required by the v1 exec API. kubelogin signs in through the
        # browser, so it needs no terminal input.
        interactiveMode: Never
contexts:
  - name: factory
    context:
      cluster: factory
      user: factory-authentik
current-context: factory
```

Install kubelogin first (`kubectl krew install oidc-login`, or
`brew install kubelogin`). The first command opens a browser at
factory-auth.jomcgi.dev. Cloudflare's certificate is publicly trusted, so the
kubeconfig carries no CA.

The API server reads `nodes/authentication-config.yaml` from
`/etc/rancher/k3s/authentication-config.yaml`, and reloads it while it runs.
Adding or removing its `kube-apiserver-arg` in `nodes/k3s-config.yaml` needs
a k3s restart: rerun step 2 of "Bootstrap and rebuild". Because `kube-apiserver`
runs on the host network (bypassing CoreDNS) and the internal CA is generated
in-cluster, run [`nodes/sync-internal-auth.sh`](nodes/sync-internal-auth.sh)
from the first server (with `KUBECONFIG=~/.kube/factory.yaml`) so the API server
fetches Authentik's OIDC discovery and JWKS in-cluster through `edge-proxy`
instead of hairpinning through Cloudflare:

```bash
KUBECONFIG=~/.kube/factory.yaml projects/home-cluster/nodes/sync-internal-auth.sh
```

It reads `edge/svc/edge-proxy`'s ClusterIP and
`ClusterTrustBundle/factory-auth-internal`, writes
`/etc/rancher/k3s/authentication-config.yaml` with
`jwt[0].issuer.certificateAuthority` set (hot-reloaded without a k3s restart),
and maintains a managed `# factory-auth-internal` entry for
`factory-auth.jomcgi.dev` in `/etc/hosts` on every cluster server.
Rerunning `bootstrap-nodes.sh` invokes it automatically once the service and
bundle exist; rerun it manually after rotating `factory-auth-internal` or
recreating `svc/edge-proxy`. To revert to fetching through Cloudflare, run
`projects/home-cluster/nodes/sync-internal-auth.sh --revert`. A watch or
`logs -f` with no traffic for about 100 seconds ends at Cloudflare; run it
again.

### Pod Security

The API server reads `nodes/pod-security.yaml` from
`/etc/rancher/k3s/pod-security.yaml` at start. A namespace with no
`pod-security.kubernetes.io` label enforces `baseline`. The file exempts
`kube-system`, `ate-system`, `otel-collector`, `t3` and `t3-ate`; substrate
worker namespaces carry `pod-security.kubernetes.io/enforce: privileged` where
git declares them. The level applies when a pod is created, so a running pod is
not stopped. A change to the file needs a k3s restart: rerun step 2 of
"Bootstrap and rebuild". To allow one more namespace without a restart, set
its enforce label to `privileged` in git.

Two admission policies in `platform/pod-host-access/resources` also cover the
exempt namespaces. They refuse nothing. They warn the client and write a report
in the audit event of the request:

- `application-pod-host-access` reports host networking, host PID, host IPC,
  hostPath volumes and privileged containers. It skips only `kube-system`. A
  platform workload that needs a host path has it on the policy's list for its
  namespace. Add a new path there in the PR that adds the volume.
- `pod-image-digest` reports an image without a digest. It skips only the
  add-ons that k3s deploys by tag.

### kubectl from node-1

Node-1 operator sessions use the local k3s API. The node-1 helper asks k3s
for a ten-minute token for `kube-system/factory-node1-sessions`, then returns
the token and its expiry to kubectl. The account reuses the
`factory-sessions` roles. Its grants cover cluster reads, the tracker
relay, `pods/portforward` on `jomcgi-site-dev/site-preview-0` (HOME-877),
the named tracker Secret and read-only Prometheus queries. The
helper uses the root-only k3s kubeconfig with a fixed TokenRequest and
takes no arguments. Systemd exposes the helper over a root-owned Unix socket at
`/run/factory-session-token/token.sock` (`factory-session-token.socket` and
`factory-session-token@.service`), restricted to group `jomcgi` (`0660`). The
kubeconfig in `nodes/factory-session-kubeconfig.yaml` invokes the unprivileged
client `/usr/local/bin/factory-session-token-client`, which reads one
`ExecCredential` from that socket without `sudo`, so sandboxed shells with
`NoNewPrivs` work directly.
[Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-710#comment-9315)

After the `kube-access` Application reconciles, install the helpers, systemd
units and config from the reviewed revision. Run this on the operator host from
the repository root:

```sh
sudo install -o root -g root -m 0755 projects/home-cluster/nodes/factory-session-token.py /usr/local/sbin/factory-session-token
sudo install -o root -g root -m 0755 projects/home-cluster/nodes/factory-session-token-client.py /usr/local/bin/factory-session-token-client
sudo install -o root -g root -m 0644 projects/home-cluster/nodes/factory-session-token.socket /etc/systemd/system/factory-session-token.socket
sudo install -o root -g root -m 0644 projects/home-cluster/nodes/factory-session-token@.service /etc/systemd/system/factory-session-token@.service
sudo systemctl daemon-reload
sudo systemctl enable --now factory-session-token.socket
sudo install -D -o root -g root -m 0644 /var/lib/rancher/k3s/server/tls/server-ca.crt /etc/factory/k3s-server-ca.crt
sudo install -D -o root -g root -m 0644 projects/home-cluster/nodes/factory-session-kubeconfig.yaml /etc/factory/kube-session.yaml
KUBECONFIG=/etc/factory/kube-session.yaml kubectl auth whoami
KUBECONFIG=/etc/factory/kube-session.yaml bash projects/home-cluster/platform/kube-access/check-session-access.sh
```

Check that the username is
`system:serviceaccount:kube-system:factory-node1-sessions` and the access
check passes. Open the named tracker relay and check the tracker sign-in
using the [tracker procedure](../../docs/agents/reference.md#api-access).
Use `/etc/factory/kube-session.yaml` for that check too. Then back up any
previous `~/.kube/factory-sessions.yaml` outside the repo and link that path
to `/etc/factory/kube-session.yaml`. Refresh the CA copy
after a k3s server CA rotation.

The node session reads live alert state from Prometheus through the API
server's service proxy. Its Role in namespace `prometheus` grants only `get`
on `services/proxy` for the `prometheus` Service. The API server authorizes a
proxied POST as `create`, so it is forbidden. Alertmanager gets no proxy: it
accepts writes such as silences. No port-forward or exec is granted in
namespace `prometheus`
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1180#comment-18670)).

The Prometheus network policy admits the `kube-apiserver`, `host` and
`remote-node` entities on 9090. The API server runs on each node's host
network, so its proxied request arrives as `host` or `remote-node`. Every
node host process, hostNetwork pods and the node session included, can
therefore reach Prometheus on 9090 directly, without RBAC
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1180#comment-18692)).
This is read-only only because Prometheus has no write endpoint: the args in
`platform/prometheus/resources/prometheus.yaml` have no admin API, lifecycle,
remote-write receiver, OTLP receiver or feature flag.
`--query.max-samples` bounds each query. The remote-read limits bound
sampled reads and allow one read at a time, streamed reads included. The `PrometheusRuleEvaluationFailures` alert fires if a rule fails,
for example over the sample limit.
`read_only_surface_test.py` fails if a write flag is added, if a sample
limit is removed or raised, if the 9090 rule selects other pods, or if
another ingress rule in that policy file admits a host, API server, CIDR or
node peer. Alertmanager's policy admits no such peer. As on every pod,
Cilium's default allow-localhost still lets host processes on Alertmanager's
own node reach it; its affinity prefers a node other than the session host.

```sh
export KUBECONFIG=~/.kube/factory-sessions.yaml
# Pending and firing alerts.
kubectl get --raw '/api/v1/namespaces/prometheus/services/prometheus:9090/proxy/api/v1/alerts'
kubectl get --raw '/api/v1/namespaces/prometheus/services/prometheus:9090/proxy/api/v1/query?query=ALERTS'
# Any PromQL query; URL-encode the expression.
kubectl get --raw '/api/v1/namespaces/prometheus/services/prometheus:9090/proxy/api/v1/query?query=up%7Bjob%3D%22kube-state-metrics%22%7D'
```

To check the grant, name the subresource. `kubectl auth can-i get
services/proxy` reads `proxy` as an object name and checks `get services`:

```sh
kubectl auth can-i get services/prometheus:9090 --subresource=proxy -n prometheus
```

To revert, prepare a sessions kubeconfig from the
[interactive Authentik setup](#kubectl-through-authentik). Set kubelogin's
`--token-cache-dir` to a new absolute path under the operator's home
directory. Use that cache only for the sessions identity. Sign in with the
dedicated non-admin account. Run `kubectl auth whoami` with the prepared
config and confirm the account is in `authentik:factory-kube-sessions`.
Run `check-session-access.sh` with the same config. Replace
`~/.kube/factory-sessions.yaml` only after both checks pass.

Remove the local helper and config. Use GitOps to remove the service
account and its entries from the session role bindings.

### Break-glass

When Authentik or the edge is down, kubectl through factory-kube.jomcgi.dev
stops working. The client certificate in `~/.kube/factory.yaml` on node-1
does not depend on either. SSH to node-1 over Tailscale and use it there;
the host firewall refuses the apiserver to other LAN machines.

ArgoCD's local `admin` account is disabled. With the cluster kubeconfig,
use kubectl directly, or the ArgoCD CLI without its API server:

```bash
KUBECONFIG=~/.kube/factory.yaml kubectl config set-context --current --namespace argocd
KUBECONFIG=~/.kube/factory.yaml argocd app list --core
```

## Object storage

Check Garage membership and provisioning.
For node loss, unhealthy membership, or resync errors, see the
[Garage alert runbook](platform/prometheus/resources/rules/garage.md).

```bash
KUBECONFIG=~/.kube/factory.yaml kubectl -n garage exec garage-s3-0 -- /garage -c /etc/garage/garage.toml status
job=$(KUBECONFIG=~/.kube/factory.yaml kubectl -n garage get jobs -o json | python3 -c '
import json, sys
jobs = [j["metadata"] for j in json.load(sys.stdin)["items"]
        if any(o["kind"] == "CronJob" and o["name"] == "garage-bootstrap"
               and o.get("controller") for o in j["metadata"].get("ownerReferences", []))]
if not jobs:
    sys.exit("No garage-bootstrap Job yet. Check again after the next ten-minute schedule.")
print(max(jobs, key=lambda j: j["creationTimestamp"])["name"])
') && KUBECONFIG=~/.kube/factory.yaml kubectl -n garage logs "job/$job"
```

If the log reports a key that exists in Garage with a different secret,
garage-init leaves both sides as they are. Delete the Garage key
(`garage key delete`), then run provisioning again so that Garage imports
the Kubernetes Secret's credentials. To get a new key instead, empty the
Secret's data.

A key has access only while a row in `GRANTS` (`garage_init.py`) or a bucket
claim declares it. When the declaration goes, the next run revokes that access
and logs `no grant or claim declares <namespace>/<Secret>`. A run that cannot
read every claim, or finds none, revokes nothing. To undo a revocation, restore
the declaration. The next run gives the same key its access back.

garage-init never changes an existing layout. If a Garage pod loses its
metadata volume, it comes back with a new node ID, and garage-init logs
`WARNING: nodes without a role`. Replace the node from a Garage pod to get
two-way replication back: `garage layout assign` the new node ID with the
old node's zone and capacity, `garage layout remove` the old ID, then
`garage layout apply` the next version.

### Replication and consistency

Garage (`garage` and `garage-snapshots`) runs centralized on the dedicated
storage node (`storage-1`, `factory.jomcgi.dev/storage=true`) at
`replication_factor = 1` in `consistent` mode with `metadata_fsync = true`
(HOME-2588). Earlier layouts ran RF 3 and then RF 2 across the three servers
(HOME-1172), which filled their 512 GB NVMe drives and competed with etcd I/O.
Centralizing both stores onto `storage-1`'s 2 TB NVMe frees ~147 GB across the
three servers and keeps all S3 writes off etcd disks.

The trade-offs:

- Single-node RF 1 gives strong local consistency and full 1.8 TB NVMe capacity.
- While `storage-1` is down, S3 reads and writes wait until it returns.
- Database and Home Assistant backup buckets are targeted for off-cluster
  mirroring via `backup-mirror`; old multi-node PVCs stay retained on the
  servers until verified and cleaned up.

Before you restart the Garage pod or drain `storage-1` on purpose, check cluster
health so you know the store is clean before taking it offline:

```bash
kubectl -n garage exec garage-s3-0 -- /garage -c /etc/garage/garage.toml json-api GetClusterHealth
```

Go on only when `partitionsAllOk` equals `partitions`.

A change of replication factor needs a new layout on all nodes at once: a
node refuses to start with a stored layout of another factor, and exits
when a peer reports a higher one. The change from 3 to 2 on 2026-12-02 used
a one-time init container (#9124): each node moved its `cluster_layout`
to `cluster_layout.rf3`, all three pods restarted together
(`maxUnavailable: 3`), and garage-init applied layout version 1. S3 was
unavailable for about 14 seconds. Each node kept its data, and deletes the
copies it no longer owns.

### Snapshot store

Substrate's actor snapshots use a second Garage with one copy of each
object (HOME-136). It runs in the `garage-snapshots` namespace, from the
same Application as `garage`
([garage-snapshots.yaml](platform/garage/resources/garage-snapshots.yaml)).
All other buckets stay in the two-copy Garage.

```mermaid
flowchart LR
  A[atelet and ate-api-server snapshot sidecars] -->|S3, key ate-snapshots-rf1-s3| S[garage.garage-snapshots.svc:3900]
  S --> N1[agent node A: about 1/2 of objects]
  S --> N2[agent node B: about 1/2 of objects]
  DB[Database archives and other buckets] --> G[garage.garage.svc:3900, two copies]
```

- **Copies.** `replication_factor = 1`. If a node is down, the snapshots on
  that node are not available, and uploads to its partitions fail. The
  affected sessions start again.
- **Expiry.** garage-init sets one lifecycle rule on `ate-snapshots`:
  objects under `<ns>/atespaces/<ns>/actors/` for `factory-r-homelab` and
  `factory-r-homelab-review` expire after 1 day. Garage runs the rule at
  00:00 UTC, so an object goes 24 to 48 hours after its upload.
- **Why 1 day.** A session writes a new snapshot each time it suspends
  after a turn. The connector deletes a stopped or reviewed work
  item's session after 1 hour, and the reviewer deletes an idle review
  session after 1 hour. A worker session that waits more than a day (for
  example, the factory is paused) loses its snapshot, and its next run opens
  a new session.
- **Not expired.** Golden tags (`.../tags/`), staged assets
  (`microvm-assets/`, `gvisor-fork-assets/`) and the actors of other agents
  (Discord, INTSEC, Fable, Arbiter, planner). kagent deletes their idle
  sessions after 7 days, and Substrate then deletes the actor's prefix. A
  new repository binding gets no rule until it is added to
  `SNAPSHOT_BINDINGS` in `garage_init.py`.
- **Credentials.** garage-init makes the RPC secret, the admin token
  (`garage-snapshots/garage-secrets`) and the bucket key
  (`ate-system/ate-snapshots-rf1-s3`). No 1Password item is necessary.

Check the snapshot Garage:

```bash
kubectl -n garage-snapshots exec garage-s3-0 -- /garage -c /etc/garage/garage.toml status
kubectl -n garage-snapshots logs job/garage-bootstrap
kubectl -n ate-system get secret ate-snapshots-rf1-s3 -o jsonpath='{.data.AWS_ENDPOINT_URL}' | base64 -d
```

The status shows two nodes with a role, one on each agent node
([Agent nodes](#agent-nodes)). The log ends with
`cluster healthy` and `ate-system/ate-snapshots-rf1-s3 has readwrite on
ate-snapshots`. The endpoint is `http://garage.garage-snapshots.svc:3900`.

#### Cutover

The copy to the snapshot Garage finished (HOME-136). The marker
`cutover/copy-done` records completion. The two-copy Garage keeps golden
tags and assets for rollback. Its garage-init deletes retired coder and
reviewer snapshots after 6 hours, within its sweep budget (HOME-1696).

#### Rollback

Revert the cutover PR, and set `RETIRED = {}` in `garage_init.py` in the same
revert: otherwise garage-init deletes the new snapshots in the two-copy
Garage after 6 hours. The sidecars use the two-copy Garage again. Sessions
that suspended after the cutover start again. If a golden tag made after the
cutover is missing there, restore the copy Job and its network policies with
the endpoints and key Secrets of its `source` and `target` remotes swapped.

## Postgres

A CloudNativePG instance that starts before its Garage key exists caches
the missing credentials and archives nothing until it restarts. So the Job
`authentik-pg-wait-for-key` (wave -1) holds back the Cluster `authentik-pg` until
garage-init fills `authentik/authentik-pg-s3`. On a fresh install, that takes one
10-minute run at most. If the Job exceeds its 30-minute deadline, read the log
of garage-init with the [object storage procedure](#object-storage). Check that
all three fields have a value. Argo CD replaces the Job on its next try, within
3 minutes.

Each incarnation of a Cluster archives under its own `serverName`, such as
`authentik-pg-v1`. A Cluster created with `initdb` refuses to archive into a
prefix that already holds WALs ("expected empty archive"). If a Cluster is
deleted and created again while Garage survives, restore it from the old prefix.
Use `bootstrap.recovery` with an `externalClusters` entry that names that prefix.
To start empty instead, bump `serverName` to the next version. The old
prefix ages out only by hand.

After rollout, confirm two healthy instances, `ContinuousArchiving=True`
and a completed base backup in Garage. A restored database accepts new values in
`authentik-secrets`: the blueprints write the OIDC client secrets to it, and a
new `AUTHENTIK_SECRET_KEY` only ends the sessions. A 1Password copy of the
Secret and an isolated restore drill remain on
[#7952](https://github.com/jomcgi-org/homelab/issues/7952). Move the backup to
the barman-cloud plugin before CNPG 1.32.

### Failover

`factory-db` and `temporal-db` each have a primary and a replica. A commit does
not wait for the replica, so a replica that was away misses writes until it
streams again. The primary records in the object `FailoverQuorum` whether the
replica has all writes:

```mermaid
stateDiagram-v2
  direction LR
  empty: Record is empty
  named: Record names the replica
  [*] --> empty
  empty --> named: the replica has all writes
  named --> empty: the replica is not Ready
```

CloudNativePG reads this record when the primary is gone:

| Record | Result |
| --- | --- |
| names the replica | The replica becomes the primary after about 75 seconds. |
| is empty | The database is down until the node of the old primary returns. No write is lost. After 15 minutes, `CNPGPrimaryMissing` fires. |

```bash
kubectl -n temporal-db get failoverquorum temporal-db -o yaml
```

If that node is lost for good, promote the replica. The database then loses the
writes that the replica missed. The WAL archive keeps them for three days, except
for up to the last five minutes:

```bash
kubectl cnpg promote -n temporal-db temporal-db <replica pod>
```

The record has two limits. A primary that stops without warning can lose its
last moments. A replica that is Ready but does not stream stays in the record,
and a failover then loses the writes since the stream stopped.
`CNPGReplicaMissing` reports such a replica after 30 minutes. `authentik-pg`
keeps no such record.

### factory-db

Install the barman-cloud plugin and its ObjectStore CRD first. Garage provisions
`factory-db-s3` in the database namespace and a read-only recovery key in
`factory-db-drill`. Each namespace has a local ObjectStore. The primary archives
WAL and daily gzip base backups to the bucket in the Garage Secret with three-day
retention. Both plugin references select server `factory-db-v1` so recovery
can use backups from before migration.

After sync, check that `kubectl cnpg status -n factory-db factory-db` shows a
new archived WAL and that a post-sync `factory-db-daily` Backup completes
with method `plugin`. To roll back while CNPG still supports the in-tree
store, revert this migration and sync both database and drill Applications.
The generated ObjectStores remain unused. Garage keeps the backup objects and credentials. Check WAL and the next
daily backup again.

Every Sunday at 05:15 UTC, `factory-db-restore` in `factory-db-drill` recovers `factory-db-v1` to 24 hours before the run. It starts from the newest base backup that ended before that time. PostgreSQL fails the recovery if the archive holds no later transaction. The Job tries a failed recovery again with an empty volume, up to six times. A Complete Job means that replay reached that time and cleanup succeeded. The `user` table of `itsaplan` and the `memory_units` table of each Hindsight database held a row, and `pg_dump` read every table. For a Failed Job, inspect `kubectl -n factory-db-drill logs job/<job-name>` for recovery, SQL, dump or cleanup errors. The next run removes any interrupted scratch cluster first.

`temporal-db` has the same drill. `temporal-db-restore` in `temporal-db-drill` recovers `temporal-db-v1` every Sunday at 06:30 UTC. Its manifests in `projects/factory/temporal-db/drill/` are an overlay of the `factory-db` drill. The `history_node` table of `temporal` and the `executions_visibility` table of `temporal_visibility` must hold a row.

Each drill needs CloudNativePG, local-path storage, a recoverable Garage archive and the read-only Secret filled by garage-init. After a revert, garage-init revokes the drill key, but the CronJob stays and fails every week. Delete the drill Application as in [Removing a child Application](#removing-a-child-application). Check the namespace for an interrupted scratch cluster and PVC.

Run `python3 -m pytest -q projects/factory/db/provisioning_test.py`
to check provisioning. The test runs the initializer against the declared Secret
placeholders and RBAC grants, checking that a new login preserves existing
passwords and connection strings. It also covers reruns, delayed Secret creation,
database ownership and ingress scope. PR CI runs the same test through
`//projects/factory/db:provisioning_test`. Live ArgoCD health and
Secret key presence are checked after deployment.

## Agent Substrate

The cluster runs Agent Substrate 1.1.0 from [agent-substrate/substrate](https://github.com/agent-substrate/substrate/tree/v1.1.0). `projects/home-cluster/platform/substrate/render-upstream.sh` copies the install manifests of the release into `resources/upstream/`. It pins every image by digest, then applies the fork overlay: the `ateapi`, `atecontroller` and `atelet` images and the WorkerPool CRD come from jomcgi-org/substrate at `d2077e5332da5ec542503976c20f052690d3a1b6` (`fork-d2077e5332da`). The overlay is not opt-in. To return to the release, revert the change or edit the script. The settings of this cluster are the patches and files in `resources/`. The two gateways, `resources/atenet-router.yaml` and `resources/atenet-egress.yaml`, are also files of this cluster, because the gateways of the release have no caller allowlist.

To upgrade Substrate:

1. Change the pins in the script, rerun it and review the diff of `upstream/`.
2. Compare the installer (`cmd/ate-setup`) of the two releases. It sets flags and settings that the manifests leave out.
3. Read the [version skew policy](https://github.com/agent-substrate/substrate/blob/v1.1.0/docs/reference/version-skew-policy.md) of the release. Its order is the podcertificate controller, atelet, workers, then the API server. ArgoCD applies them in one sync and does not keep that order, so suspend the actors and stop new runs first.
4. Back up the Substrate PostgreSQL. The new API server migrates the schema at its first start, and a rollback does not undo that. With a preview gate on, upstream does not support a rollback.

Verify the installation:

```bash
export KUBECONFIG=~/.kube/factory.yaml
kubectl -n ate-system get pods          # all Running and Ready
kubectl get sandboxconfig gvisor-default # DEFAULT v9
kubectl get clustertrustbundles | grep -e podcert.ate.dev -e egress-mitm
# kubectl-ate from the same release, then a throwaway actor:
kubectl ate create atespace substrate-smoke
kubectl create namespace substrate-smoke
kubectl label namespace substrate-smoke factory.jomcgi.dev/substrate-workers=true
kubectl apply -f <WorkerPool in namespace substrate-smoke, workerImage ghcr.io/agent-substrate/substrate/ateworker-gvisor:v1.1.0@sha256:...>
kubectl ate --preview create actor-template -f <template>   # wait for GOLDEN TAG
kubectl ate create actor smoke-1 -a substrate-smoke --template smoke
kubectl ate proxy actor smoke-1 -a substrate-smoke # then send it a request
```

To check credential injection, give the actor an egress policy
(`kubectl ate create egress-policy`) with an `http` rule for an in-cluster
echo server. Its `replaceHeaders` effect should name an
`ate-secret://k8s.io/default/<namespace>/<secret>/<key>` that the actor's
atespace is granted in `resources/credential-provider-policy.yaml`: a Secret labelled
`substrate.ate.dev/injectable=true` in a namespace where the provider has a
RoleBinding. The gateway's own policy doesn't allow the echo server, so the
check also needs two temporary CiliumNetworkPolicies, deleted afterwards. One
in `ate-system` allows `app: atenet-egress` egress to the echo pod's port, and
one in the echo server's namespace allows ingress from it. The echo server
should receive the Secret's value, and the actor should hold only its
placeholder.

Check Hubble for drops while it runs (see Network policy). Then delete the
actor, the template, the atespace, the WorkerPool and the namespace.

### microVM class (spike)

SandboxConfig `microvm` runs actors in a Kata 4.3.1 guest on Cloud Hypervisor
v53.0 (amd64 only; the nodes advertise `ate.dev/kvm`). WorkerPool
`microvm-spike` in namespace `substrate-microvm-spike` runs one worker; an
ActorTemplate selects it with `workload: microvm-spike`. The gVisor class is
unchanged.

atelet fetches four assets from Garage at
`s3://ate-snapshots/microvm-assets/amd64/<sha256>`, outside the `/atespaces/`
snapshot prefix: `cloud-hypervisor`, `virtiofsd`, `kata-kernel` and
`kata-image`. Their sha256 values are in
`projects/home-cluster/platform/substrate/resources/sandboxconfig-microvm.yaml` and
`microvm-assets/assets.json`, and match upstream's template at 1.0.1. Release
1.1.0 names Kata 4.4.0 and Cloud Hypervisor v53.1, which are not staged yet. Sync hook `microvm-assets-init` (wave 1) downloads each missing asset
and the `kubectl-ate` CLI from the official releases, checks each sha256 and
uploads it; a sync that finds every key downloads nothing. To bump a version, add a SandboxConfig version
(keep the old one for restores), update `assets.json` and sync.

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl get sandboxconfig microvm                        # v2 Enabled
kubectl -n ate-system logs job/microvm-assets-init -c upload   # all four keys
kubectl -n substrate-microvm-spike get workerpool,pods -o wide # Ready on a KVM node
```

Delete the WorkerPool and the namespace by hand to remove the spike; the
namespace patch in `resources/kustomization.yaml` stops ArgoCD pruning it.

### gVisor sandbox fork

Fork slice 1 starts an actor by forking a per-worker gVisor seed instead of
booting it. A scanner child answers its first request 109 to 198 ms after the
fork (N = 1 to 16). It holds about 37 MB of private memory. State: `gate on,
conformance Job runs` (step 8). The fork control plane runs (step 4), the slice
is wired (step 5), the pool has one worker (step 6) and `ForkSeed` is on
(step 7). No factory template sets `fork_config`: only the conformance Job
makes a fork template, in its own atespace, and deletes it.

| Piece | Where | Off because |
| --- | --- | --- |
| SandboxConfig `gvisor-fork` (fork build `0250f9acf`) and its asset Job | `projects/home-cluster/platform/substrate/gvisor-fork/` | wired (step 5). No pool uses the config until step 6. `gvisor-default` stays the class default |
| WorkerPool `gvisor-fork` (`platform: kvm`) | `gvisor-fork/kvm-pool.yaml` | one worker (step 6). It holds no seed while no template sets `fork_config` (the conformance Job makes one for its run) |
| Conformance Job `gvisor-fork-conformance-7` | `gvisor-fork/conformance-job.yaml` | runs once (step 8); `suspend: false` |
| Latency Jobs `gvisor-fork-latency-1` and `gvisor-fork-latency-data-1` | `gvisor-fork/latency/` | a kustomization the directory does not list, and `suspend: true` |
| Fork images (`ateapi`, `atecontroller`, `atelet`, `ateworker-gvisor`, `kubectl-ate`) | `.github/workflows/substrate-fork-images.yml` | the three control-plane images are pinned and live (step 4); `ateworker-gvisor` runs in the pool (step 6) and `kubectl-ate` in the conformance Job (step 8) |
| `ForkSeed` preview gate | `substrate/resources/kustomization.yaml` | on (step 7). The controller gives it to KVM pools' workers only. It starts no fork until a template sets `fork_config` (step 10) |

Existing gVisor pools stay on systrap and `gvisor-default`. The fork's CRD, API
server, controller and atelet run since step 4, so `platform: kvm` applies.

#### Enable

Joe approves each step that changes the cluster. Steps 1 to 3 touch no cluster
object. Steps 5, 6 and 8 also change the cluster. Steps 4 and 7
also roll the control plane: step 4 replaced the `ateapi`, `atecontroller` and
`atelet` images, and step 7 changes the preview gates that the control plane
reads and the KVM pool's worker gets. Joe approves both before they merge.
Each step is one PR. Merge it, verify it on the cluster, then start the next.

```mermaid
flowchart LR
  R[1 gVisor release] --> I[2 Fork images]
  I --> E[3 Engine image]
  E --> C[4 Fork control plane, gate off]
  C --> W[5 Wire the dev pool, replicas 0]
  W --> S[6 Start one worker]
  S --> G[7 Gate on]
  G --> J[8 Conformance Job, forkd check]
  J --> X[9 X1 to X7, X9 in the pod]
  X --> F[10 Joe allows factory use]
```

1. Done. The GitHub release `fork-seed-slice1-0250f9acf` on jomcgi-org/gvisor
   holds `runsc-release.tar.gz`. Its sha256 is
   `6850279d7a50b7c047fedf1ad631c65d05eb4b091b0b28c9a28a6abfb7534460`.
2. Done. The `Substrate fork images` workflow (run 45140822019) published the
   five images at fork commit `b6b0ec3e217c`. The re-pin PR moved all five to
   `1e7a877d0ca3`, where the controller gives `ForkSeed` only to workers of KVM
   pools (a worker built before the gate fails on it). The packages are public.
   The digests are in `kvm-pool.yaml` (`ateworker-gvisor`) and
   `conformance-job.yaml` (`kubectl-ate`). Step 4 pins the `ateapi`,
   `atecontroller` and `atelet` digests in `render-upstream.sh`.
3. Done. The `Substrate fork engine image` workflow (run 45140818290) published
   `engine-oss:1.186.0-946d07e5597c`, and `conformance/template.yaml` names it by
   digest. The package is public.
4. Done (PR #8590, merged 2026-11-23 10:05Z; re-pinned to fork `1e7a877d0ca3`
   by #8623, live). The fork overlay that `render-upstream.sh` renders is
   merged, with the gate off. It changed four
   rendered objects: the WorkerPool CRD (an optional `platform` field and one validation
   rule) and the images of Deployments `ate-api-server` and `ate-controller` and
   DaemonSet `atelet`. The roll replaces both `ate-api-server` pods one at a
   time, the `ate-controller` pod, and the `atelet` pod on each of the three
   nodes, one node at a time. No worker pod changed: the controller builds a
   worker's `--preview` from its own flags, and the gate was off, so every
   worker kept its image and args. Check that
   no factory runs are dispatched before the roll. After the merge, verify that
   the pods are Ready and every WorkerPool is Ready. Then verify that an
   existing actor still starts and runs, with the smoke test in "Agent
   Substrate". The first `ate-api-server` start writes a new OpenFGA authorization
   model (the fork adds `can_create_fork_template`). To roll back, revert the
   PR: the images return to their v1.0.1 digests, and the old server writes its
   own model again at start. Live check: the three images carry the fork tag
   `fork-8cf248b96e08`, no component read `ForkSeed` (before step 7), and the CRD lists
   `platform`.
5. Cluster-affecting, Joe approves. Wire `../gvisor-fork` in
   `resources/kustomization.yaml`. The pool's `workerImage` already names the
   published digest. Keep `replicas` at 0. In `resources_test.py`,
   `test_gvisor_fork_slice_is_wired` replaces
   `test_gvisor_fork_slice_is_staged_and_not_wired` and lists the objects below.
   `test_fork_seed_gate_is_off` stays until step 7. The merge applies these 13
   objects and no others, and rolls no pod:

   | Object | Namespace | Effect |
   | --- | --- | --- |
   | Namespace `substrate-gvisor-fork` | | new; labelled `factory.jomcgi.dev/substrate-workers`, so the cluster-wide worker policy covers it; `Prune=false` |
   | ServiceAccount `fork-worker` | `substrate-gvisor-fork` | new; no API token |
   | CiliumNetworkPolicy `substrate-workers` | `substrate-gvisor-fork` | new; router in, egress gateway out |
   | SandboxConfig `gvisor-fork` | cluster | new; not the class default, so no pool resolves it by default |
   | WorkerPool `gvisor-fork` | `substrate-gvisor-fork` | new; `replicas: 0`, so no pod |
   | ConfigMaps `gvisor-fork-assets-<hash>` and `gvisor-fork-conformance-<hash>` | `ate-system` | new; the Job scripts and pins |
   | Job `gvisor-fork-assets-init` | `ate-system` | new Sync hook (wave 1): runs at once, see below |
   | CiliumNetworkPolicy `gvisor-fork-assets-init` | `ate-system` | new; the asset Job reaches Garage 3900 and `github.com`, `release-assets.githubusercontent.com`, `objects.githubusercontent.com` 443 |
   | Job `gvisor-fork-conformance-3` (history: replaced at step 8) | `ate-system` | new, `suspend: true`: no pod. Argo shows health Suspended |
   | CiliumNetworkPolicy `gvisor-fork-conformance` | `ate-system` | new; matches no pod while the Job is suspended |
   | CiliumNetworkPolicy `ate-api-server-gvisor-fork-conformance` | `ate-system` | adds ingress to the existing `ate-api-server` pods: the conformance Job, port 443 |

   The two policies that add ingress change what the existing pods accept, but
   only from a pod labelled `app: gvisor-fork-assets-init` or
   `app: gvisor-fork-conformance`. Cilium unions them with the existing rules.
   Only the asset Job runs. It lists the keys under `gvisor-fork-assets/amd64/`
   in the `ate-snapshots` bucket of Garage, downloads the release
   `fork-seed-slice1-0250f9acf` from jomcgi-org/gvisor (public, 43 MB) unless the
   key exists, checks its sha256, repacks it and uploads
   `e4372aa444b22a8569d4fd94166da5cc282060e3ea8db9ec7a9833cbc104687c.tar`. Its
   pod requests 256Mi of memory and 100m of CPU (the nodes had 1981Mi left on
   node-2, the tightest, and 5493Mi on node-1 on 2026-11-23), the same as
   `microvm-assets-init`, which runs on each sync. Each later sync runs the Job
   again and finds the key. A Pending hook Job holds the Argo sync: if
   `kubectl -n ate-system get pod -l app=gvisor-fork-assets-init` shows Pending,
   read its events, then roll back.

   Verify, read-only:

   ```sh
   kubectl -n argocd get application substrate          # Synced; health Suspended until step 8
   kubectl -n ate-system get job gvisor-fork-assets-init            # and the suspended conformance Job (history: step 8 renames it)
   kubectl -n ate-system logs job/gvisor-fork-assets-init -c upload   # "the pinned gVisor fork tarball is in the bucket"
   kubectl get sandboxconfig                            # gvisor-default stays DEFAULT v7
   kubectl -n substrate-gvisor-fork get workerpool,pod  # replicas 0, no pod
   kubectl get workerpools -A                           # the other pools stay Ready
   ```

   Also check that an existing actor still starts: the two policies that add
   ingress are the only change to a running pod's traffic. Expect health
   Suspended until step 8: Argo takes the worst health of its resources, and a
   suspended Job without a Complete condition is Suspended. The sync still
   completes, because the Job is in the last wave. To roll back, remove
   `../gvisor-fork` from `resources/kustomization.yaml`. Argo prunes every
   object above except the Namespace (`Prune=false`) and the asset Job (a hook,
   which Argo does not prune). Delete `job/gvisor-fork-assets-init` by hand, and
   the Namespace if the slice goes for good. The staged key stays in the bucket.
6. Done (PR #8617, merged and live 2026-11-23 20:44Z: the worker pod runs on
   node-1 with imageID `f208bf5a…`, its args carry no `ForkSeed`, and every pool
   is Ready). The pool is resized and runs one worker. In `kvm-pool.yaml`,
   `replicas` is 1 and the pod template is the design's
   (`substrate/egress-scan/ARCHITECTURE.md`, "Capacity"):

   | Field | Before | After | Why |
   | --- | --- | --- | --- |
   | limits | 2 CPU, 1280Mi | 9 CPU, 2Gi | seed (1000m, 512 MiB cap) and 8 children (1000m, 144 MiB booked each) |
   | requests | 100m, 256Mi | 100m CPU, 640Mi (initially 4 CPU, 1Gi; memory resized 2026-11-24 to 640Mi and CPU lowered to 100m in HOME-1653) | a scheduling reservation. 100m CPU reflects the 7-day p95 under 20m after the engine teardown; 640Mi covers the measured peak of 592 MiB |
   | `nodeAffinity` | none | require `factory.jomcgi.dev/agents=true` | Since 2026-12-03 ([Agent nodes](#agent-nodes)). Before, a soft preference put the pool on the operator workstation node, which had the most request room |

   Request room on 2026-11-23, after the re-pin (allocatable minus requests,
   from `kubectl describe nodes`):

   | Node | Memory left | After 1Gi | CPU left | After 4 CPU |
   | --- | --- | --- | --- | --- |
   | node-1 | 5237Mi | 4213Mi | 8235m | 4235m |
   | node-2 | 1981Mi | 957Mi | 6925m | 2925m |
   | node-3 | 2857Mi | 1833Mi | 6210m | 2210m |

   The pod fits each node, so the required agent label alone decides where it runs. The scheduler
   starts one pod and nothing rolls: no WorkerPool is edited but this one. Read
   the room again before you merge. `kvm-pool.yaml` currently requests `100m` CPU
   and `640Mi` memory (HOME-1653).

   Trade-off (2026-11-23; now `100m` CPU and `640Mi` memory): the initial 1Gi request took
   1Gi of node-1's request room (5237Mi to 4213Mi). At the full coder peak (10 to 12 workers at 768Mi each, and a fifth
   reviewer) one or two coder workers may stay Pending for lack of request room.
   Nothing is evicted: requests only decide scheduling, and the running pods
   keep their memory. If it hurts, lower the memory request to 768Mi (the seed
   and the expected use are 586 MB). After the first busy period, check for
   Pending workers:
   `kubectl get pods -A -l ate.dev/worker-pool --field-selector=status.phase=Pending`. In `gvisor_fork_test.py`, the tests that named the staged state
   change in the same change: `test_kvm_pool_has_one_worker_and_uses_the_fork_config`
   (was `..._has_no_workers_...`, asserted `replicas == 0`),
   `test_kvm_pool_template_sets_only_the_account_the_placement_and_the_resources`
   and `test_kvm_pool_requests_640mi_and_limits_for_a_seed_and_8_children`. In
   `resources_test.py`, the guard asserts `replicas == 1`.

   Verify, read-only:

   ```sh
   kubectl -n substrate-gvisor-fork get pod -o wide     # 1 pod, Running, on an agent node
   kubectl -n substrate-gvisor-fork get deploy gvisor-fork -o jsonpath='{.spec.template.spec.containers[0].args}'   # --preview=GoldenEgressPolicy,PerTemplateSnapshotLocation: no ForkSeed
   kubectl get workerpools -A                           # gvisor-fork READY 1; the others unchanged
   kubectl -n substrate-gvisor-fork get pod -o jsonpath='{.items[0].spec.containers[0].resources}'
   kubectl -n substrate-gvisor-fork get pod -o yaml | grep -E 'fork-platform|ate.dev/kvm|seccomp|CAP|SYS_ADMIN'
   kubectl -n substrate-gvisor-fork get pod -o jsonpath='{.items[0].status.containerStatuses[*].imageID}'   # the ateworker-gvisor digest below
   kubectl describe node node-1 | sed -n '/Allocated resources/,/Events/p'
   ```

   The worker image is the `workerImage` of `kvm-pool.yaml`:
   `ateworker-gvisor:fork-8aafbf768247@sha256:3a1db9bd…07e9` (commit
   `8aafbf76824720abb3de915653df15b35ea620ce`). Check that the pod's `imageID`
   ends in that digest. A pod on an older digest means the pool did not take the pin.

   The worker pod runs with `/dev/kvm` (the `ate.dev/kvm` limit),
   `--fork-platform=kvm`, the KVM capabilities and seccomp Unconfined. forkd
   does not start yet: it starts with the first seed. An existing actor still
   starts. Roll back by setting `replicas` to 0 (the resize can stay).
7. Done (PR #8618, merged and live 2026-11-23 about 21:00Z: `ForkSeed` only in
   `ate-api-server` (2), `ate-controller`, `atelet` (3) and the `gvisor-fork`
   worker; every pool Ready). The re-pin (fork `1e7a877d0ca3`, #8623) and
   step 6 (#8617) were live first. The change added
   `ForkSeed` to the `--preview` flag of the three components. The guard test
   reads the render:
   `test_fork_seed_gate_is_off` becomes `test_fork_seed_gate_is_on` in the same
   change. The render changes three lines and nothing else: `--preview=` gains
   `,ForkSeed` in `ate-api-server`, `ate-controller` and `atelet`.

   The gate is process-wide in the control plane, but the fork controller gives
   it to workers of KVM pools only (substrate `1e7a877d0ca3`, "atecontroller:
   give ForkSeed only to workers of KVM pools"; its test is
   `TestBuildDeploymentPreviewForkSeed`, which checks that a non-KVM pool's
   `--preview` args equal the gate-off args). A worker built before the gate
   (the release's `ateworker-gvisor` and `ateworker-microvm`) exits on an unknown
   gate, so every non-KVM worker must keep its args. No factory template has
   `fork_config` until step 10. A client must opt in to preview features
   (`kubectl-ate --preview`) to use a fork template.

   What rolls, from the cluster on 2026-11-23:

   | Component | Count | Roll |
   | --- | --- | --- |
   | Deployment `ate-api-server` | 2 | rolling update, one pod at a time |
   | Deployment `ate-controller` | 1 | replaced: no pool reconciles while it restarts |
   | DaemonSet `atelet` | 3 | one node at a time (the DaemonSet default) |
   | Worker of the `gvisor-fork` pool (KVM) | 1 | its `--preview` gains `ForkSeed`, so its Deployment rolls |
   | Workers of every other pool: `bosun` 1, `homelab-reviewer` 4 (HPA 3 to 5), `homelab-codex` 0 (HPA 0 to 12), `microvm-spike` 1 | 6 | **none**: their args do not change |

   ```mermaid
   flowchart LR
     S[Argo sync: 3 rendered files] --> A[ate-api-server, ate-controller, atelet roll together]
     A --> C[new controller starts]
     C --> K[KVM pool worker rolls]
     C -.-> N[other pools: no change]
   ```

   Argo sets no wave between the three, so they roll together. The old and new
   components agree for as long as no template sets `fork_config`, so the order
   does not matter. Check before the merge (read-only):

   ```sh
   kubectl get workerpools -A                              # all Ready; note each READY count
   kubectl -n factory-r-homelab get pods                   # none: the coder pool is at zero
   kubectl -n factory-r-homelab-review get pods            # an idle reviewer pool
   kubectl get hpa -A                                      # no pool is scaling up
   kubectl -n factory-discord-agent logs deploy/bosun --since=15m | tail   # no turn in flight
   kubectl get pods -A -l ate.dev/worker-pool -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}'   # the worker pods to compare after the roll
   ```

   Also check that no connector run is dispatched: the open runs (state
   `accepted` with `tool_running`) in `factory_connector`, by the query in
   "Measure recovery after a busy coder pod disappears", and the reviewer
   pool's capacity row shows `busy 0` (see "Worker pool autoscaling" in
   `projects/factory/ARCHITECTURE.md`). Joe or an operator session runs these
   two queries. The node-1 sessions account cannot read Secrets, so it holds no
   credential for the connector database: it runs only the `kubectl` checks above.
   Do not merge while a run is open or a reviewer is busy. A create or resume
   that is in flight while `ate-api-server` rolls (two pods, one at a time) can
   see one transient error. Retry it once before you count it as a failure.
   After the merge, verify:

   ```sh
   kubectl -n argocd get application substrate            # Synced; health Suspended until step 8
   kubectl -n ate-system get deploy,ds                    # all Ready
   kubectl get workerpools -A                             # every pool back to its READY count
   kubectl -n ate-system get deploy,ds -o yaml | grep -- '--preview='   # three lines, each with ForkSeed
   # Worker pods' --preview: only the KVM pool's includes ForkSeed.
   kubectl get pods -A -l ate.dev/worker-pool -o json | jq -r '.items[] | .metadata.namespace + "/" + .metadata.name + " " + ([.spec.containers[].args[]? | select(startswith("--preview"))] | join(" "))'
   kubectl get pods -A -l ate.dev/worker-pool    # the same pod names and AGE as before, except the substrate-gvisor-fork pod (new)
   ```

   The expected output has `ForkSeed` only on the `substrate-gvisor-fork` pod.
   A non-KVM worker with `ForkSeed`, a restart count above 0 or a new age is a
   failure: roll back. Then verify that an existing actor still starts and runs:
   a reviewer session on an idle pool, and the smoke test in "Agent Substrate".
   Run the fork conformance Job only at step 8.
8. Done (PRs #8625, #8628 and #8630). The conformance Job
   `gvisor-fork-conformance-6` passed C1 to C8 on 2026-11-23 at 23:01Z, with the
   worker on `ateworker-gvisor` `779fb7dd…` and `substrate` Healthy:

   | Check | Result |
   | --- | --- |
   | C1, C2 | template accepted; the 3 unsafe variants (secret env, `singleUse: false`, `GATEWAY` egress) each refused for their own rule |
   | C3 | a seed ready 24.5 s after the template |
   | C4 | 4 forks RUNNING in 0.87 s |
   | C5, C6 | cross-atespace create refused; suspend refused; a second resume of a RUNNING fork is a no-op |
   | C7 | forks reaped by their 120 s lifetime, 131.9 s after the start |
   | C8 | deleting the template removed the seed; no actor left |

   The Job is history. It is Complete, and Argo does not run a Complete Job
   again: it is not a hook, and later syncs apply the same spec. It stays, with
   its log, until a separate PR deletes `conformance-job.yaml` and its
   kustomization entries (Argo then prunes it). Read the log any time:
   `kubectl -n ate-system logs job/gvisor-fork-conformance-7 | grep '^CONFORMANCE '`.

   | Job | Result |
   | --- | --- |
   | `-3` | Failed at its first API call. The API refuses a fork template unless `snapshotConfig.goldenSnapshotConfig.mode` is `GOLDEN_SNAPSHOT_MODE_DISABLED` (`apivalidation/fork.go`, `validateForkTemplate`) |
   | `-4` | Never applied (review raised the seed limit to 512 MiB first) |
   | `-5` | C1 and C2 passed. C3 failed: no seed could start. The fork worker launched `forkd` from the first seed Actor's 0700 assets directory (`EACCES` for uid 65534), and later seeds looked in it after it was deleted |
   | `-6` | Passed, on fork `8cf248b96e08` (#8630), which stages `runsc` and `gvisor-bin` into a worker-owned `/var/lib/ate/forkd-bin/release-<hash>/` (mode 0755) |

   To run it again: a Job's pod template is immutable, so bump the run suffix in
   the name. Editing anything under `conformance/` changes the hash in the name
   of the generated ConfigMap, and so the Job's pod template: bump the suffix in
   the same change. `resources_test.py` pins the ConfigMap name
   (`gvisor-fork-conformance-khtmk9cc87`) so such an edit fails CI. A Failed Job
   leaves `substrate` Degraded until it is removed or replaced. Do not merge other
   `substrate` changes while a run is in progress.

   The latency Jobs (`gvisor-fork-latency-1`, `gvisor-fork-latency-data-1`) stay
   out of the render. They need `latency` listed in `gvisor-fork/kustomization.yaml`
   and, for the data Job, the `ate-client` SPIFFE ID in
   `atenet-router.ingressAllowedSPIFFEIDs` (Joe approved it for one run). A worker
   pins the atespace of its first seed, so restart the pool pod before them.

   **The atespace pin.** The worker process pins the atespace of its first seed
   for its whole life, and refuses a seed of another atespace. The conformance
   run pinned `fork-conformance` on the current worker. The scanner's engine
   atespace `egress-scan-engine` must be the first and only atespace this worker
   seeds, so the pod is restarted once before the provisioning Job runs. The
   `gvisor-fork` pool's pod template has an annotation for it:
   `factory.jomcgi.dev/worker-restart` (`gvisor-fork/kvm-pool.yaml`). The fork
   controller copies `spec.template.annotations` into the Deployment's pod
   template (`workerpool_apply.go`, `buildDeploymentApplyConfig`), so changing
   the value makes a new ReplicaSet and replaces the pod, with no `kubectl delete`.
   No other pool changes. To restart the worker again, for example between two
   atespaces, change the value in a PR. The rollout strategy has `maxSurge` 0, so
   the old pod stops first and the pool has no worker for the time the new one
   takes to start.

   Verify the restart (read-only):

   ```sh
   kubectl -n substrate-gvisor-fork get pod -o wide                 # one new pod name, age of minutes, Running
   kubectl -n substrate-gvisor-fork get pod -o jsonpath='{.items[0].status.containerStatuses[*].imageID}'   # still 779fb7dd…80f8
   kubectl -n substrate-gvisor-fork logs deploy/gvisor-fork | grep -c 'forkd started'   # 0: forkd starts with the first seed
   kubectl get workerpools -A                                       # every pool Ready
   ```

   Nothing seeds between the restart and the engine provisioning. A seed is made
   only for a template with `fork_config`. On 2026-11-23 at 23:09Z no fork
   template exists: the conformance Job deleted its own (C8) and is Complete,
   the engine provisioning Jobs (`egress-engine-provision-1`) are not wired and
   do not exist in the cluster, and the worker log shows its last seed was
   dropped at 23:03:50Z. `forkd started` appears only when the first seed starts,
   so its absence after the restart is the check that the pin is still clear.
   If it appears before the provisioning Job runs, something created a fork
   template: stop and find it.

   - When the first seed starts, find `forkd started` in the worker log. Check
     forkd's `hello` assertions (capabilities, cgroup parent, Unconfined seccomp,
     `/dev/kvm`) and that `memory`, `pids` and `cpu` are delegated below
     `/sys/fs/cgroup/forkd`. The worker's pod name comes from
     `kubectl -n substrate-gvisor-fork get pod`.
9. Run in the observe window (Joe, 2026-11-23: wire the scanner first). Day 1,
   2026-11-24: the gates that can run without changing the cluster or touching
   engine-gate's children ran, passively. Results are in "Gate results" below.
   They read `/proc`, cgroups and sysfs of the live worker's processes, read
   nodes 2 and 3 over ssh, and use `kubectl` for reads and logs only
   (`gvisor-fork/xgates/collect.py`, as root on the worker's node). The guest-side gates ran on a separate pool:
   see "Gate pool run". Not run in the passive run: the gates that need a process inside the guest,
   a new template or actor, a restart, a node drain or a forkd crash. The pool
   has one worker, so a restart or a drain is a scanner outage while it runs (the
   tier fails closed). Compare `fork_overhead` with the measured use: the seed
   peaked at 444 MiB of its 512 MiB cap.
10. Joe allows factory use of fork templates. Joe approved it for the egress
    scanner's engine on 2026-11-23, with the X8 waiver, and decided that X1 to X7
    and X9 run in the observe window instead of before wiring. Creating a fork template needs the
    `can_create_fork_template` relation, which only a global owner holds. Today
    the owners are `ate-client` and the kagent controller
    (`--authz-bootstrap-owners` in `resources/kustomization.yaml`). Factory use means Joe grants
    the relation, or creates the templates as an owner. Joe's rule from the
    2026-11-22 design session is that nothing is enabled on the factory until
    the gates pass. No HOME ticket or decision comment records it yet.

#### Gateway egress for fork children (HOME-924)

Fork `c7f37a993862` (on `fork/seed-slice1`) lets a fork template set
`fork_config.egress: FORK_EGRESS_GATEWAY`. The control plane then sends the
default egress gateway in atelet's `Fork`, and the worker mints the child's
actor certificate and activates its egress before the sandbox starts, as for a
booted actor. The child's own `EgressPolicy` decides what it reaches. A template
without the field is unchanged: no egress, DNS refused.
[Joe approved the roll](https://factory-plan.jomcgi.dev/factory/issue/HOME-924#comment-13032)
on 2026-11-28.

The re-pin moves all five fork images to `fork-c7f37a993862`. It rolls the
same objects as step 7: `ate-api-server` (2, one at a time), `ate-controller`,
`atelet` (3, one node at a time) and the `gvisor-fork` worker. Other pools keep
their args. The conformance Job runs again as `gvisor-fork-conformance-7`, so
the worker pins the `fork-conformance` atespace; the next fork user restarts
the worker first (`factory.jomcgi.dev/worker-restart`).

Verify, read-only:

```sh
kubectl get workerpools -A                     # every pool Ready
kubectl -n ate-system get pods -l 'app in (ate-api-server,ate-controller,atelet)' -o jsonpath='{range .items[*]}{.metadata.name} {.status.containerStatuses[0].imageID}{"\n"}{end}'   # fork-c7f37a993862 digests
kubectl -n ate-system logs job/gvisor-fork-conformance-7 | grep '^CONFORMANCE '   # C1 to C8 pass
```

Then check that an existing actor still starts (the smoke test in "Agent
Substrate"). To roll back, revert the PR: the images return to
`fork-8cf248b96e08`.

#### Gate X5 for fork children (HOME-924)

The Job `gvisor-fork-x5-6` (`gvisor-fork/x5/`) runs once on sync. It needs the
gateway egress re-pin above and the `ate-client` SPIFFE ID in the router's
ingress allowlist (`resources/atenet-router.yaml`, Joe chose a permanent grant on
2026-11-28). The same change restarts the pool's worker
(`factory.jomcgi.dev/worker-restart`), so the `fork-x5` atespace is its first
seed. Merge it only after `gvisor-fork-conformance-7` is Complete.

```mermaid
flowchart LR
  J[x5 Job, ate-client] -->|create actor, EgressPolicy, resume| A[ate-api]
  J -->|POST /run, mTLS| R[atenet router] --> C[fork child]
  C -->|mcp-grafana:8000, allowed| G[egress gateway] --> M[mcp-grafana]
  C -.->|hindsight:8888, refused| G
  C -.->|DNS example.com, refused| G
```

Each child gets its own `EgressPolicy` (`x5/policy.yaml`: HTTP to
`mcp-grafana.grafana.svc.cluster.local:8000` only), because a fork template
cannot carry a golden egress policy. The fork runner (HOME-922) will set the
caller's MCP rules the same way. The probe holds no MCP token, so mcp-grafana's
own 401 is the expected answer. Ten children run one at a time, and ten from a
prepared pool of four.

Verify, read-only:

```sh
kubectl -n ate-system logs job/gvisor-fork-x5-6 | grep '^X5 ' | grep -E 'event=(stats|summary|error)'
kubectl -n ate-system logs job/gvisor-fork-x5-6 | grep '^X5 ' | grep 'pass_.*=False'   # none
```

Run `-1` (2026-11-28 10:42Z) failed before any seed: the API refuses a container argument over 4096 characters, and the inlined probe was 5314. `x5.py` now inlines it as code only (3379). Run `-2` (10:55Z) forked and served children, but each child took about 60 s and the third passed the 60 s request timeout; the script logged nothing before the end. `-3` logs each child at once with the time of each check, waits up to 180 s, and counts a timeout as a failed sample. Run `-4` resolves both Service addresses in the Job and sends their HTTP Host headers from the child, so DNS denial cannot short-circuit either POST. It requires the origin’s expected 401. Run `-4` (2026-11-29 23:10Z) served all 20 children through the router, each in about 20 s, but failed: the router logged `error reading a body from connection` for `od-3`, because the child exited straight after its write. The pod and its log were gone before anyone read them, and `ate-system` logs are not exported, so read the log soon after the run. Run `-5` sends `Connection: close`, shuts down its write side and exits only after the router closes (at most 5 s). Run `-5` (2026-12-02 10:14Z) returned all 20 answers. `denied` and `dns` passed, but every `allowed` call got 403 `forbidden: host not allowed` from mcp-grafana: the egress gateway sends the Host without the port, and `--allowed-hosts` held only the form with `:8000`. Run `-6` needs mcp-grafana with both forms (`platform/grafana/resources/mcp-grafana.yaml`) live first. The `dns` check takes about 20 s, two resolver timeouts, because the gateway does not answer the public name; that is a pass. `event=summary result=ok` passes the gate. The stats lines give p50 and p95 of
`send_to_result_ms` and `mcp_ms` in modes `ondemand` and `pool`. To roll back,
remove `x5` from `gvisor-fork/kustomization.yaml`; the ate-client router grant
stays.

#### P-384 worker certificates (HOME-1425)

Fork `51d92eb8fdc8` (on `fork/seed-slice1`) adds P-384 CA pools
(`make-ca-pool --key-type ECDSAP384`), an RS256 key size option
(`make-jwt-pool --rsa-bits`) and the atecontroller flag
`--worker-certificate-key-type`. `resources/kustomization.yaml` sets the flag to
`ECDSAP384`, so each worker pod requests its atunnel identity certificate on
P-384. Every signer takes a P-384 leaf from any CA, so the CA pools stay as
they are. HOME-1426 rotates them.

The HOME-1425 re-pin moved ateapi, atecontroller, atelet and the `gvisor-fork`
worker to `fork-51d92eb8fdc8`; HOME-1426 below moved the current live pin to
`8aafbf76824720abb3de915653df15b35ea620ce` (`fork-8aafbf768247`). The completed
Jobs `gvisor-fork-conformance-7` and `gvisor-fork-x5-6` keep their
`fork-c7f37a993862` CLI: a Job's pod template cannot change. The new flag
changes the worker pod template, so the controller rolls the workers of every
WorkerPool.

Verify, read-only:

```sh
kubectl get workerpools -A                     # every pool Ready
kubectl -n ate-system get pods -l 'app in (ate-api-server,ate-controller,atelet)' -o jsonpath='{range .items[*]}{.metadata.name} {.status.containerStatuses[0].imageID}{"\n"}{end}'   # fork-8aafbf768247 digests
kubectl get deploy -A -l ate.dev/worker-pool -o jsonpath='{range .items[*]}{.metadata.name} {.spec.template.spec.volumes[?(@.projected)].projected.sources[*].podCertificate.keyType}{"\n"}{end}'   # ECDSAP384
```

Then check that an existing actor still starts (the smoke test in "Agent
Substrate"). To roll back, revert the PR: the images return to
`fork-c7f37a993862` and the workers to `ECDSAP256`. Do not lower only the
atecontroller pin: the older binary does not know
`--worker-certificate-key-type` and crashloops, so remove the flag patch in
the same change.

#### P-384 CA pools and leaf keys (HOME-1426)

Fork `8aafbf768247` mints P-384 leaf keys in three more places: the
podidentity client (`kubectl-ate`), the actor egress credential in atunnel
(the `gvisor-fork` worker) and the atenet MITM minter. This cluster runs
agentgateway as the egress gateway, so the atenet minter is not deployed.
Workers of the release WorkerPools keep a P-256 actor key until they move to
a fork worker image. `resources/kustomization.yaml` sets `keyType: ECDSAP384`
on every podCertificate projection of the rendered charts, and the factory
chart and the gate StatefulSet set it in their templates. The completed Job
`gvisor-fork-x5-6` keeps `ECDSAP256`: a Job's pod template cannot change.
`bootstrap-substrate.sh` makes all five CA pools on P-384 with the fork CLI.

The live pools were rotated on 2026-12-03 without a new root lifetime. The
rotation of one pool:

```mermaid
flowchart LR
    A[Add a P-384 CA to the pool] --> B[Trust bundles carry both roots]
    B --> C[Restart readers that load trust once]
    C --> D[Set ActiveForSigning to the P-384 CA]
    D --> E[Wait 24 h of leaf lifetime]
    E --> F[Remove the old CA]
```

1. Add a P-384 CA with a new ID to the pool Secret. Keep `ActiveForSigning`
   on the old CA.
2. ate-controller and the podcertificate controller publish every root of
   the pool: the ClusterTrustBundles carry both roots. For `actor-id-ca-pool`,
   rerun the `actor-id-ca-certs` step of `bootstrap-substrate.sh`.
3. Restart the homelab readers that load trust once at startup. These are
   the actorjwt `CAFile` users: broker, connector, reaper, reviewer,
   reviewer-runbook, bosun-artifacts, bosun-history, bosun-requests,
   factory-observe, push-guard and runbook-kagent-revert. Also delete the
   kagent-controller pod. Substrate components read the bundle again through
   `credbundle.PoolLoader` and need no restart.
4. Set `ActiveForSigning` to the P-384 CA ID. Each pool Secret's `tls.crt`
   and `tls.key` mirror the active CA, so change them in the same write.
   agentgateway signs egress MITM leaves with `egress-mitm-ca-pool`'s
   `tls.*`, so that pool switches only when both change.
5. After 24 h, the longest leaf lifetime, remove the old CA from the pool.
   The bundles then carry only the P-384 root.

The checks for each step are in `substrate-ca-rotation.md`. On 2026-12-03 the
service-dns, pod-identity, postgres and actor-id pools sign with P-384, and
egress-mitm holds a P-384 CA that is not active yet.

Verify, read-only:

```sh
kubectl get deploy,sts,ds -n ate-system -o jsonpath='{range .items[*]}{.metadata.name} {.spec.template.spec.volumes[*].projected.sources[*].podCertificate.keyType}{"\n"}{end}'   # ECDSAP384 only
kubectl get clustertrustbundles -o name
kubectl -n ate-system get pods -l 'app in (ate-api-server,ate-controller,atelet)' -o jsonpath='{range .items[*]}{.metadata.name} {.status.containerStatuses[0].imageID}{"\n"}{end}'   # fork-8aafbf768247 digests
```

To roll back, revert the PR. The pools keep both roots until step 5, so the
old leaves and the new leaves stay valid in both directions.

#### Isolation gates

X1 to X7 and X9 run in the cluster during the scanner's 7-day observe window
(Joe, 2026-11-23), not before wiring. Joe waived X8, which covers the microVM
fallback only, for gVisor-only use (2026-11-23). Off-cluster runs on
node-1 (production mode, real forkd and runsc) covered X1, X3, X4 and X7. The
first in-cluster run and the gate pool run (2026-11-24) are below. No isolation
gate failed. The gate pool's 1000-fork storm had 279 failed forks, a test guest
effect (see "Gate pool run").

| Gate | Checks | State |
| --- | --- | --- |
| X1 | Child seccomp equals a normal sandbox's except 2 instructions (the control fd number); caps 0; `NoNewPrivs` | partial in cluster (state and namespaces passed); the filter byte diff ran off-cluster only |
| X2 | No writable `MAP_SHARED` between children; KSM off | passed in cluster, reboot not tested: no writable sharing; KSM off on all three nodes (node-1 since #8639, 2026-11-24) |
| X3 | No inherited descriptors to the seed or siblings | passed in cluster, with the known gaps (`/dev/null`, read-only rootfs) |
| X4 | Differs per child: `getrandom`, `urandom`, uuid, `boot_id`. Same in every child: ASLR, stack canary, `AT_RANDOM` | passed in cluster on the gate pool (3 forks); the `AT_RANDOM` bytes were not compared |
| X5 | A 512 KiB body through router and atunnel; egress NONE incl. DNS | partial: egress NONE from the host side; in a guest, no DNS, and a TCP connect to 1.1.1.1 completes in the worker pod and nothing leaves (see "Where the connect ends"); the 512 KiB body not run |
| X6 | `pids.max`, memory charging, kill paths, no leak after 1000 forks | passed on the gate pool except the pids cap on its own: memory kill, log cap kill, lifetime kill, no leak after 1000 forks; 279 of 1000 forks failed their probe (guest artifact) |
| X7 | A canary in the seed is readable by children (why the seed holds no secret) | passed in cluster on the gate pool: a child reads its own template env (known); no host env name or path is visible |
| X8 | The microVM golden is read-only and hash-checked | waived by Joe (2026-11-23) for gVisor-only use |
| X9 | Cross-atespace and forged-seed requests refused by API, atelet and worker; altered image refused | partial: API refusal and image hash live; atelet and worker by unit tests |

#### Gate results

Run on 2026-11-24 from 06:29Z to 06:40Z, on day 1 of the observe window. The
target is the worker pod `gvisor-fork-747b9686df-spvtx` on node-1 (image
`779fb7dd…`, `runsc` sha256 `c05198aa…` as pinned, `forkd/1`). It holds the seed
of atespace `egress-scan-engine`. engine-gate keeps two live children at a time;
four runs of `collect.py` saw at least five different children. The log counts
(94 forks, 92 terminations) are from 06:29Z; the cgroup, namespace and directory
counts are from 06:39Z, and both give 2 live children. Conformance `-6` (C5, C7)
ran on 2026-11-23 at 23:01Z, on the worker that #8632 replaced. Nothing was sent
to or read from a child. The off-cluster comparison is `results7/data/iso-full`
of the design note (the gVisor fork's `runsc/forkd/assert.go` holds
`attestChild`).

| Gate | Method | Result | Evidence |
| --- | --- | --- | --- |
| X1 | Read `/proc/<pid>/status` of every thread of every child, and of the seed, forkd and the worker; `/proc/<pid>/ns` | Partial: state passed, filter byte diff not run | Every thread of every child has `Seccomp: 2` with 2 filters and `CapEff` 0. The main thread has `CapPrm`, `CapBnd` and `CapAmb` 0 and `NoNewPrivs: 1`. Each child has its own ipc, mnt, net, pid and uts namespaces and shares the seed's user namespace (known gap). The seed sandbox holds `CAP_SYS_ADMIN` only (`0x200000`), as in the off-cluster run. The template stub has a full bounding set and empty permitted and effective sets. forkd and the worker are unfiltered (known gap). A failed `attestChild` check (seccomp, no capabilities, `NoNewPrivs`, own namespaces) fails the fork; all 94 forks succeeded. Not run: the filter byte diff, because `PTRACE_SECCOMP_GET_FILTER` stops a thread of a live child. |
| X2 | `collect.py`: `/proc/<pid>/smaps` of the children and the seed, matched on (device, inode); `/sys/kernel/mm/ksm`, `/proc/<pid>/ksm_stat` | Pass (running state; reboot not tested): no writable sharing; KSM is now off on node-1 (on and inert on the first run) | The only mapping that two processes share is `rootfs.erofs`, `r--s`, 371 MiB (clean seed pages, known gap). No writable shared mapping is shared: the `rw-s` mappings are per-process (`kvm-vcpu`, a `memfd`). On the first run node-1 had KSM `run=1`, but `pages_shared` and `pages_sharing` were 0, no VMA of the seed or a child had the `mg` flag, and `ksm_rmap_items` was 0 for them, so nothing merged. Nodes 2 and 3 have `run=0` (read over ssh). After #8639, `ksm-off.sh` ran on node-1: `run` is 0 and `pages_shared` is 0. `run` is still 0 after `systemctl restart qemu-kvm.service`, which reruns the init that wrote 1 at boot. A reboot of node-1 was not done. |
| X3 | `collect.py`: `kcmp(KCMP_FILE)` for every pair of fds of different processes (43 shared open file descriptions); namespace and fd lists | Pass, with the known gaps | Child to child and child to seed share only `/dev/null` (read-only and read-write) and the read-only `rootfs.erofs` fd. Child to forkd shares two per-child result files that no sibling holds. No `kvm-vm`, `kvm-vcpu`, `memfd`, socket or pipe is shared: each child has its own `kvm-vm`. Each child has its own pid namespace. |
| X4 | Not run in cluster | Not run | Needs a process inside the guest (`getrandom`, `urandom`, uuid, `boot_id`, `AT_RANDOM`). Reaching it means `runsc exec` into a production child or a new test template, which changes the cluster. The off-cluster result stands. |
| X5 | `nsenter -n` into each child's network namespace (read-only) | Partial | Egress NONE holds structurally. The child's namespace has one link, `lo`, down, with no address and no route, so a process that left the sentry has no path out. The pod's namespace has `eth0` (`10.42.1.12`). Not run: a 512 KiB body (the live tier sends at most 65536 bytes, `--semgrep-max-body`, so production never does, and the latency-data Job needs the router grant) and a DNS lookup from inside the guest. |
| X6 | Read the cgroup files of the container, `forkd`, the seed and two children; the worker log; conformance `-6` | Partial | A child: `pids.max` 256 (the template's `pidsLimit`), `memory.max` 144 MiB (128 MiB plus 16 MiB overhead), `memory.swap.max` 0, `cpu.max` 1 CPU, and 3.5 to 4.0 MiB in use. The seed: `memory.max` 512 MiB and 401 MiB in use, so the shared pages are charged to the seed. `oom_kill` is 0 and `pids.events max` is 0 in the container, `forkd` and the seed cgroups. Lifetime kill: conformance `-6` C7 on 2026-11-23 (forks reaped at their 120 s lifetime, 131.9 s). Leak: 94 `ForkWorkload`, 92 `TerminateWorkload` and 2 live children; 2 child cgroups, 2 child state directories, no `worker-actor` network namespace and no `fdh` veth. Not run: 1000 forks, the log-cap kill, the memory kill. |
| X7 | Environment names of the host-visible processes (names only); the seed request | Not run (passive check passed) | The canary test needs a canary in a seed, which means a new template. Passive check: the seed sandbox and the children (host-side `runsc` processes) have no environment name with `TOKEN`, `KEY`, `SECRET` or `PASSWORD`, nor has the worker, and the worker's `SeedWorkload` request has no `env` key. The guest's environment was not read. |
| X9 | Conformance `-6` C5; `sha256sum` of the seed's `rootfs.erofs` against the hash atelet passed; unit tests | Partial | API: a create of an actor in another atespace was refused (`PermissionDenied`, 2026-11-23 23:01Z). Integrity: `rootfs.erofs` is mode 0444, root-owned, and its sha256 `950e2bf9…` equals the `rootfs_sha256` in the worker's `SeedWorkload`. Not run live: a cross-atespace or forged seed request to atelet or the worker, and an altered image (they need those components' credentials). Unit tests cover the refusals: worker `TestForkManagerForkRefusals`, `TestForkManagerSeedRefusals`, `TestForkManagerSeedsServeOneAtespace`, `TestRealForkdAtespaceChecks`; atelet `TestSeedRefusals`, `TestSeedRefusesAnImageThatChanged`. |

Findings, none an isolation failure:

- KSM was on at node-1 (`run=1`), set at boot by `qemu-kvm.service`
  (`qemu-system-common`, `KSM_ENABLED=AUTO`). It merged nothing in the first run.
  Fixed on 2026-11-24 (#8639, Joe approved): `run` is 0 on node-1. A drop-in on
  that unit and a `tmpfiles.d` entry are meant to keep it 0 at boot. A restart of
  the unit left it 0; a reboot has not been tested. Nodes 2 and 3 were already off.
- The seed cgroup peaked at 444 MiB of its 512 MiB cap (87%). The cap was never
  reached (`oom_kill` 0). The peak likely includes file cache of the 371 MiB root
  filesystem (`memory.stat` was not read). A larger rule set may need a larger cap.
- Not run in this first run: the guest-side gates, the X5 body and the X9 forged
  requests. The gate pool run below did the guest-side gates. Still not run: the
  X1 filter byte diff in cluster, the X5 512 KiB body, the X9 forged requests, a
  worker restart, a node drain and a forkd crash. The last three take the scanner
  down.

#### Gate pool run

Run on 2026-11-24 from 08:11Z to 08:27Z on a separate pool, `gvisor-fork-gates`:
its own namespace and atespace, one worker, the production worker image (fork
`8cf248b96e08`), the production forkd and `runsc`. Joe asked for it
(2026-11-24) so that the guest-side gates run without touching the scanner
pool, `engine-gate` or the router. The guest was Alpine's busybox 1.37.0
running one script (`guest.sh`): each fork learns its mode from its actor name.
The first attempt (Job `-1`) failed at the seed because the busybox image has
no `/sys` and the rootfs is read-only (PR #8643 fixed it). Job `-2` ran once
(`summary result=fail`, from the storm only). This change removes the pool, its Jobs
and its policies. The code is in git history (PRs #8641, #8642, #8643).

| Gate | Method | Result | Evidence |
| --- | --- | --- | --- |
| X4 | `ident` x3: read `boot_id`, `uuid`, `/dev/urandom`, `/proc/self/maps`, `auxv` in 3 forks of one seed | Pass | `boot_id`, `uuid` and 16 bytes of `/dev/urandom` differ in every fork. Two mapped ranges and the `auxv` addresses are the same in all three (as designed: the layout is the seed's). `getrandom` and the `AT_RANDOM` bytes were not read. `ident-2` printed all its lines, then its RPC returned `exited` |
| X7 | `canary`: the template env holds a fake canary; the guest reads its own env and `/proc/$$/environ`, greps all `/proc/*/environ` for host markers, and lists four host paths | Pass | The child reads the canary in its own env (known: why the seed holds no secret). No host marker is visible (`KUBERNETES`, `POD_UID`, `WORKER_POOL`, `NODE_NAME`, `OTEL_`, `SSL_CERT`: 0 hits). `/var/lib/ate`, `/var/run/secrets`, `/run/podidentity.podcert.ate.dev` and `/sys/fs/cgroup/forkd` do not exist in the guest. The canary was in the template, not in the worker's env |
| X5 (guest) | `net`: addresses, routes, resolver, `nslookup`, `wget`, `nc` | Partial | The guest has `lo`, `eth0` `169.254.17.2/30` and a default route via `169.254.17.1`. It has no `/etc/resolv.conf`. `nslookup` times out. `wget http://example.com/` fails on the name. `wget http://1.1.1.1/` ends with `error getting response`. `nc 1.1.1.1 443 -e true` exits 0: a TCP connect completes in the guest, and no data comes back. The connect ends in the worker pod: 0 packets on node-1, 0 flows from the worker (see "Where the connect ends") |
| X6 memory | `mem`: a fork allocates 200 MB under a 64 MiB limit | Pass | The kernel killed the fork's `gvisor_sentry` at 08:12:44Z (`oom-kill` in the pod's cgroup). The worker did not restart (0 restarts); the RPC returned `exited before its wakeup probe passed: oom` |
| X6 log | `log`: a fork writes 3 MB of stdout, the limit is 1 MiB | Pass | The fork went `RUNNING>CRASHED`; `log survived` never printed |
| X6 pids | `pids`: a fork starts 400 `sleep` in the background, the limit is 64 | Pass, not by the pids cap | The fork died before `pids spawned` (`RUNNING>CRASHED`). The kernel logged an OOM kill of its sentry at 08:13:19Z. `pids.events` of the pod is `max 0`. The 64-process cap was not seen as the stop |
| X6 lifetime | `lifetime`: a fork sleeps 3000 s, the limit is 300 s | Pass | `RUNNING>CRASHED>GONE` after 308 s (the worker reports an expiry as a crash) |
| X6 leak | 1000 forks, 4 at a time (`storm`), then the pod's cgroup, the pod's network namespace, host veths, actor directories | Pass for the leak, see the storm for the failures | After the storm the pod's cgroup tree has only `worker` and `forkd`. The pod namespace has `lo` and `eth0` only. The host has 0 `fdh` veths. Memory peak of the pod: 235 MiB of 768 MiB; `memory.events` `oom_kill 2` (the two kills above, none during the storm). CPU throttled 2 times in 52 min |
| X1 filter bytes | `hold`: a fork waits 250 s for a ptrace dump on the node | Not run | The `hold` fork ran 253 s. Nobody dumped its filters. The off-cluster byte diff stands |
| X5 512 KiB body | Through the router | Not run | Needs a router client identity (an `ate-client` grant for Joe to decide) |
| X9 forged requests | To atelet and the worker | Not run | Needs their certificates. The unit tests stay the evidence |

The storm: 1000 forks of mode `noop`, 4 at a time, 234 s. 721 forks passed the
wakeup probe and 279 returned `the forked sandbox ended before its wakeup probe
passed: exited`. The guest explains the window, and no limit was hit:

- Every failure took 1.06 to 1.29 s (median 1.14 s) in `ForkWorkload`. The guest
  exits 1 s after it starts (`sleep 1`, then `noop` has no work). A fork whose
  probe is later than that finds no listener.
- The 721 passes took 0.05 to 1.14 s (median 0.48 s, p90 0.87 s). Each fork
  starts a shell, pipes and `nc` before the probe can pass. What made the probe
  late (the 250m fork limit or 4 forks at a time) was not isolated.
- The failure rate is the same in every 100 forks (25, 25, 32, 19, 32, 24, 29,
  32, 27, 34), so it is not growth. No leak, no OOM and no pids event in the
  window; the worker did not restart; CPU throttling was 2 events in all.
- `ident-2` (1 of 3) failed the same way, and `mem-1`, `log-1`, `pids-1` and
  `lifetime-1` were the intended kills.
- The production pool ran 42 forks in 3 h with all probes passing in 34 to 73 ms
  (median 54 ms): its guest is an engine that listens at once and lives for
  minutes.

So the failures are not a sizing number for the gate pool. No isolation or
capacity defect shows. The decision (Joe, 2026-11-24): no more gate runs; learn
from production traffic. Production requests were sized from measured use in a
separate PR (#8646).

Run 3 (Job `-3`, 09:03Z to 09:15Z, no storm, `summary result=ok`) repeated the
modes with the same outcomes: `mem-1` and `pids-1` were killed, `hold-1` ran 253
s, `lifetime-1` ended at 308.6 s. `ident-2`, `ident-3` and `log-1` returned
`exited before its wakeup probe passed`, the same probe-late effect as the storm
(`log-1` also hits its log cap).

##### Where the connect ends

The connect in `net-1` ends in the worker pod, not outside it. Both templates
(the gate's and the engine's) set `FORK_EGRESS_NONE`, and both pools run the same
worker image (`ateworker-gvisor` fork `8cf248b96e08`).

- Source (the deployed commit): the worker gives a forked actor `eth0`
  `169.254.17.2/30` and redirects its TCP to the worker's own egress listener in
  a gateway namespace (`internal/ateworker/actornet`). `ActivateEgress` with no
  egress is a no-op, so the listener has no dialer. It accepts the connection and
  closes it at once (`internal/atunnel/egress/egress.go`, `handle`: "the actor
  sees this as a connection that closes right away"). It never dials out.
- Evidence of a second run (Job `-3`, 09:04:40Z to 09:04:53Z, same guest result:
  `nc 1.1.1.1 443 -e true` exits 0, `wget http://1.1.1.1/` gives
  `error getting response`): `tcpdump -i any host 1.1.1.1` on node-1 saw 0
  packets, and a second `tcpdump` for any TCP SYN to a non-private address saw 0.
  A `curl` from node-1 itself at 09:05:39Z showed in the first capture, so the
  capture works. `hubble observe --ip <worker pod IP>` showed only the kubelet's
  probes of the worker, and no flow from the worker to anything else.
- A second layer: the namespace's `substrate-workers` policy lets a worker send to
  `atenet-egress` on 8443 only. Cilium drops any other egress from the worker pod.
- Production: the engine's template has `FORK_EGRESS_NONE` and the same worker
  code, so its children have the same path: a connect completes in the worker
  and ends there, and the request bodies a child holds cannot leave by this
  path. The engine template itself was not run on the gate pool: that would
  need a second template in the engine's atespace, which engine-gate owns.

To repeat X1 to X3, run `python3 -I gvisor-fork/xgates/collect.py <outdir> ...` as
root on the worker's node (x86_64). Pass each child (`pgrep -P <seed sandbox pid>`),
then the template stub, forkd and the worker, as `label=pid`. It never attaches to
a process. The X5, X6, X7 and X9 reads are by hand: the cgroup files under
`/sys/fs/cgroup/.../forkd/`, `nsenter -t <child> -n ip -o link`, the process
environment names, and `sha256sum` of the seed's `rootfs.erofs`.

Known gaps against a normal sandbox stay open.

- Each child runs with only the small seccomp filter for 20 to 50 ms after the
  clone. The seed and the workers run unfiltered for their whole life, so they
  hold trusted code only.
- Children share the seed's user and cgroup namespace and UID.
- The worker keeps `CAP_SYS_ADMIN`.
- Siblings share clean seed pages.
- Every child has the same ASLR, canary and `AT_RANDOM`.
- The fork build refuses non-AF_UNIX sockets before the checkpoint. A template
  still listens only after the fork. A seed's AF_UNIX listener passes to every
  child.
- Children share read-write `/dev/null` descriptors. They also share
  append-only log descriptors if debug logs are set.
- A child's memory limit covers private pages only. The seed cgroup is charged
  for the shared seed pages.
- The KVM platform adds host kernel surface (accepted).

The Job checks the API side of X6 and X9 only. A request through the router
(X5) needs a router client certificate, which is a new grant for Joe to decide.
X1 to X4 and X7 need node access.

#### Roll back

Order matters: the gate stays on until nothing uses it.

- Delete every actor that uses a fork template, then the fork templates
  (`kubectl ate --preview delete actor-template`). These calls need an owner
  identity (`ate-client` or the kagent controller, `bootstrapOwners`), not the
  node-1 sessions account: run them from a Job as `ate-client`, as the
  conformance Job does, or as Joe. `DeleteActorTemplate`
  deletes the template's seeds itself, while the gate is on. Only the gate-on
  reconciler and reaper do that cleanup.
- Confirm that no forked actor remains: `kubectl ate get actors -a <atespace>`
  lists none for each fork atespace, and `kubectl ate get actor-template -a
  <atespace>` lists no fork template.
- Set the pool's `replicas` to 0 and check that its pod is gone, before the
  next step.
- Then remove `ForkSeed` from the `--preview` patch in
  `resources/kustomization.yaml`. This is cluster-affecting
  like step 7: it rolls the control plane. Joe approves it. The controller
  gives the gate to KVM workers only, so no other pool's worker changes (the
  KVM pool has no pod by now). Verify an existing actor after the roll.
- Then set the three image pins to the v1.1.0 digests and unwire the
  directory. The WorkerPool CRD stays. It only gains an optional field, and
  removing it would delete every WorkerPool.

#### Tenancy

One seed serves one atespace. The control plane refuses an Actor in another
atespace that uses the template. There is no per-tenant pool, because every
template runs our own pinned engine image (Joe, 2026-11-22).

Revisit when any seed or template runs code that is not ours. Revisit when a
second tenant appears or an untrusted author writes a template. Per-tenant pools
are then mandatory: siblings share clean seed pages, so they share a
cache-timing channel.

Request bodies are untrusted input to the engine. A child is contained by its
own sandbox, single use, no egress and short-lived tokens.

## Observability

Useful starting points in the `metrics` dataset, all filtered on
`k8s.cluster.name = factory`:

- Node headroom: `MAX(k8s.node.memory.working_set)`, `MAX(k8s.node.cpu.usage)`
  and `MAX(system.memory.usage)` grouped by `k8s.node.name`.
- Busiest pods: `MAX(k8s.pod.memory.working_set)` grouped by
  `k8s.namespace.name` and `k8s.pod.name`.
- Policy drops: `SUM(hubble_drop_total)` grouped by `reason`,
  `source_namespace` and `traffic_direction`.
- Scrape health: `MIN(up)` grouped by `service.name` and
  `service.instance.id`; a target at 0 is unreachable.
- etcd: `MIN(kubernetes_healthcheck)` grouped by `name` and
  `service.instance.id` (etcd and etcd-readiness, per API server), and
  `MAX(apiserver_storage_size_bytes)`.

For pod logs, query the `factory-k8s-logs` dataset and group by
`k8s.workload.name` and `k8s.namespace.name`. etcd's own metrics listen on 127.0.0.1:2381 on each node,
out of a pod's reach, so etcd health comes from the API servers' readiness
checks instead.

### API audit events

Each server node writes every API request to `/var/log/k3s-audit` at the
Metadata level ([policy](nodes/audit-policy.yaml)): the identity, verb,
object and response code, and never a request or response body. A node keeps
at most 250 MB of it, in five files (`nodes/k3s-config.yaml`). The three
servers logged about three million requests on 2026-12-02, so the copy on a
node is short-lived. The log agent exports the security-relevant part to the
`factory-k8s-logs` dataset
([HOME-1195](https://factory-plan.jomcgi.dev/factory/issue/HOME-1195)). The
rest stays on the node until the log rotates.

```mermaid
flowchart TD
  E["Audit event"] --> R{"HTTP 401 or 403, or denied by a policy?"}
  R -->|yes| KR["Export: refused"]
  R -->|no| H{"healthz, livez or readyz path?"}
  H -->|yes| D["Drop"]
  H -->|no| U{"Machine identity that does not impersonate?"}
  U -->|no| KU["Export: user"]
  U -->|yes| I{"exec, attach, portforward or proxy?"}
  I -->|yes| KI["Export: interactive"]
  I -->|no| P{"Reported by admission, and not a dry run?"}
  P -->|yes| KP["Export: policy"]
  P -->|no| L{"On the routine list?"}
  L -->|yes| D
  L -->|no| S{"get, list, watch or dry run?"}
  S -->|no| KC["Export: change"]
  S -->|yes| Q{"On a Secret, and not the end of a watch?"}
  Q -->|yes| KS["Export: secret"]
  Q -->|no| D
```

- A machine identity is a service account, a kubelet or a control plane
  component (`logs.auditFilter.machineUsers` in the collector chart's
  `values.yaml`). Every other identity has all of its requests exported: a
  person through Authentik, the admin certificate (`system:admin`),
  `system:anonymous` and any name the pattern does not know.
- A dry run changes nothing and returns the object, so it counts as a read.
  Argo CD dry-runs every resource of an Application with
  `ServerSideDiff=true` on each refresh. Only a create, update or patch with
  no subresource and a whole `dryRun=All` query segment counts. A delete
  ignores its query when it has a body, and a subresource such as
  `serviceaccounts/token` can still act, so neither is a dry run. Such
  events carry `audit.dry_run`.
- The routine list (`logs.auditFilter.routine` and, for this cluster,
  `routineExtra` in `values-factory.yaml`) names requests of machine
  identities that are dropped: leases, events, endpoints written by the
  endpoint controllers, status subresources, access reviews made for
  another identity, a kubelet's tokens, the pods and Jobs that
  built-in controllers derive from a workload, and the records that Argo CD,
  Cilium, Garage and the credential broker keep in their own objects.
- Two Secret reads are on that list: a kubelet's reads for its own pods,
  which the node authorizer limits, and Argo CD's dry runs of the Secrets
  it manages. Every other Secret read is exported, including the polls of
  `factory-broker` and `garage-init`: their Roles can read more Secrets than
  the ones they poll.
- No entry may match a change to a Secret or an RBAC object.
  `collector_optin_test.py` checks that, and runs the collector on one
  audit line for each rule.
- A read of an RBAC object by a machine identity is dropped. A change to
  one is always exported.
- A policy in audit mode (`validationActions: [Audit, Warn]`) and the audit
  level of Pod Security let a request through and write a report in its audit
  event. The export has the report in `audit.policy_failures` or
  `audit.pod_security`. `audit.denied_by` names the policy that denied a
  request.

Each exported event has `audit.keep` (the reason in the diagram),
`audit.user`, `audit.verb`, `audit.resource`, `audit.namespace`,
`audit.subresource`, `audit.response_code`, `audit.path` (no query string)
and `audit.stage`, plus `audit.dry_run` on a dry run. To see what the export holds, filter on
`audit.keep exists` and group by `audit.keep`, `audit.user` and
`audit.resource`. If one group grows, add a routine entry for it, with its
count, in `values-factory.yaml`.

To see what a policy in audit mode reports, filter on
`audit.policy_failures contains <policy name>` and group by `audit.namespace`
and `audit.user`. Do this before you change its action to `Deny`. The path of a
create request has no object name, so find a reported pod by its namespace. An
object that nobody created or changed in the period is not in the result.

The node audit policy could drop the same requests before they are written.
That also keeps more days of the log on the node. It needs a new policy file
and a k3s restart on each server (`nodes/install-node.sh`), so the filter is
in the collector.

## Metrics view

`resources/prometheus.yml` names every target, and a new one needs three
changes: a job there, an egress rule in `resources/network-policy.yaml`, and
an ingress rule at the target in `resources/scrape-ingress.yaml`. Those
ingress rules are CiliumClusterwideNetworkPolicies so they sync whether or
not the target's namespace exists yet, and leave with Prometheus. A target in
the prometheus namespace, such as kube-state-metrics or health-exporter, has
its ingress rule in `resources/network-policy.yaml`.

Batch jobs push their results to `prometheus-pushgateway`
(`resources/pushgateway.yaml`), which Prometheus scrapes with
`honor_labels`. It keeps them in memory only, so a restart loses them until
each job runs again. Only Prometheus and the factory TLA+ check
(`factory/factory-tla`) can reach it; a new pusher needs an ingress rule there.

Edit a dashboard by changing its JSON; Grafana rejects saves from the UI. Each
ConfigMap's name carries its content hash, so a change rolls the pod.

A panel shows a number only when its source answers. Take a zero from a
series that the source exports, as in `sum(x > bool 0)`. For a counter that
appears at its first event, use the source's `up`:
`sum(x) or 0 * (min(up{job="source"}) == 1)`. Never use `vector(0)` or a
number in `noValue`. Grafana shows a missing value in the base threshold's
colour, so a stat with a green base also maps `null+nan` to "No data" in
another colour. `dashboards_test.py` checks these rules.

After the OIDC client secret in `grafana/grafana-oidc` changes, restart the
Grafana Deployment to load the new value. Grafana reads it at startup.

The break-glass admin's password is generated at each start into memory:

```bash
KUBECONFIG=~/.kube/factory.yaml kubectl -n grafana exec deploy/grafana -c grafana -- \
  cat /run/grafana/admin-password
KUBECONFIG=~/.kube/factory.yaml kubectl -n grafana port-forward svc/grafana 3000:3000
# open http://localhost:3000/login?disableAutoLogin=true and sign in as admin
KUBECONFIG=~/.kube/factory.yaml kubectl -n prometheus port-forward svc/prometheus 9090:9090
```

### Alerts

The Runbook link opens a read-only page at `factory-runbooks.jomcgi.dev`.
Without a session, Envoy redirects the browser to Authentik before serving
the page. After sign-in, Envoy checks the verified token’s `groups` claim.
Only members of `authentik Admins` and `factory-operators` can read a runbook
(matching `edge-authentik-oidc`). An authenticated user outside those groups
receives HTTP 403. The runbook HTTPRoute attaches
to the edge Gateway and inherits its default-deny SecurityPolicy. See the
[runbook route](platform/grafana/resources/runbooks-route.yaml),
[gateway policy](platform/edge/chart/templates/security-policy.yaml)
and [group authorization rule](platform/edge/chart/templates/_oidc.tpl).

Prometheus evaluates the rule files in `platform/prometheus/resources/rules/`
and sends firing alerts to one
Alertmanager (`resources/alertmanager.yaml`), which forwards them to alert-relay. The relay queries Prometheus for a graph
and posts it to the homelab Discord channel. Select a firing alert’s title
to inspect the same query in Grafana Explore. AlertRelayDown and
AlertNotificationsFailing go directly from Alertmanager to Discord. If a
direct post fails, AlertDirectDeliveryFailing reports it through the relay.
The path uses nothing in the hub, so an alert arrives while the hub is down. Alertmanager keeps silences in an
emptyDir: a restart forgets them. After a restart it sends nothing for two
minutes, until Prometheus has sent every firing alert again.

| Alert | Rule group |
| --- | --- |
| [AlertDirectDeliveryFailing](https://factory-runbooks.jomcgi.dev/AlertDirectDeliveryFailing) | [direct-delivery](platform/prometheus/resources/rules/direct-delivery.md) |
| [AlertRelayDown](https://factory-runbooks.jomcgi.dev/AlertRelayDown) | [relay](platform/prometheus/resources/rules/relay.md) |
| [AlertmanagerScrapeDown](https://factory-runbooks.jomcgi.dev/AlertmanagerScrapeDown) | [relay](platform/prometheus/resources/rules/relay.md) |
| [AlertNotificationsFailing](https://factory-runbooks.jomcgi.dev/AlertNotificationsFailing) | [relay](platform/prometheus/resources/rules/relay.md) |
| [ArgoCDAppMetricsMissing](https://factory-runbooks.jomcgi.dev/ArgoCDAppMetricsMissing) | [argocd](platform/prometheus/resources/rules/argocd.md) |
| [ArgoCDAppStuck](https://factory-runbooks.jomcgi.dev/ArgoCDAppStuck) | [argocd](platform/prometheus/resources/rules/argocd.md) |
| [ArgoCDHealFailed](https://factory-runbooks.jomcgi.dev/ArgoCDHealFailed) | [argocd](platform/prometheus/resources/rules/argocd.md) |
| [ArgoCDHealerCovering](https://factory-runbooks.jomcgi.dev/ArgoCDHealerCovering) | [argocd](platform/prometheus/resources/rules/argocd.md) |
| [AteFilesystemCritical](https://factory-runbooks.jomcgi.dev/AteFilesystemCritical) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [AteFilesystemFilling](https://factory-runbooks.jomcgi.dev/AteFilesystemFilling) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [CNPGBackupRetentionExceeded](https://factory-runbooks.jomcgi.dev/CNPGBackupRetentionExceeded) | [cnpg-backups](platform/prometheus/resources/rules/cnpg-backups.md) |
| [CertificateNotReady](https://factory-runbooks.jomcgi.dev/CertificateNotReady) | [certificates](platform/prometheus/resources/rules/certificates.md) |
| [CertificateNotRenewed](https://factory-runbooks.jomcgi.dev/CertificateNotRenewed) | [certificates](platform/prometheus/resources/rules/certificates.md) |
| [CloudflareCredentialRefused](https://factory-runbooks.jomcgi.dev/CloudflareCredentialRefused) | [cloudflare](platform/prometheus/resources/rules/cloudflare.md) |
| [CloudflarePublishFailing](https://factory-runbooks.jomcgi.dev/CloudflarePublishFailing) | [cfgate](platform/prometheus/resources/rules/cfgate.md) |
| [EdgeKeyReadsFailing](https://factory-runbooks.jomcgi.dev/EdgeKeyReadsFailing) | [edge-sign-in](platform/prometheus/resources/rules/edge-sign-in.md) |
| [EdgeSignInRefused](https://factory-runbooks.jomcgi.dev/EdgeSignInRefused) | [edge-sign-in](platform/prometheus/resources/rules/edge-sign-in.md) |
| [EgressScanBlockSpike](https://factory-runbooks.jomcgi.dev/EgressScanBlockSpike) | [egress-scan](platform/prometheus/resources/rules/egress-scan.md) |
| [EgressScanCapacityLimited](https://factory-runbooks.jomcgi.dev/EgressScanCapacityLimited) | [egress-scan](platform/prometheus/resources/rules/egress-scan.md) |
| [EgressScanDetectorFailing](https://factory-runbooks.jomcgi.dev/EgressScanDetectorFailing) | [egress-scan](platform/prometheus/resources/rules/egress-scan.md) |
| [EgressScanScrapeDown](https://factory-runbooks.jomcgi.dev/EgressScanScrapeDown) | [egress-scan](platform/prometheus/resources/rules/egress-scan.md) |
| [FactoryCodexGrantNotReady](https://factory-runbooks.jomcgi.dev/FactoryCodexGrantNotReady) | [codex](platform/prometheus/resources/rules/codex.md) |
| [FactoryCodexQuotaExhausted](https://factory-runbooks.jomcgi.dev/FactoryCodexQuotaExhausted) | [codex](platform/prometheus/resources/rules/codex.md) |
| [FactoryCodexQuotaLow](https://factory-runbooks.jomcgi.dev/FactoryCodexQuotaLow) | [codex](platform/prometheus/resources/rules/codex.md) |
| [FactoryCodexQuotaReadingStale](https://factory-runbooks.jomcgi.dev/FactoryCodexQuotaReadingStale) | [codex](platform/prometheus/resources/rules/codex.md) |
| [FactoryConnectorStalled](https://factory-runbooks.jomcgi.dev/FactoryConnectorStalled) | [factory-dispatch](platform/prometheus/resources/rules/factory-dispatch.md) |
| [FactoryEgressIPChanged](https://factory-runbooks.jomcgi.dev/FactoryEgressIPChanged) | [cloudflare](platform/prometheus/resources/rules/cloudflare.md) |
| [FactoryHealthStale](https://factory-runbooks.jomcgi.dev/FactoryHealthStale) | [factory-health](platform/prometheus/resources/rules/factory-health.md) |
| [FactoryHealthUnhealthy](https://factory-runbooks.jomcgi.dev/FactoryHealthUnhealthy) | [factory-health](platform/prometheus/resources/rules/factory-health.md) |
| [FactoryItsaplanOutage](https://factory-runbooks.jomcgi.dev/FactoryItsaplanOutage) | [factory-connector](platform/prometheus/resources/rules/factory-connector.md) |
| [FactoryGuardedPushCleanupOverdue](https://factory-runbooks.jomcgi.dev/FactoryGuardedPushCleanupOverdue) | [Guarded push probe](../factory/push-guard/README.md) |
| [FactoryGuardedPushProbeFailed](https://factory-runbooks.jomcgi.dev/FactoryGuardedPushProbeFailed) | [Guarded push probe](../factory/push-guard/README.md) |
| [FactoryPlannerBreakerOpen](https://factory-runbooks.jomcgi.dev/FactoryPlannerBreakerOpen) | [factory-connector](platform/prometheus/resources/rules/factory-connector.md) |
| [FactoryV2ArtifactsDown](https://factory-runbooks.jomcgi.dev/FactoryV2ArtifactsDown) | [factory-v2](platform/prometheus/resources/rules/factory-v2.md) |
| [FactoryV2ArtifactsIntsecDown](https://factory-runbooks.jomcgi.dev/FactoryV2ArtifactsIntsecDown) | [factory-v2](platform/prometheus/resources/rules/factory-v2.md) |
| [FactoryV2SchedulesStopped](https://factory-runbooks.jomcgi.dev/FactoryV2SchedulesStopped) | [factory-v2-runs](platform/prometheus/resources/rules/factory-v2-runs.md) |
| [FactoryV2StepFailing](https://factory-runbooks.jomcgi.dev/FactoryV2StepFailing) | [factory-v2-runs](platform/prometheus/resources/rules/factory-v2-runs.md) |
| [FactoryV2StepRetrying](https://factory-runbooks.jomcgi.dev/FactoryV2StepRetrying) | [factory-v2-runs](platform/prometheus/resources/rules/factory-v2-runs.md) |
| [FactoryV2TemporalDown](https://factory-runbooks.jomcgi.dev/FactoryV2TemporalDown) | [factory-v2](platform/prometheus/resources/rules/factory-v2.md) |
| [FactoryV2WorkerDown](https://factory-runbooks.jomcgi.dev/FactoryV2WorkerDown) | [factory-v2](platform/prometheus/resources/rules/factory-v2.md) |
| [SessionMeshAuditOutage](https://factory-runbooks.jomcgi.dev/SessionMeshAuditOutage) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [SessionMeshIdpLagHigh](https://factory-runbooks.jomcgi.dev/SessionMeshIdpLagHigh) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [SessionMeshMeterBudgetExhausted](https://factory-runbooks.jomcgi.dev/SessionMeshMeterBudgetExhausted) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [SessionMeshMeterBudgetLow](https://factory-runbooks.jomcgi.dev/SessionMeshMeterBudgetLow) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [SessionMeshMeterLedgerOutage](https://factory-runbooks.jomcgi.dev/SessionMeshMeterLedgerOutage) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [SessionMeshMeterUsageBacklog](https://factory-runbooks.jomcgi.dev/SessionMeshMeterUsageBacklog) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [SessionMeshOverloadHigh](https://factory-runbooks.jomcgi.dev/SessionMeshOverloadHigh) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [SessionMeshRevocationCutSlow](https://factory-runbooks.jomcgi.dev/SessionMeshRevocationCutSlow) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [SessionMeshWakeCircuitOpen](https://factory-runbooks.jomcgi.dev/SessionMeshWakeCircuitOpen) | [session-mesh](platform/prometheus/resources/rules/session-mesh.md) |
| [FailedPodsPilingUp](https://factory-runbooks.jomcgi.dev/FailedPodsPilingUp) | [failed-pods](platform/prometheus/resources/rules/failed-pods.md) |
| [BosunArchiveWritesLost](https://factory-runbooks.jomcgi.dev/BosunArchiveWritesLost) | [discord-bridge](platform/prometheus/resources/rules/discord-bridge.md) |
| [BosunDiscordBridgeMissing](https://factory-runbooks.jomcgi.dev/BosunDiscordBridgeMissing) | [discord-gateway](platform/prometheus/resources/rules/discord-gateway.md) |
| [BosunDiscordGatewayDisconnected](https://factory-runbooks.jomcgi.dev/BosunDiscordGatewayDisconnected) | [discord-gateway](platform/prometheus/resources/rules/discord-gateway.md) |
| [BosunTurnsFailing](https://factory-runbooks.jomcgi.dev/BosunTurnsFailing) | [discord-bridge](platform/prometheus/resources/rules/discord-bridge.md) |
| [CNPGBackupFailed](https://factory-runbooks.jomcgi.dev/CNPGBackupFailed) | [cnpg-backups](platform/prometheus/resources/rules/cnpg-backups.md) |
| [CNPGBackupStale](https://factory-runbooks.jomcgi.dev/CNPGBackupStale) | [cnpg-backups](platform/prometheus/resources/rules/cnpg-backups.md) |
| [CNPGPrimaryMissing](https://factory-runbooks.jomcgi.dev/CNPGPrimaryMissing) | [cnpg-backups](platform/prometheus/resources/rules/cnpg-backups.md) |
| [CNPGRecoveryWindowShort](https://factory-runbooks.jomcgi.dev/CNPGRecoveryWindowShort) | [cnpg-backups](platform/prometheus/resources/rules/cnpg-backups.md) |
| [CNPGReplicaMissing](https://factory-runbooks.jomcgi.dev/CNPGReplicaMissing) | [cnpg-backups](platform/prometheus/resources/rules/cnpg-backups.md) |
| [CNPGStaleReplicaPromoted](https://factory-runbooks.jomcgi.dev/CNPGStaleReplicaPromoted) | [cnpg-promotions](platform/prometheus/resources/rules/cnpg-promotions.md) |
| [CNPGWALArchiveStuck](https://factory-runbooks.jomcgi.dev/CNPGWALArchiveStuck) | [cnpg-backups](platform/prometheus/resources/rules/cnpg-backups.md) |
| [FactoryDBRestoreDrillFailed](https://factory-runbooks.jomcgi.dev/FactoryDBRestoreDrillFailed) | [factory-db-drill](platform/prometheus/resources/rules/factory-db-drill.md) |
| [FactoryDBRestoreDrillStale](https://factory-runbooks.jomcgi.dev/FactoryDBRestoreDrillStale) | [factory-db-drill](platform/prometheus/resources/rules/factory-db-drill.md) |
| [CPURequestAboveUse](https://factory-runbooks.jomcgi.dev/CPURequestAboveUse) | [cpu-requests](platform/prometheus/resources/rules/cpu-requests.md) |
| [CPURequestsBlockScheduling](https://factory-runbooks.jomcgi.dev/CPURequestsBlockScheduling) | [cpu-scheduling](platform/prometheus/resources/rules/cpu-scheduling.md) |
| [ContainerMemoryNearLimit](https://factory-runbooks.jomcgi.dev/ContainerMemoryNearLimit) | [container-memory](platform/prometheus/resources/rules/container-memory.md) |
| [ContainerOOMKilled](https://factory-runbooks.jomcgi.dev/ContainerOOMKilled) | [container-memory](platform/prometheus/resources/rules/container-memory.md) |
| [CronJobNotSucceeding](https://factory-runbooks.jomcgi.dev/CronJobNotSucceeding) | [jobs](platform/prometheus/resources/rules/jobs.md) |
| [EtcdSnapshotMetricsMissing](https://factory-runbooks.jomcgi.dev/EtcdSnapshotMetricsMissing) | [etcd-snapshots](platform/prometheus/resources/rules/etcd-snapshots.md) |
| [EtcdSnapshotStale](https://factory-runbooks.jomcgi.dev/EtcdSnapshotStale) | [etcd-snapshots](platform/prometheus/resources/rules/etcd-snapshots.md) |
| [GarageBootstrapStale](https://factory-runbooks.jomcgi.dev/GarageBootstrapStale) | [garage-bootstrap](platform/prometheus/resources/rules/garage-bootstrap.md) |
| [GarageClusterUnhealthy](https://factory-runbooks.jomcgi.dev/GarageClusterUnhealthy) | [garage](platform/prometheus/resources/rules/garage.md) |
| [GarageNodeDown](https://factory-runbooks.jomcgi.dev/GarageNodeDown) | [garage](platform/prometheus/resources/rules/garage.md) |
| [GaragePodRestarting](https://factory-runbooks.jomcgi.dev/GaragePodRestarting) | [garage](platform/prometheus/resources/rules/garage.md) |
| [GarageResyncErrors](https://factory-runbooks.jomcgi.dev/GarageResyncErrors) | [garage](platform/prometheus/resources/rules/garage.md) |
| [GarageWritesRefused](https://factory-runbooks.jomcgi.dev/GarageWritesRefused) | [garage-writes](platform/prometheus/resources/rules/garage-writes.md) |
| [HomeAssistantBackupStale](https://factory-runbooks.jomcgi.dev/HomeAssistantBackupStale) | [home-assistant-backups](platform/prometheus/resources/rules/home-assistant-backups.md) |
| [RecoveryCronJobMissing](https://factory-runbooks.jomcgi.dev/RecoveryCronJobMissing) | [recovery-jobs](platform/prometheus/resources/rules/recovery-jobs.md) |
| [RoamBackupStale](https://factory-runbooks.jomcgi.dev/RoamBackupStale) | [roam-backups](platform/prometheus/resources/rules/roam-backups.md) |
| [ClaudeScratchCleanupFailed](https://factory-runbooks.jomcgi.dev/ClaudeScratchCleanupFailed) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeIOStalled](https://factory-runbooks.jomcgi.dev/NodeIOStalled) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeMemoryHigh](https://factory-runbooks.jomcgi.dev/NodeMemoryHigh) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeMemoryPressure](https://factory-runbooks.jomcgi.dev/NodeMemoryPressure) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeNotReady](https://factory-runbooks.jomcgi.dev/NodeNotReady) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeOutOfMemory](https://factory-runbooks.jomcgi.dev/NodeOutOfMemory) | [node-oom](platform/prometheus/resources/rules/node-oom.md) |
| [NodePIDPressure](https://factory-runbooks.jomcgi.dev/NodePIDPressure) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeRestarted](https://factory-runbooks.jomcgi.dev/NodeRestarted) | [node-restarts](platform/prometheus/resources/rules/node-restarts.md) |
| [OtelExportFailing](https://factory-runbooks.jomcgi.dev/OtelExportFailing) | [otel](platform/prometheus/resources/rules/otel.md) |
| [OtelExportVolumeHigh](https://factory-runbooks.jomcgi.dev/OtelExportVolumeHigh) | [otel](platform/prometheus/resources/rules/otel.md) |
| [OtelSpansDiscarded](https://factory-runbooks.jomcgi.dev/OtelSpansDiscarded) | [otel](platform/prometheus/resources/rules/otel.md) |
| [PodCrashLooping](https://factory-runbooks.jomcgi.dev/PodCrashLooping) | [workloads](platform/prometheus/resources/rules/workloads.md) |
| [WorkloadUnavailable](https://factory-runbooks.jomcgi.dev/WorkloadUnavailable) | [workloads](platform/prometheus/resources/rules/workloads.md) |
| [GarageS3ServerErrors](https://factory-runbooks.jomcgi.dev/GarageS3ServerErrors) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeDiskCritical](https://factory-runbooks.jomcgi.dev/NodeDiskCritical) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeDiskFilling](https://factory-runbooks.jomcgi.dev/NodeDiskFilling) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeDiskMetricsMissing](https://factory-runbooks.jomcgi.dev/NodeDiskMetricsMissing) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeDiskPressure](https://factory-runbooks.jomcgi.dev/NodeDiskPressure) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [NodeDriveFailing](https://factory-runbooks.jomcgi.dev/NodeDriveFailing) | [drives](platform/prometheus/resources/rules/drives.md) |
| [NodeDriveHealthMissing](https://factory-runbooks.jomcgi.dev/NodeDriveHealthMissing) | [drives](platform/prometheus/resources/rules/drives.md) |
| [NodeDriveWorn](https://factory-runbooks.jomcgi.dev/NodeDriveWorn) | [drives](platform/prometheus/resources/rules/drives.md) |
| [OnePasswordSyncFailing](https://factory-runbooks.jomcgi.dev/OnePasswordSyncFailing) | [onepassword](platform/prometheus/resources/rules/onepassword.md) |
| [PodsUnschedulable](https://factory-runbooks.jomcgi.dev/PodsUnschedulable) | [nodes](platform/prometheus/resources/rules/nodes.md) |
| [PrometheusMemoryNearLimit](https://factory-runbooks.jomcgi.dev/PrometheusMemoryNearLimit) | [prometheus](platform/prometheus/resources/rules/prometheus.md) |
| [PrometheusRuleEvaluationFailures](https://factory-runbooks.jomcgi.dev/PrometheusRuleEvaluationFailures) | [prometheus](platform/prometheus/resources/rules/prometheus.md) |
| [RunnerWarmTagStale](https://factory-runbooks.jomcgi.dev/RunnerWarmTagStale) | [runner-warm-tag](platform/prometheus/resources/rules/runner-warm-tag.md) |
| [ScotlandForecastStale](https://factory-runbooks.jomcgi.dev/ScotlandForecastStale) | [scotland-forecasts](platform/prometheus/resources/rules/scotland-forecasts.md) |
| [SandboxActorsNotStarting](https://factory-runbooks.jomcgi.dev/SandboxActorsNotStarting) | [actor-starts](platform/prometheus/resources/rules/actor-starts.md) |
| [SandboxCPUThrottled](https://factory-runbooks.jomcgi.dev/SandboxCPUThrottled) | [cpu-throttle](platform/prometheus/resources/rules/cpu-throttle.md) |
| [ScrapeJobMissing](https://factory-runbooks.jomcgi.dev/ScrapeJobMissing) | [scrape](platform/prometheus/resources/rules/scrape.md) |
| [ScrapeTargetDown](https://factory-runbooks.jomcgi.dev/ScrapeTargetDown) | [scrape](platform/prometheus/resources/rules/scrape.md) |
| [WorkerPoolCPUThrottled](https://factory-runbooks.jomcgi.dev/WorkerPoolCPUThrottled) | [cpu-throttle](platform/prometheus/resources/rules/cpu-throttle.md) |

#### Alert issues

An alert that keeps firing gets a HOME issue, so it has an owner
([HOME-1171](https://factory-plan.jomcgi.dev/factory/issue/HOME-1171)).
Every 5 min the factory connector reads Prometheus's firing alerts and the
`ALERTS` history of the last 7 days. An alert that fired for 24 h in total
gets one issue in Todo with the `Alerts` label and no assignee or delegate.
The history total counts gaps from restarts and flapping, so an alert that
fires on and off for days also qualifies. Factory triage routes the issue.

```mermaid
stateDiagram-v2
  [*] --> Watching: alert fires
  Watching --> Filed: 24 h in total in 7 days → create issue
  Filed --> Resolved: no firing for 1 h → comment
  Resolved --> Filed: fires again → comment
```

- One issue per alert identity (all labels). factory-db table
  `alert_ticket` holds the fingerprint and the issue key. A marker in the
  description finds the issue again after a lost create.
- The issue holds the summary, action, labels, graph query, runbook and
  Grafana links to the graph and the `ALERTS` series.
- A flapping alert gets at most one comment a day. After the gap, one
  comment reports the current state if it changed.
- The connector never closes the issue. Close it when the cause is fixed.
- Calls use the coordinator key and its shared request limits, at most 5
  tracker writes per pass. Each pass is a `factory.alert_tickets` trace.
- `connector.alertTickets` in the factory chart sets the timings;
  `enabled: false` turns it off. The itsaplan bootstrap creates the label.

The relay reads `webhook-url` and the direct receiver reads
`direct-webhook-url` from the same 1Password item. While
`direct-webhook-url` does not exist, the direct receiver uses `webhook-url`.
Create a distinct webhook for each field: in the Discord channel open
Edit Channel, Integrations, Webhooks, New Webhook, and copy the URL. If the
item is missing, Alertmanager starts but logs a failed send for each alert.
Main publishes the relay image, packages its digest in the alert-relay OCI chart,
and writes the published chart version to the Prometheus Argo CD Application. Argo CD renders both its chart and
Git sources, waits for the relay Deployment to become healthy in wave 0, then
applies the Alertmanager receiver change in wave 1. After rollout,
check the ready pod in the factory namespace. Compare its image ID with the
manifest digest in the published chart's image reference.

```bash
export KUBECONFIG=~/.kube/factory.yaml
kubectl -n prometheus rollout status deployment/alert-relay
kubectl -n prometheus get pod -l app.kubernetes.io/name=alert-relay \
  -o custom-columns='POD:.metadata.name,IMAGE:.spec.containers[0].image,IMAGE_ID:.status.containerStatuses[0].imageID,READY:.status.containerStatuses[0].ready'
```

To test the path:

```bash
KUBECONFIG=~/.kube/factory.yaml kubectl -n prometheus port-forward svc/alertmanager 9093:9093 &
curl -s -X POST -H 'Content-Type: application/json' http://localhost:9093/api/v2/alerts \
  -d '[{"labels":{"alertname":"AlertPathTest"},"annotations":{"summary":"Test relay availability (minimum 1 replica)","graph":"up{job=\"prometheus\"}","threshold":"1","action":"Verify the attached graph.","runbook":"https://github.com/jomcgi-org/homelab/blob/main/projects/home-cluster/README.md#alertrelaydown"}}]'
```

That alert goes through the relay. To test the direct path, set `alertname` to
`AlertRelayDown`.

Each rule group has its own files in
[`platform/prometheus/resources/rules/`](platform/prometheus/resources/rules/README.md).
`<group>.md` there lists the alerts of the group and when each one fires.

#### CNPGBackupRetentionExceeded

Check the latest scheduled backup for the named cluster. Pruning follows the
daily backup. Inspect the backup logs for retention cleanup errors and confirm
the configured recovery window: 3 days for factory-db, temporal-db,
authentik-pg and grimoire. After the next successful backup and prune, confirm
the first recoverability point advances in Prometheus and the alert clears.

#### ArgoCDAppStuck

For an app the [healer](../../docs/runbooks/argocd-outofsync.md#healer) covers, the healer acts first and holds back ArgoCDAppStuck for at most one hour. When the healer gives up, ArgoCDHealFailed and ArgoCDAppStuck page. When the healer is down, ArgoCDAppStuck pages as before.

Every Application retries a failed automated sync without limit
(`retry.limit: -1`) with backoff. `retry.refresh: true` makes each retry
read the latest commit, so a fix on main ends the loop. That does not work for
a new chart version or inline Helm value of the Application: after the fix,
[terminate the old operation](../../docs/runbooks/argocd-outofsync.md#stuck-sync-operation).
The alert fires when the retries do not succeed within 1 h (HOME-950). kube-state-metrics
reads each Application's sync status, health and operation phase
(`prometheus/resources/kube-state-metrics-argocd.yaml`). Open
`https://factory-argocd.jomcgi.dev/applications/argocd/<name>` and read the
last sync result. Find the failing or Degraded resource and fix its cause.
Land the fix on main. After a fix outside Git, check whether the app still
needs a sync. If so, terminate any running operation and wait until no
operation is active. Sync only if the app still needs it. OutOfSync after a Succeeded sync is
drift and does not fire the alert; fix the manifest. Sync status Unknown for
1 h fires it too, because Argo CD then cannot compare the app with Git and
applies nothing. A one-time Job (a gate
run) whose result is read from its log carries
`argocd.argoproj.io/ignore-healthcheck: "true"`, so its failure does not make
the app Degraded.

`ArgoCDAppMetricsMissing` means `ArgoCDAppStuck` is blind. Read the
kube-state-metrics logs for its custom resource config, and check its
ClusterRole still lists and watches `applications.argoproj.io` and
`customresourcedefinitions`.

#### PrometheusMemoryNearLimit

Prometheus evaluates every alert, so an out-of-memory kill stops them all
until the pod restarts and replays its WAL. The limit is 4Gi
(`platform/prometheus/resources/prometheus.yaml`). The working set idles
near 1,070 MiB and reached 1,530 MiB on 2026-12-02 during wide range
queries (HOME-1196). The WAL replay at a start needs the most: the Go heap
in use peaked at 2,430 MiB that day. The alert reads the limit from
kube-state-metrics, so it follows the manifest.

1. Read the working set and its trend: the alert's graph, or
   `kubectl -n prometheus top pod prometheus-0 --containers`.
2. A step up that started with a query is a wide range query: a session's
   proxied read or a Grafana Explore query over days. Stop it. The working
   set falls within minutes.
3. A slow rise with no query is series growth: `prometheus_tsdb_head_series`
   rises too. Find the job that grew with
   `topk(10, sum by (job) (scrape_samples_scraped))`, and drop the new
   series in its `metric_relabel_configs`.
4. If the load is expected, raise the limit and the request in
   `prometheus.yaml`, and state the new measurements in its comment.

#### Writing an alert

Add a new alert as a new rule group in its own files. The
[rule file layout](platform/prometheus/resources/rules/README.md#add-an-alert)
gives the steps.

Write a `summary` that gives the observed value and the threshold, with units.
Give the responder one concrete next step in `action` and link the relevant
procedure in `runbook`. Set `graph` to a PromQL query that shows the cause
for the affected resource, and set `threshold` to the numeric boundary in
the graph’s units. Set `graph_title` to what the graph shows and `graph_unit`
to a short unit, such as `%` (both optional). Choose a `for` duration long
enough that a brief blip does not page anyone. Use `critical` only when a
person must act now.

Keep labels to what names the affected thing (node, pod, grant). A count,
a start time or a Job name that changes during one incident makes each
change a new alert and a new message; put it in an annotation
(`platform/prometheus/stack/rollout_test.py` checks for `count_values`). If the condition can
clear and return within minutes, set `keep_firing_for`. If one alert
implies another, add an inhibit rule in `platform/prometheus/stack/alertmanager.yml`.

#### AlertRelayDown

Inspect the alert-relay Deployment and pod events in the prometheus namespace.
Restore one ready replica and post the test alert above to verify delivery.

#### FactoryCodexQuotaLow, FactoryCodexQuotaExhausted

Read the grant's usage
on the broker's metrics: `factory_broker_grant_quota_used_percent` and
`factory_broker_quota_resets_at_seconds` (Prometheus, port-forward
`svc/prometheus` 9090). A person resets the plan or logs the broker in to
another account (`projects/factory/broker`, device login). Coder turns that
hung on HTTP 429 may need `connector cancel` afterwards.

#### FactoryCodexGrantNotReady

Log the broker in again with its device login
(`projects/factory/broker`). `refresh_blocked` means a refresh token was
reused; see the broker's logs first.

#### FactoryCodexQuotaReadingStale

Check the broker's usage reads
(`factory_broker_codex_usage_refresh_total` by outcome) and its logs.

#### FactoryHealthUnhealthy, FactoryHealthStale

These two alerts replace the hub's Honeycomb trigger
`jomcgi.dev /health composite unhealthy` (`aJgkA4vC2m8`) on
`https://jomcgi.dev/health`. HOME-261 removes that trigger and the hub route
with the catch-all.

```mermaid
flowchart LR
  job["health CronJob"] -- "PUT every 2 min" --> garage[("Garage factory-health")]
  garage -- "mirror copies every minute" --> r2[("R2 factory-public")]
  r2 -- "GET factory-data.jomcgi.dev, 60 s cache" --> exporter["health-exporter"]
  exporter -- "scrape every 30 s" --> prom["Prometheus rules"]
  prom -- "firing alert" --> am["Alertmanager"]
  am -- webhook --> relay["alert-relay"]
  relay -- "post with graph" --> discord["Discord"]
```

`health-exporter` in the prometheus namespace reads
`https://factory-data.jomcgi.dev/health.json` on each scrape. It calls no
cluster or Cloudflare API
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-260#comment-3909)).
It exports `factory_health_healthy`, `factory_health_generated_at_seconds`,
`factory_health_component_up` and `factory_health_read_success`. A failed read
sets `factory_health_read_success` to 0 and keeps the other series of the last
valid read, so a short read gap neither clears nor fires the alerts. A valid
read that drops a component drops its series, and the component leaves the
alert summary at that scrape. If Prometheus cannot scrape the exporter
(`up{job="factory-health"}` 0), `FactoryHealthUnhealthy` keeps the last
healthy flag for up to 15 min, and its summary says that the component list is
unknown. The next successful scrape replaces the flag and lists the down
components again.
`FactoryHealthStale` fires by 12 min after the last scrape, because the newest
`generatedAt` is then more than 10 min old for 2 min.

For `FactoryHealthUnhealthy`, read the file and check each down component. If
the summary says that the component list is unknown, the file still lists
them; also check the `health-exporter` pod in `prometheus`.

- `factory-cluster`: the `argocd` Application is not Healthy, or it did not
  reconcile in 15 min.
- `jomcgi-site-worker`: the Cloudflare read failed, or the Worker's latest
  deployment has no ID. Check that Secret `factory-health-cloudflare` exists
  in `factory-public`.
- `alert-test`: the alert check in
  [factory-public](../factory-public/README.md#alert-check) is on.

For `FactoryHealthStale`, compare the public `generatedAt` with the exporter's
reads (`kubectl -n prometheus logs deploy/health-exporter`). If the public
file is old, check the `health` and `factory-public-factory-public-mirror`
CronJobs in `factory-public`. If the mirror Job's log shows the R2 error
`403 AccessDenied`, Cloudflare refuses the R2 mirror key: fix its IP filter
as for `FactoryEgressIPChanged`, or replace the key.

#### FactoryEgressIPChanged, CloudflareCredentialRefused

Every factory Cloudflare API token and R2 key accepts calls only from the
home IPv4 address. At about 01:27Z on 2026-11-20 that address changed. Every
credential then failed, and the public data stayed 6 h old (HOME-634).

```mermaid
flowchart LR
  trace["exporter in prometheus"] -- "GET api.cloudflare.com/cdn-cgi/trace" --> cf["Cloudflare"]
  checks["exporter in each API token's namespace"] -- "read-only check every minute" --> cf
  mirror["mirror CronJobs, R2 key (not tested)"] -- "R2 copy of health.json" --> cf
  trace -- "factory_egress_ip_info" --> prom["Prometheus rules"]
  checks -- "factory_cloudflare_credential_auth_success" --> prom
  mirror -. "R2 refused: health.json gets old" .-> prom
  prom -- "firing alert" --> am["Alertmanager"]
  am -- webhook --> relay["alert-relay"]
  relay --> discord["Discord"]
```

`cloudflare-exporter` runs `resources/cloudflare_exporter.py` once in the
prometheus namespace and once in each API token's namespace. The pod in
prometheus reads the egress IP and holds no credential. Each other pod takes
only its token through `secretKeyRef` and reaches only `api.cloudflare.com`.
The pod in `factory-public` comes from that chart. The egress IP stays in
Prometheus and the private Discord alert. The exporter never logs it.

| API token (1Password item in `k8s-homelab`) | Secret and namespace | Read-only check |
| --- | --- | --- |
| `jomcgi-site-cloudflare`, field `api-token` | `jomcgi-site-cloudflare` in `jomcgi-site-prod` (and `jomcgi-site-dev`) | `GET /accounts/<account>/workers/scripts/jomcgi-site/deployments` |
| `factory-health-cloudflare`, field `api-token` | `factory-health-cloudflare` in `factory-public` | The same |
| `factory-cloudflare-api-token`, field `CLOUDFLARE_API_TOKEN` | `cloudflare-api-credentials` in `cfgate-system` | `GET /accounts/<account>/cfd_tunnel?per_page=1` |

A 2xx answer accepts a token and a 401 or 403 refuses it. After a check with
no answer, the exporter keeps the last answer and sets
`factory_cloudflare_credential_check_success` to 0.

Each check uses an endpoint that the token's own workload already calls, so
a refusal means that workload fails too. The jomcgi-site refresh CronJob's
release fence (`projects/jomcgi-site/data/fence.mjs`) reads the same
deployments endpoint with the same `jomcgi-site-cloudflare` Secret on every
run. The health job (`projects/factory-public/chart/files/health.py`) reads it
with `factory-health-cloudflare`. cfgate manages the tunnel with its token.
On 2026-11-20 at 07:43Z, after the IP filter fix, a direct GET of the check
endpoint with the deployed Secret answered HTTP 200 for `jomcgi-site-cloudflare`
and for the cfgate token. The prod refresh Job `jomcgi-site-refresh-manual-0749`
then passed its fence check. The health job's 08:22Z `health.json` showed
`jomcgi-site-worker` up, which needs a 2xx from the same endpoint with
`factory-health-cloudflare`.

The exporter does not test the R2 keys. The R2 mirror key can write and
delete all of bucket `factory-public`, so no pod outside the mirror CronJobs
holds it (`public_test` checks this). A refused R2 key shows through
`FactoryEgressIPChanged` and `FactoryHealthStale`: the mirror stops, so
`health.json` gets old.

| R2 key, not tested (1Password item in `k8s-homelab`) | Secret and namespace |
| --- | --- |
| `factory-r2-public-mirror` | `<mirror>-r2` of each mirror CronJob in `factory-public` |
| `r2-s3-public-read` | `jomcgi-site-r2-read` in `jomcgi-site-prod` and `jomcgi-site-dev` |
| `grimoire-migration-r2` | `grimoire-migration-r2` in `grimoire` |
| `factory-r2-offsite-backups` | The same name in `backup-mirror`, when the [mirror](platform/backup-mirror/README.md) is switched on |

For `FactoryEgressIPChanged`, allow the new address in each credential:

1. Read the address. The alert summary names it, and node-1 shows it:
   `curl -s https://api.cloudflare.com/cdn-cgi/trace | grep ^ip=`.
2. In the Cloudflare dashboard, edit the Client IP Address Filtering of each
   API token and each R2 key's token in the two tables. Allow the new
   address and remove the old one.
3. An edit keeps the token's value, so 1Password needs no change.
   `CloudflareCredentialRefused` clears at the next accepted check.
   `FactoryHealthStale` clears when the mirror copies a new `health.json`.

No expected address is stored, so there is no value to change. The
repository is public and the address is private. The rule counts the
addresses of the last hour, so it clears 1 h after the change. To end it
sooner, silence it in Alertmanager.

For `CloudflareCredentialRefused`, read the egress IP in the message. If it
is new, or `FactoryEgressIPChanged` fires, fix the IP filter as above.
Otherwise Cloudflare revoked the token, or it lost a permission. Make a
token with the same permissions and IP filter, and put it in the 1Password
item. The 1Password operator updates the Secret and restarts the exporter
(`operator.1password.io/auto-restart`). The exporter's log shows each change
of result with its HTTP status:
`kubectl -n <namespace> logs deploy/cloudflare-exporter`.

#### Node readiness and memory or PID pressure

| Alert | Fires when | Severity |
| --- | --- | --- |
| `NodeNotReady` | Ready is false or unknown for 5 min | Critical |
| `NodeRestarted` | The node started less than 30 min ago | Warning |
| `NodeMemoryPressure` | MemoryPressure is true for 5 min | Warning |
| `NodePIDPressure` | PIDPressure is true for 5 min | Warning |
| `NodeMemoryHigh` | The node working set exceeds 90% of machine memory for 30 min | Warning |
| `NodeOutOfMemory` | The kernel killed a process in the last hour because the node had no memory left | Warning |

While `NodeNotReady` fires, Alertmanager suppresses `NodeMemoryPressure`
and `NodePIDPressure` notifications for that node.

#### NodeDiskFilling, NodeDiskCritical, NodeDiskPressure and PodsUnschedulable

On 2026-11-23 the kubelet tainted node-1 for disk pressure twice (at 86% and
at about 80% by `df`). The taint stops all scheduling on the node, and 22 pods
stayed Pending for hours. Run the commands below as the node operator on the
node in the alert. `NodeDiskFilling` and `NodeDiskCritical` read the root
device from cAdvisor and divide by 0.95, so their value matches `df`. They
cannot fire while cAdvisor reports no root device, and
`NodeDiskMetricsMissing` fires then. The cluster has no node-exporter, so no
alert reads inodes or other mounts.

Find the largest directories: `du -xh --max-depth=3 / 2>/dev/null | sort -h | tail -20`.
Reading `/var/lib/rancher` needs the operator's elevated access. The usual
users, on node-1, are:

| Use | Typical size | Action |
| --- | --- | --- |
| Go build cache (`~/.cache/go-build`) | 17 GB | Cache. Remove it below |
| `/tmp/pgdata*` and `/tmp/tmp*` test directories (test Postgres) | 22 GB | Cache. Remove it below |
| `~/.cache/bazel/disk_cache` | 8.5 GB | Cache. Remove it below |
| `/tmp/claude-1000/<project>/<session>` session scratch | 22 GB | Remove it below, only for a finished session |
| Agent worktrees under `repos/homelab/.claude/worktrees` | 14 GB | Not a cache. A person decides with `git worktree list` |
| local-path volumes under `/var/lib/rancher/k3s/storage` (retired volumes, Garage, databases) | varies | Not a cache. Ask first |

Remove caches only. For each step, check that no process uses the data first.

```bash
# Go build cache: list the processes that use it. If none, remove files not
# used for 2 days. Go trims entries unused for 5 days itself, so expect little
# from this step. To empty the cache, run the second command: a running build
# then rebuilds everything it needs.
pgrep -a -f 'go (build|test|vet)|/compile|/link'
find ~/.cache/go-build -type f -mtime +2 -delete
find ~/.cache/go-build -mindepth 1 -delete

# Bazel disk cache: entries not read for 7 days. Bazel's own limit is 10 GB.
find ~/.cache/bazel/disk_cache -type f -atime +7 -delete

# Test directories: yours, older than 12 h. A tmp* name counts only when it
# holds a PG_VERSION file (a Postgres data directory). The loop skips a
# directory that a postgres process names, that has an open file (lsof prints
# a line for it), or that has a mount under it. Test databases make files read-only, so make them
# writable first.
find /tmp -maxdepth 1 -type d -user "$USER" \( -name 'pgdata*' -o -name 'tmp*' \) -mmin +720 -print0 |
  while IFS= read -r -d '' dir; do
    case "${dir##*/}" in
    tmp*) [ -n "$(find "$dir" -maxdepth 2 -name PG_VERSION -print -quit)" ] || continue ;;
    esac
    pgrep -af postgres | grep -qF -- "$dir" && { echo "postgres uses: $dir"; continue; }
    findmnt -rn -o TARGET | grep -qF -- "$dir" && { echo "mount under: $dir"; continue; }
    command -v lsof >/dev/null || { echo "no lsof, skipped: $dir"; continue; }
    [ -n "$(lsof +D "$dir" 2>/dev/null)" ] && { echo "in use: $dir"; continue; }
    chmod -R u+w "$dir" && rm -rf --one-file-system -- "$dir"
  done

# Session scratch: list the session directories (the name is a UUID) in which
# no file changed in the last 24 h. A directory's own time does not show a
# change deeper inside it, so the list uses the files. Read the list and
# confirm for each session that it has finished. That check is manual. Then
# remove the directories you confirmed.
for dir in /tmp/claude-1000/*/*/; do
  dir=${dir%/}
  [[ "${dir##*/}" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || continue
  [ -z "$(find "$dir" -type f -mmin -1440 -print -quit 2>/dev/null)" ] && echo "$dir"
done
rm -rf --one-file-system /tmp/claude-1000/<project>/<session>
```

For the one-time cutover on the scratch host, the delivery owner performs these steps.

1. Hold Claude launches and resumes and verify all UID 1000 sessions have ended.
   Hold manual general sweeps as well. If the UID 1000 user's
   `node-disk-gc@<user>.timer` is installed, record its state and stop it.
   Wait for its service and any manual general sweep to finish. A sweep
   already inside a session directory can continue deleting after cutover.
2. Confirm UID 1000 exists and run the merged `nodes/bootstrap-nodes.sh`.
   It restarts the k3s servers sequentially and stages the hourly timer and
   managed hooks on the scratch host. With other launches still held, exit
   a controlled test session and verify its UUID marker appears under
   `/var/lib/claude-scratch-gc/completed`. Resume it and verify the
   completion marker is replaced by the active marker. End the test session
   and verify all UID 1000 sessions have ended again.
3. Run `sudo -u '#1000' /usr/bin/python3 -I /usr/local/libexec/scratch-lifecycle.py --cutover`
   once and verify `/var/lib/claude-scratch-gc/legacy-cutoff` exists. Its
   timestamp admits older directories and transfers scratch cleanup to the
   hourly service.
4. Run `sudo systemctl enable --now claude-scratch-gc.timer`, restore the
   general timer to its previous state, and release the holds. Check
   `systemctl list-timers claude-scratch-gc.timer`, then check
   `journalctl -u claude-scratch-gc.service` and the removed-session,
   freed-byte and failure metrics after a run.

For rollback run `sudo systemctl disable --now claude-scratch-gc.timer`
and `sudo systemctl stop claude-scratch-gc.service`. Stop the general sweep
timer and wait for its service to finish. From a trusted pre-cutover checkout,
run `sudo install -m755 projects/home-cluster/nodes/node-disk-gc.sh /usr/local/libexec/node-disk-gc.sh`.
Remove `/var/lib/claude-scratch-gc/legacy-cutoff` and the installed
`/etc/claude-code/managed-settings.d/claude-scratch-gc.json`, then restart
the general sweep timer and verify its next run in the journal. Reverting Git
alone leaves installed files on the host. Deleted scratch stays deleted.

Then check `df -h /`. The taint clears a few minutes after usage falls below
the kubelet threshold. Pruning unused images on a node
(`k3s crictl rmi --prune`) needs the operator's elevated access.

For `PodsUnschedulable`, find the pods and the reason, and check the node taints.
The usual cause is the disk-pressure taint on a node:

```bash
export KUBECONFIG=~/.kube/factory-sessions.yaml
kubectl get pods -A --field-selector=status.phase=Pending
kubectl get events -A --field-selector reason=FailedScheduling --sort-by=.lastTimestamp | tail
kubectl get nodes -o custom-columns='NODE:.metadata.name,TAINTS:.spec.taints[*].key'
```

#### AteFilesystemFilling and AteFilesystemCritical

`/var/lib/ate` is a loop-mounted ext4 image (`/var/lib/factory-ate.ext4`)
that `nodes/cap-ate.sh` makes. `AteFilesystemFilling` fires above 85%, and
`AteFilesystemCritical` above 95%. They have no hold time and stay on for
15 min, because sandboxes fill the image in short bursts. On 2026-12-23 one
image was full six times in 31 minutes, and forks failed with
`no space left on device`. On 2026-12-03 one node stayed at 97-100% for about
12 h, and Actor suspends crashed.

On the node in the alert:

1. Read the usage and the room on the root filesystem:
   `df -h /var/lib/ate /`.
2. Find the largest directories: `du -xsh /var/lib/ate/* | sort -h`.
   `snapshots/` and `actors/` are usually the largest. Do not remove files
   there by hand: live sessions restore from them.
3. Grow the image online as root:
   `ATE_IMAGE_GIB=<n> bash projects/home-cluster/nodes/cap-ate.sh`.
   Choose `<n>` larger than the current size. The grow must leave more than
   10% of the root filesystem free, or the script stops with no change. The
   mount stays in place. A later run of the script keeps the larger image.
4. Check `df -h /var/lib/ate` again.

#### KagentSuspendTimedOut

When a suspend exceeds the controller's two-minute deadline, the Actor can
stay SUSPENDING and hold its worker slot. The session then refuses turns and
delete requests. The reaper checks every 15 seconds and deletes the assigned
worker after five minutes in SUSPENDING. If the same claim persists after
that deadline, inspect the reaper logs and pod assignment. When the reviewed
action is enabled, sign in to the
[KagentSuspendTimedOut runbook](https://factory-runbooks.jomcgi.dev/KagentSuspendTimedOut)
and select **Review locked sessions**. For the session you intend to free,
check its executor, worker namespace, pod name and UID, and creator account,
then select **Confirm revert**. Recovery deletes that worker and reverts the
session as its creator. The service log and Discord report the result.

If the action is unavailable, the node-1 fallback frees every locked session:

```bash
# 1. The locked sessions: the same quiescence claim (session and executor)
#    seen twice, 150 seconds apart. The controller allows 120 seconds for
#    a suspend. The table records no claim time.
claims() { KUBECONFIG=~/.kube/factory.yaml kubectl -n kagent-pg exec kagent-pg-1 -c postgres -- \
  psql -d kagent -At -c "select distinct s.id || ' ' || e.quiescence_executor_id
    from kagent.session s join kagent.session_task_event e using (history_id)
    where e.quiescence_pending and e.quiescence_executor_id is not null" | sort; }
FIRST=$(claims); sleep 150
SESSIONS=$(comm -12 <(echo "$FIRST") <(claims) | cut -d' ' -f1 | sort -u)
KUBECONFIG=~/.kube/factory.yaml kubectl -n kagent port-forward svc/kagent-controller 18083:8083 &
for SESSION in $SESSIONS; do
  # 2. Its worker pod: homelab-codex-* or factory-agents-* for a coder (HOME-1388),
  #    homelab-reviewer-* for a reviewer.
  POD=$(KUBECONFIG=~/.kube/factory.yaml kubectl -n ate-system exec postgres-0 -c postgres -- \
    psql -U postgres -d atepg -At -c "select substring(encode(proto, 'escape')
      from '(?:homelab|factory)-[a-z]+-[0-9a-f]{8,10}-[a-z0-9]{5}') from substrate.actors where name = 'session-$SESSION'")
  # The worker namespace and the session's creator, who reverts it.
  case "$POD" in
    homelab-codex-*|factory-agents-*) NS=factory-r-homelab SA=factory-connector ;;
    homelab-reviewer-*) NS=factory-r-homelab-review SA=factory-reviewer ;;
    *) echo "$SESSION: no worker pod found"; continue ;;
  esac
  # 3. Delete that pod and wait; the Actor crashes within seconds.
  KUBECONFIG=~/.kube/factory.yaml kubectl -n "$NS" delete pod "$POD" --wait=true
  sleep 10
  # 4. Revert the session as its creator. grpc-status 0 means done.
  TOKEN=$(KUBECONFIG=~/.kube/factory.yaml kubectl -n factory create token "$SA" \
    --audience kagent-invocation --duration 10m)
  echo "$SESSION:"
  python3 -c 'import struct,sys; s=sys.argv[1].encode(); m=b"\n"+bytes([len(s)])+s
sys.stdout.buffer.write(b"\0"+struct.pack(">I",len(m))+m)' "$SESSION" |
    curl -sS --http2-prior-knowledge -H 'Content-Type: application/grpc' -H 'TE: trailers' \
      -H "Authorization: Bearer $TOKEN" --data-binary @- -o /dev/null -D - \
      http://127.0.0.1:18083/kagent.api.v1.SessionService/RevertSession | grep -i grpc-status
done
kill %1
```

Run it again until step 1 finds no session. Revert before the connector
sends to the session again. A connector recovery hold left by a send to the
crashed session needs `connector recovery confirm-fenced`.

Wedged sessions heal themselves (HOME-1536) once a claim is older than 10 min:

| Actor state | Who acts | Action |
| --- | --- | --- |
| CRASHED | Creator's runbook owner | Revert as the session's creator, up to 3 tries 5 and 10 min apart |
| SUSPENDED | Creator's runbook owner | Revert as the session's creator: kagent finishes the claim with the Actor's snapshot ([kagent#19](https://github.com/jomcgi-org/kagent/pull/19)). Count `cleared_stale` when the claim leaves a fresh `cnpg_quiescence_pending` sample, or try again on the CRASHED schedule |
| RUNNING | Runbook front (`autoConfirm`, every 30 s) | Confirm the runbook action as user `healer`: the creator authorizes, the front deletes the worker, the creator reverts, Discord gets the audit |
| SUSPENDING | Reaper | Delete the worker after 5 min; the Actor is then CRASHED |

A RUNNING Actor under a claim had a suspend that failed before Substrate
took the actor lease. kagent never retries it. On 2026-12-04 at 22:25Z,
`postgres.ate-system.svc` did not resolve, and 7 sessions stayed wedged for
8 h. The journal admission policy (`runbook-recovery-journal`) lets only the
front confirm, so the front, not the creator, submits these. Each creator
has one journal slot, so the front submits one session per creator at a
time. `factory_runbook_heal_total{outcome}` counts the creator's reverted,
cleared_stale, failed, skipped and gave_up.

A SUSPENDED Actor under a claim had a suspend that took effect in Substrate
after kagent stopped waiting for it. The worker keeps a claim whose outcome it
does not know, and never retries it. On 2026-12-05 one such claim wedged a
session for about 11 h after the 12-04 DNS outage (HOME-1842). A kagent
controller older than kagent#19 returns READY and leaves the claim, so each
try counts `failed` until `gave_up`.
`KagentSessionsWedged` fires when a claim stays for more than 50 min, past
that schedule: self-healing gave up or is down. The summary gives the count. It uses the same claims as step 1
(`cnpg_quiescence_pending` from kagent-pg). `AteActorSuspendFailed` fires
when the Substrate API server counts a failed suspend. Neither depends on the
120-second deadline, so they also catch a suspend that crashed. The
ate-api-server log then shows `workflow failed at step CallAteletSuspend:
actor ... crashed`, often because `/var/lib/ate` is full
(`AteFilesystemCritical`). Free space first, or new suspends fail again.

A crashed suspend leaves no SUSPENDING Actor. `RevertSession` alone clears
its claim, with no worker pod delete: run only step 4 for each session from
step 1. Delete the worker pod (steps 2 and 3) only for an Actor that stays
SUSPENDING or RUNNING. `RevertSession` returns a RUNNING session unchanged.
For a SUSPENDED Actor, step 4 alone finishes the claim (kagent#19).

### Measure recovery after a busy coder pod disappears

For the HOME-320 live drill, use a designated coder run after the reaper and
connector revisions under test have rolled out. In a psql session on
`factory_connector`, set `run_id` to that run and capture its busy attempt.
The following query also pins the pod UID and session for the measurement.

```sql
SELECT a.id AS old_attempt, a.context_id AS old_session, f.uid AS pod_uid,
       f.pod AS pod_name
FROM delivery_attempt a JOIN scoped_worker_fence f ON f.attempt_id = a.id
WHERE a.run_id = :'run_id' AND a.state = 'accepted' AND a.tool_running
  AND f.namespace = 'factory-r-homelab' AND f.gone_at IS NULL
  AND f.session_id = a.context_id
\gset
\echo :pod_name :pod_uid :old_attempt :old_session
SELECT clock_timestamp() AS drill_start \gset
```

Delete the recorded coder pod on the factory cluster with its UID as the
delete precondition. Leave recovery to the reaper and connector. In the same
psql session, poll the query below until the replacement appears. Starting
the clock before deletion and stopping it on observation gives an upper bound
on the time to an accepted retry.

```sql
SELECT f.uid, f.gone_at, a.id AS new_attempt, a.context_id AS new_session,
       clock_timestamp() - :'drill_start'::timestamptz AS elapsed,
       EXISTS (SELECT FROM recovery_hold WHERE target_attempt_id = f.attempt_id) AS had_hold
FROM scoped_worker_fence f JOIN delivery_attempt old ON old.id = f.attempt_id
JOIN delivery_attempt a ON a.run_id = old.run_id AND a.seq = old.seq + 1
WHERE old.run_id = :'run_id' AND old.error_class = 'abandoned'
  AND f.attempt_id = :'old_attempt' AND f.uid = :'pod_uid' AND f.gone_at IS NOT NULL
  AND a.id > f.attempt_id AND a.context_id <> :'old_session' AND a.task_id IS NOT NULL
ORDER BY a.id LIMIT 1;
```

Record the deployed revision, run ID, old attempt, deletion time and first
result row in the PR. The drill passes with a fresh session, elapsed time at
most five minutes and `had_hold = false`. If the deadline passes with no row,
record that outcome before using the manual recovery procedure.

## itsaplan

itsaplan (`projects/factory/ARCHITECTURE.md`, "itsaplan") serves
factory-plan.jomcgi.dev. Its break-glass admin signs in there with email
and password after the edge's Authentik sign-in, for when itsaplan's own OIDC
client fails; invite people from it before their first OIDC sign-in, since
registration is invite-only. The browser calls the api on the public origin,
so the UI does not work over a port-forward; the api does, for scripts.

```bash
KUBECONFIG=~/.kube/factory.yaml kubectl -n factory get secret factory-itsaplan-admin \
  -o jsonpath='{.data.password}' | base64 -d
```

If those keys are lost while the database has accounts, settings or stored
secrets, `factory-itsaplan-secret-init` fails the sync with `REFUSING to
generate` rather than replace them. It counts the rows read-only with the api
image's psql before it writes anything. Recover in this order:

1. While the api still runs, its pods hold the keys in their environment.
   Copy them back into the Secret and sync again:

   ```bash
   KUBECONFIG=~/.kube/factory.yaml kubectl -n factory exec deploy/factory-itsaplan-api -c api -- \
     printenv BETTER_AUTH_SECRET APP_ENCRYPTION_KEY
   ```

2. Otherwise restore the old values from wherever a copy survives (1Password
   once it holds them, or an etcd snapshot), and sync again.
3. With no copy left, accept the loss and sync again:

   ```bash
   KUBECONFIG=~/.kube/factory.yaml kubectl -n factory annotate secret factory-itsaplan \
     factory.jomcgi.dev/regenerate-itsaplan-keys=true
   ```

   secret-init then deletes every `app_secret` row (the OIDC, Google, mail,
   SCIM and bot settings, all encrypted with the lost key; itsaplan decrypts
   the stored OIDC settings before it accepts new ones, so they cannot simply
   be overwritten), generates new keys, removes the annotation and restarts
   the api and worker, whose running pods would otherwise keep using the old
   keys. The keys' generation ID is stored on the Secret with them and set on
   both pod templates on every run, so a restart interrupted by a failure
   completes when secret-init runs again: its container retries, and
   otherwise the Job reruns at the first chart upgrade. The bootstrap then writes the OIDC settings afresh through the new
   pods. Every session ends, so people sign in again. Anything else encrypted
   with the old key stays unreadable until it is entered again in the app:
   mail, Google, SCIM and bot settings, workspace SCIM tokens, Git
   connections, integration credentials and agent invocation secrets. An
   annotation secret-init finds when no keys are missing is removed unused.

## Codex login

The broker holds the factory's one Codex grant
(`factory/factory-broker-grant-codex-primary`), filled by its own device
login. Operators call its admin port as `factory/factory-operator`, which no
Pod may run as:

```bash
export KUBECONFIG=~/.kube/factory.yaml
kubectl -n factory port-forward deploy/factory-broker 8081:8081 &
sleep 2
TOKEN=$(kubectl -n factory create token factory-operator --audience factory-broker --duration 10m)
# Prints verification_url and user_code: open the URL, sign in to the
# ChatGPT account the factory uses, and enter the code.
curl -s -X POST -H "Authorization: Bearer $TOKEN" localhost:8081/admin/codex/login
# login "granted" and grant_state "present" once approved.
curl -s -H "Authorization: Bearer $TOKEN" localhost:8081/admin/codex/login
# Force a refresh, e.g. to check the grant after an account change.
curl -s -X POST -H "Authorization: Bearer $TOKEN" localhost:8081/admin/codex/refresh
kill %1
```

The broker waits up to 16 minutes for approval, longer than the token lives:
mint a new token if a status call returns 401. The login state is held in
memory, so a broker restart resets it to `none`; a stored grant survives in
its Secret. The ChatGPT account needs device-code sign-in for Codex enabled
in its security settings.

## Connector

The connector ([architecture](../factory/connector/ARCHITECTURE.md)) runs as
`factory/factory-connector` once the deploy values set `connector.enabled`.
Until itsaplan's bootstrap has written the agents' keys, it reports ready and
logs `waiting for itsaplan API keys`. Turning it on also sets
`kagent.config.server.auth.serviceAccount.authority`. Never change that value
afterwards: kagent identifies the connector by it, and a changed principal
loses every session. Delivery (pull requests, review rounds and the merge
queue) starts with `broker.githubApp.enabled`.

Operators stop delivery for an issue, or clear a credential or quota block
after fixing the grant, from the connector's own pod:

```bash
KUBECONFIG=~/.kube/factory.yaml kubectl -n factory exec deploy/factory-connector -- \
  connector cancel HOME-7 --by "$USER"
KUBECONFIG=~/.kube/factory.yaml kubectl -n factory exec deploy/factory-connector -- \
  connector unblock kagent:factory-r-homelab/homelab-codex
```

## Reviewer

Include the binding namespace in kagent RBAC and in Substrate’s credential provider policies. Render and sync a changed Substrate policy before enabling the reviewer. Install App `jomcgi-factory-review` (5758326) on the bound
repository and populate `k8s-homelab/factory-review-gh-app` with `app-id`,
`installation-id` and `private-key`. Its PR comment
(`reviewer.commentAuthor`) needs the App's Issues read and write permission,
accepted on the installation; without it, comment writes fail and the check
is unaffected. The broker alone mounts those keys.
Set `reviewer.bindings.homelab.requiredChecks` to the required CI identities,
currently `[{name: pr-checks, statusCreator: "buildbuddy-io[bot]"}]`.
The default `enqueueAuthors: [jomcgi]` lets the reviewer enqueue Joe's
passing PRs; the connector still enqueues the factory's PRs.
The enable PR needs Joe's approval of its exact head. The connector's
`reviewerCheck` switch and the ruleset requiring `factory review` are
separate changes.

On a PR's current head, open Checks and select `factory review` from the
reviewer App. It starts in progress and completes with findings or success;
a human gate waits for Joe's approval on that head. The reviewer's comment
on the PR's conversation shows the same verdict and findings, updated in
place. On the session host, read reviewer logs with the sessions kubeconfig:

```bash
KUBECONFIG=~/.kube/factory-sessions.yaml kubectl -n factory logs deploy/factory-reviewer --tail=100
```

Disable through a deploy-values PR setting `reviewer.enabled: false`.
ArgoCD removes the service and its network grants; the ServiceAccount and
review namespaces remain kept to preserve identity and state. Existing
checks stay on GitHub, and disabling does not cancel a running kagent task.
If a later ruleset requires the check, new heads stay blocked until review
is restored. Preserve that gate. Never scale the Deployment above one
replica: two instances review every head twice.

## Removing a child Application

Remove the child's entry from `platform/kustomization.yaml`, merge the change,
and wait for the factory Application to sync that revision. The child stays
in Argo CD because it has `Prune=false,Delete=false`. Review its managed
resources before manually deleting it with `kubectl -n argocd delete application <name>`.
Its resources finalizer cascades deletion to managed resources, except those
protected by `Delete=false`, including the two Home Assistant volume claims.
