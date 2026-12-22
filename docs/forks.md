# Upstream forks

This repository carries three temporary forks (`gvisor`, `substrate`, and `kagent`) to run stateful agents, single-use native FaaS, and ephemeral tool sandboxes on one Kubernetes gVisor stack. Every fork has an exit criterion to return to upstream.

## Why these forks exist

Running separate stacks for stateful agents (gVisor) and bursty single-use workloads (Firecracker) duplicates node pools, host daemons, and isolation reviews. Firecracker also requires bare-metal or nested-virtualization KVM nodes and reserves a guest kernel and page cache for every warm slot.

We want one gVisor platform on standard nodes for three workloads:

1. **Stateful agent sessions** on Systrap with checkpoint/restore and scale-to-zero worker pools.
2. **FaaS for heavy or legacy native CLIs on untrusted inputs.** Cold startup and config parsing take 1 to 2+ seconds per invocation. On Firecracker, hiding that latency requires a warm pool of full microVMs.
3. **General-purpose agent tool sandboxing.** V8 and Wasm isolates (`workerd`, Hyperlight) fit narrow JS or Wasm plugins. Many agent tools need normal Linux userspace (unmodified native binaries, Python CLIs, subprocesses) in a fresh sandbox per call with mediated egress.

```mermaid
flowchart LR
  subgraph K["kagent fork"]
    S["Stateful agents<br/>idleSuspendDelay + narrow MCP tools"]
  end
  subgraph Sub["Agent Substrate fork"]
    Pool["WorkerPool<br/>seed reconciler + fork scheduling"]
    GW["Egress gateway<br/>policy + credential injection"]
  end
  subgraph GV["gVisor fork (forkd, KVM)"]
    Seed["1 initialized seed<br/>1-2s init/parse paid once"] -->|"~25ms CoW fork"| C1["Offline FaaS child<br/>FORK_EGRESS_NONE"]
    Seed -->|"~25ms CoW fork"| C2["Tool-call child<br/>FORK_EGRESS_GATEWAY"]
  end
  S --> Pool
  Pool --> Seed
  C2 --> GW
```

## Fork inventory

| Fork | Live pin | Pin file | What changed | Exit criterion |
| --- | --- | --- | --- | --- |
| [jomcgi-org/gvisor](https://github.com/jomcgi-org/gvisor/tree/fork/seed-slice1) | `fork/seed-slice1` (`0ecbc03b2`) | `projects/home-cluster/platform/substrate/gvisor-fork/sandboxconfig-gvisor-fork.yaml` | Carries the 8 commits of [gvisor/gvisor#17869](https://github.com/gvisor/gvisor/pull/17869) by Tianyu Zhou (template fork on KVM and SlimVM, Go runtime patch, clock and random-state reseed). Upstream closed the PR without merging it on 2026-11-23. Added `forkd` supervisor daemon, delegated cgroup limits (`memory.max`, `pids.max`, `cpu.max`), per-child IPC/mount/net/PID/UTS namespaces, per-child `boot_id` and scratch FDs, `AF_UNIX`-only sockets before checkpoint (plus opt-in `allow_loopback_sockets` and `lo` route preservation for warm JVM/Bazel seeds), `MADV_DONTNEED` seccomp allowlist for private-anonymous memory files, `StartForked`-only control socket before seccomp, capability/FD drops, and disk-backed writable rootfs overlays with a size quota. | Upstream [gvisor/gvisor#17850](https://github.com/gvisor/gvisor/issues/17850) lands with **Systrap** support, copy-on-write child memory and child isolation parity. |
| [jomcgi-org/substrate](https://github.com/jomcgi-org/substrate/tree/fork/seed-slice1) | `fork/seed-slice1` (`78f4530f5f4b`, `#2`) | `projects/home-cluster/platform/substrate/render-upstream.sh` | Added `FORK_MODE_SEED_AND_FORK` templates behind `ForkSeed`, seed reconciler and seed-aware scheduling, exit reaping, `FORK_EGRESS_NONE` and `FORK_EGRESS_GATEWAY` (per-child `EgressPolicy` via the egress gateway), goferless EROFS builds without inline data, `platform: kvm` WorkerPools, P-384 CA pools, the RS256 key size option and the worker certificate key type flag (`#1`), P-384 leaf keys for pod identity, actor egress credentials and egress MITM (`#2`), read-only `systemInfo` `trustBundle` volumes and `/etc/resolv.conf` + `/etc/hosts` EROFS overlay on fork templates, parent-inherited allowlisted MCP egress + parent JWT identity (`HOME-925`), `ATE_FORK_ROOT_OVERLAY_BYTES` disk-backed writable rootfs overlay sizing, `ATE_FORK_ALLOW_LOOPBACK=1` opt-in loopback socket allowance on fork seeds, and `atelet` orphan seed GC plus reboot/failure seed cleanup. | Upstream fork support lands in Agent Substrate on top of upstream gVisor Systrap fork, removing the KVM-only pool requirement. |
| [jomcgi-org/kagent](https://github.com/jomcgi-org/kagent/tree/jomcgi/codex-6.2) | `jomcgi/codex-6.2` (`004cfdd39039`, `#19`) | `projects/factory/deploy/values.yaml` | Bumped Codex to `0.169.1`, carried `kagent-dev/kagent#3653` (2 min `SuspendActor` timeout), added `Harness.spec.idleSuspendDelay` (`#3`), added the Hermes runner with narrow MCP tools, Anthropic server tools, and MCP memory sync (`#1`, `#2`, `#4` to `#6`, `#8` to `#13`), added the controller trace relay for Codex harness spans (`#14`), bumped Claude Code to `2.1.329` (`#16`), quoted a failed Claude result in the harness exit error (`#17`), stored task artifacts one row per position (`#18`), and let `RevertSession` end the held claims of a SUSPENDED Actor (`#19`). | Upstream releases include the Codex and Claude Code bumps, `#3653`, `idleSuspendDelay`, and pluggable harness or tool configuration. |

In the 2026-12-01 gVisor RFC discussion, a maintainer suggested [keeping a warm pool of sandboxes restored from a common checkpoint](https://github.com/gvisor/gvisor/issues/17850#issuecomment-7321857167). Two contributors reported Systrap fork prototypes. [One described recreating stubs and copying seed memory](https://github.com/gvisor/gvisor/issues/17850#issuecomment-7310306440). [The other compared fork and cold-start latency across process counts, thread counts and memory access patterns](https://github.com/gvisor/gvisor/issues/17850#issuecomment-7311916802).

## What the forks unlocked

- **Amortized cold start and density:** On a native CLI workload with 1,586 pre-parsed rules, one shared seed (358 MB PSS, 1.9 to 2.4 s init) forked children in 25 ms (`Fork()`). Each child used **3.5 MB** waiting and **30 to 37 MB** active private memory. One 2 GiB worker pod held a seed plus 8 children with a 592 MiB peak RSS over 9 hours (`projects/home-cluster/platform/substrate/gvisor-fork/kvm-pool.yaml`).
- **Zero binary patches:** A small `LD_PRELOAD` shim (`projects/home-cluster/platform/substrate/gvisor-fork/engine/forksrv-shim.c`) pauses an unmodified CLI at target open, triggers `/proc/gvisor/checkpoint`, and feeds each request body in the forked child.
- **Per-child mediated egress:** Forked children run offline (`FORK_EGRESS_NONE`) or through the credential-injecting egress gateway (`FORK_EGRESS_GATEWAY`) with a per-child `EgressPolicy` (`projects/home-cluster/platform/substrate/gvisor-fork/x5/`). Seeds and children hold zero real credentials.
- **Live isolation checks:** Cluster gate runs (`projects/home-cluster/README.md`, "Gate results" and "Gate pool run") checked `Seccomp: 2`, `CapEff: 0`, `NoNewPrivs: 1`, per-child namespaces, and zero shared writable mappings with host KSM off. They also checked FD isolation via `kcmp(KCMP_FILE)` (only `/dev/null` and read-only `rootfs.erofs` shared), cgroup OOM/log/lifetime kills, and a 1,000-fork storm with zero host leaks.
- **Lower stateful idle cost:** Pairing `idleSuspendDelay` with HPA scale-to-zero (`HPAScaleToZero`) avoids 14.7 to 16.6 s harness restarts during active chats. It also reclaims about 12 GiB of idle worker memory when pools sit empty (`projects/factory/ARCHITECTURE.md`).

## Known limits and upstream plan

Known gaps tracked so these forks stay temporary:

- **KVM requirement:** The gVisor fork still runs on KVM (`kvm-pool.yaml`, `CAP_SYS_ADMIN`). Upstream Systrap support in [gvisor/gvisor#17850](https://github.com/gvisor/gvisor/issues/17850) removes nested virtualization and dedicated KVM pools.
- **Child memory on Systrap:** An active child's 30 to 37 MB is 8 to 10% of the 358 MB seed. A Systrap prototype in the upstream thread copies the seed memfd at about 0.25 ms per MiB ([comment](https://github.com/gvisor/gvisor/issues/17850#issuecomment-7310306440)). At that rate, each child of this seed costs about 90 ms and 358 MB. The measured density needs copy-on-write child memory on Systrap.
- **Shared seed state:** Siblings share the seed's ASLR layout, stack canaries, `AT_RANDOM`, and user and cgroup namespaces. Shared seed pages charge to the seed cgroup while child `memory.max` covers private pages only.
- **Substrate tenancy limits:** A worker pins one atespace per process, and router ingress checks SPIFFE IDs cluster-wide rather than per atespace. Cilium also requires `socketLB.hostNamespaceOnly: true`.

Plan to return to upstream:

1. Keep service callers behind backend-agnostic HTTP contracts so Firecracker and gVisor remain swappable at the service boundary.
2. Contribute to and test upstream [gvisor/gvisor#17850](https://github.com/gvisor/gvisor/issues/17850), including Systrap support, child isolation hardening, per-child netns attachment, and multi-level seeds.
3. Retire `jomcgi-org/gvisor` once upstream Systrap fork ships, upstream the Substrate fork changes and kagent patches, and remove the KVM worker pool.
