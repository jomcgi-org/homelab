---
title: Inside the homelab and autonomous software factory
date: 2026-12-09
tags: homelab, kubernetes, factory, security
public: true
summary: Three k3s machines at home run my personal apps and a software factory that writes, reviews, and deploys changes to the cluster itself.
---

Routine tickets move from my backlog to a merged pull request and an ArgoCD rollout without me opening an editor.

## Edge and storage

Nothing listens on a home IP. An outbound Cloudflare tunnel connects to one Envoy Gateway where Authentik OIDC protects routes by default. Any route without sign-in, such as `scotland-mcp` or the GitHub webhook, is an explicit exception in Git.

Public pages on `jomcgi.dev` serve from static snapshots on Cloudflare R2. Home power or internet outages pause live cluster apps until the tunnel reconnects, while the public site stays up.

![One outbound tunnel fronts the cluster; jomcgi.dev serves straight from R2](figures/homelab-edge-topology.svg)

| Key | Part |
| --- | --- |
| 1 | Cloudflare terminates TLS, serves `jomcgi.dev` from R2 snapshots, and forwards live cluster traffic over one outbound tunnel. |
| 2 | Envoy Gateway applies Authentik OIDC by default, and an admission policy stops routes from bypassing sign-in. |
| 3 | Three k3s servers run embedded etcd and Cilium over WireGuard. One is my workstation; two run sandboxed agent workers. |
| 4 | Four CloudNativePG clusters hold relational state, and two Garage S3 clusters split durable backups from agent snapshots. |

On December 3, replicated agent snapshots in Garage (about 21 MB/s) collided with a Postgres replica catch-up on my workstation. The NVMe saturated and stalled the kubelet. Lost worker snapshots are cheap because the connector just starts a fresh session, while database WAL is durable. I split Garage into two clusters: durable backups stay at RF=2, and ephemeral snapshots run at RF=1 on the two agent nodes.

## How a change ships

Tickets land in `itsaplan` from `/decide` cards, Discord messages to Bosun, scheduled maintenance planners, or my own notes. Separate bots write code, push branches, review diffs, and deploy releases.

![Separate identities code, push, review, and deploy each change](figures/homelab-factory-loop.svg)

| Key | Part |
| --- | --- |
| 1 | `itsaplan` holds the backlog; `factory-connector` claims up to 30 concurrent issues. |
| 2 | Workers (`1-32` pods) run Codex (`gpt-6.2-astra`) inside gVisor sandboxes with placeholder tokens. |
| 3 | `push-guard` checks the `factory/` branch prefix, scans blobs, and forwards pushes with `--force-with-lease`. |
| 4 | Up to 12 Codex reviewers (`gpt-6.2-sol`) run under a second GitHub App with read-only git access, alongside Bazel builds on BuildBuddy. |
| 5 | Merged commits build images and roll out through ArgoCD. Only merged changes write `code` lessons into Hindsight memory. |

Over 26 hours in November, the reviewer made 71% of my Codex calls (4,424 against 1,755 for coders) because every push triggered a full re-review. Turning on `reuseUnchangedTree` kept prior verdicts when a new head had the same tree. Adding Postgres `NOTIFY` wakeups to the webhook receiver trimmed polling, with a 10-minute reconcile poll as backup.

Coders used to write lessons straight into shared memory, which risked poisoning future runs with fixes from abandoned branches. Now `factory-connector` writes `code` lessons only after merge, while a coder's own `retain` tool stays capped at 10 calls an hour. When a run hits a hold, Arbiter (zero write tokens) clears routine scope splits and sends policy questions to `/decide`.

## Sandboxes without secrets

Coding agents run as untrusted code. Real tokens stay outside the sandbox, and no bot can approve edits to its own rules.

![Agents never hold real tokens and cannot approve their own policy files](figures/homelab-sandbox-walls.svg)

| Key | Part |
| --- | --- |
| 1 | Each coder pod runs under gVisor (`runsc`) with default-deny networking, read-only cluster tools, and fake tokens. |
| 2 | Outside the pod, `atenet-egress` injects real tokens on allowlisted routes, Betterleaks scans selected routes (such as Hindsight and Bosun's browser) fail-closed, and `push-guard` gates every Git push. |
| 3 | The reviewer holds its own GitHub App key in a separate namespace. Changes to review rules, CI scripts, or broker configs require an exact-head approval from me. |

Concurrency bugs get checked with TLA+ models tied to Go code. `pool_sweep.tla` caught a stale snapshot race in an `egress-scan` child pool that deleted a child still serving a request, failing `NoLostChild` in three steps. The tier was already off after a November 24 run, so the fix landed before any re-enable. Replay tests run TLA+ traces straight against Go, and two sibling models caught a Postgres lock leak (`reaper_lease.tla`) and duplicate coder runs (`work_item_writer.tla`) the same way.

## Live surfaces

- [Factory storyboard](/factory): sanitized timelines exported every five minutes.
- [Scotland MCP](https://scotland-mcp.jomcgi.dev): stateless mountain weather, daylight, and aurora API backed by R2 snapshots.
- `grimoire.jomcgi.dev`: friends-only D&D campaign manager behind Authentik.
