---
title: Inside the homelab and autonomous software factory
date: 2026-12-09
tags: homelab, kubernetes, factory, security
public: true
summary: How three k3s nodes at home run a software factory in zero-secret sandboxes that writes, reviews, verifies, and deploys changes to the cluster itself.
---

Three k3s servers at home run my personal apps and a software factory that writes, reviews, merges, and deploys changes to the cluster itself. Routine tickets move from my issue board to a merged pull request and an ArgoCD rollout without me opening an editor.

## Three nodes behind one gateway

The cluster runs three k3s servers with embedded etcd and six-hour local snapshots (20 retained per node). One machine is my workstation; the other two carry the `factory.jomcgi.dev/agents` label for sandboxed agent workers. ArgoCD reconciles the platform through an App-of-Apps tree. Cilium enforces default-deny pod networking and encrypts node-to-node traffic over WireGuard.

Nothing listens on a public home IP address. An outbound `cloudflared` tunnel connects to one Envoy Gateway. Authentik OIDC protects routes at the gateway by default, with a permanent sentinel route keeping OAuth2 active across rollouts. An `edge-admission` `ValidatingAdmissionPolicy` blocks arbitrary routes from bypassing authentication. Routes without sign-in are explicit decisions in Git, such as public `scotland-mcp` and the HMAC-verified GitHub webhook. Friends-only and household apps keep gateway sign-in with their own Authentik groups.

![One outbound tunnel and Envoy Gateway front cluster services; jomcgi.dev serves from R2](figures/homelab-edge-topology.svg)

| Key | Part |
| --- | --- |
| 1 | Cloudflare Edge terminates TLS, serves static assets for `jomcgi.dev` from R2 snapshots, and forwards live cluster traffic over an outbound tunnel. |
| 2 | Envoy Gateway acts as a single choke point. Authentik OIDC applies by default, and `edge-admission` enforces explicit route policy. |
| 3 | Cluster workloads split across the factory control plane and operator tools, friends-only `grimoire`, and rate-limited public `scotland-mcp`. |
| 4 | Four CloudNativePG clusters store relational state (`factory-db`, `kagent-pg`, `authentik-pg`, `grimoire`), alongside a fifth Postgres instance for Substrate in `ate-system`. Two Garage S3 clusters separate durable WAL and artifacts from ephemeral agent snapshots. |
| 5 | `factory-public` mirrors sanitized JSON snapshots from Garage to Cloudflare R2 so public traffic never touches home hardware. |

Credentials stay out of workload manifests. 1Password Operator and External Secrets Operator sync and mint short-lived credentials into `factory-credentials`, a podless namespace enforced by `ValidatingAdmissionPolicy`. Telemetry splits across Prometheus, Grafana, Honeycomb traces, and Discord alert relays.

### Splitting Garage after NVMe saturation

On December 3, Garage's second copy of snapshot writes (about 21 MB/s) collided with a CloudNativePG replica catch-up on the workstation node. The NVMe saturated and stalled the kubelet.

A lost worker snapshot is cheap because the connector starts a fresh session. Database WAL and backups are durable state. Because Garage sets its replication factor per cluster, I split it into two clusters:

- **Main Garage (RF=2):** runs in `consistent` mode (write quorum 2, read quorum 1, `metadata_fsync = true`) for database WAL, backups, and durable objects.
- **Snapshots Garage (RF=1):** runs only on the two dedicated agent nodes with 24 to 48 hour expiry for worker snapshots.

Follow-up work (`HOME-1516`) restored `atelet` on all three nodes so `DeleteActor` cleans up actors across the full cluster.

## How a ticket ships itself

Work enters `itsaplan` through four doors:

1. One-click, revision-bound `/decide` cards on `factory.jomcgi.dev`.
2. Discord requests where I tag Bosun, `bosun-requests` records the ask, and `factory-connector` files the `HOME` ticket.
3. Seven recurring planner schedules (`triage` hourly, `delivery-health`, `trust-drift`, `documentation-drift`, `delivery-metrics`, `state-machines`, and weekly `fable`), plus a 15-minute INTSEC triage.
4. Direct tickets I file, or sanitized feedback triaged from Grimoire's private in-app inbox.

Separate identities write, review, merge, and verify each change.

![Separate identities plan, code, review, build, and deploy each change](figures/homelab-factory-loop.svg)

| Key | Part |
| --- | --- |
| 1 | `itsaplan` holds the `HOME` backlog. `factory-connector` claims up to 30 concurrent issues and dispatches work through `kagent`. |
| 2 | Autoscaling Agent Substrate worker pools (`1-32` pods) run Codex CLI inside gVisor sandboxes with placeholder credentials. |
| 3 | `push-guard` intercepts every Git push, enforces the `factory/` branch prefix, scans blobs for source fingerprints, and forwards verified pushes with `--force-with-lease`. |
| 4 | `factory-connector` opens the pull request as `jomcgi-factory[bot]`. Signed GitHub webhooks feed `github-receiver`, which writes state to `factory-db` and fires Postgres `NOTIFY` alongside a 10-minute reconcile poll. |
| 5 | Up to 12 concurrent Codex reviewers (`gpt-6.2-sol`) post the `factory review` check under `jomcgi-factory-review[bot]`, a separate GitHub App whose agent sessions receive a read-only git token. In parallel, BuildBuddy runs `pr-checks` with Bazel and builds non-root amd64 apko images. |
| 6 | After the GitHub merge queue lands the commit, CI publishes charts and images and ArgoCD reconciles the cluster. `factory-connector` records 72-hour ArgoCD-verified `fix_verdicts` for fixes filed by the `delivery-metrics` planner, and `factory-storyboard` exports sanitized timelines to `/factory` every five minutes. |
| 7 | `factory-connector` retains `code` lessons into Hindsight only after merge (`trust:merged`). A coder's own `retain` tool stays capped at 10 calls an hour and tagged `trust:agent`. |
| 8 | When a coder hits a hold, Arbiter (zero write tokens) resolves mechanical scope holds automatically and routes security, human-gate, and `INVARIANTS.yaml` decisions to my `/decide` queue. |

A CPU-only `Timestral 5M` model (`capacity-forecast`) publishes p90 memory curves for reviewers, coders, and Hindsight to Grafana.

### The reviewer made 71 percent of Codex calls

Over 26 hours on November 21 and 22, the reviewer made 71 percent of Codex calls (4,424 against 1,755 for coders) because every new head triggered a full `xhigh` review.

I enabled `reuseUnchangedTree`, which keeps the last review when a new head has the same tree and review inputs. Separately, `github-receiver` added Postgres `NOTIFY` wakeups on December 3 (`HOME-1096`) to trim GitHub GraphQL polling, while a 10-minute full poll still repairs missed deliveries. The reviewer moved to Claude Opus 5.5 on December 7 and returned to Codex `gpt-6.2-sol` on December 9 to balance subscription quota.

### Merge-gated code lessons and Arbiter holds

Letting coders write unverified `code` lessons into shared memory risked poisoning future turns with fixes from abandoned branches. `code` lessons now enter Hindsight only after merge (`trust:merged`), written by `factory-connector`, while a coder's own `retain` stays capped at 10 calls an hour and tagged `trust:agent`.

Mechanical scope holds used to pile up in my inbox. Arbiter sits in front with zero write tokens to clear routine scope splits, while security and `INVARIANTS.yaml` boundaries still pause for my approval.

## Sandboxes without secrets

Every coding agent runs as untrusted code behind three concrete walls.

![Three walls keep untrusted agent code away from secrets and policy files](figures/homelab-sandbox-walls.svg)

| Key | Part |
| --- | --- |
| 1 | Each coder pod runs under `runtimeClassName: gvisor` (`runsc`) with default-deny Cilium policies, read-only cluster MCP tools, capped `trust:agent` memory writes, and placeholder credentials such as `Authorization: Basic factory-placeholder`. |
| 2 | Outside the sandbox, `atenet-egress` injects real tokens from `factory-broker` only on allowlisted routes. `egress-scan` runs Betterleaks as an Envoy `ext_authz` filter with `failureMode: deny` on selected routes, such as Hindsight and Bosun's browser. Git pushes route through `push-guard` for `factory/` prefix checks, blob scanning, and `--force-with-lease`. |
| 3 | A separate `factory-review-broker` deployment in its own namespace holds the reviewer GitHub App key. `DefaultHumanGatePaths` covers `REVIEW.md`, `CODEOWNERS`, `reviewer/config/**`, `verdict.go`, `gate.go`, `broker/config/**`, `chart/gate/**`, CI scripts, and `AGENTS.md`. Any change to those paths requires an exact-head `APPROVED` review from `jomcgi`, locked by `chart/gate` and unit-tested by `verdict_boundary_test.go`. |

### Finding concurrency races with TLA+

Earlier STPA hazard analysis retired alongside my old GKE hub. Formal assurance now lives in TLA+ specifications tied directly to Go code.

`pool_sweep.tla` (`HOME-1457`) models the `engine-gate` child pool designed for a second `egress-scan` tier (that tier has been off since November 24). TLC and `everystate` caught a stale `List` snapshot race before `Handout` that deleted a child still serving a request. It violated `NoLostChild` in three steps and `NoFreshChildDoomed` in seven.

Four controls keep models and Go code aligned:

- `TestPoolSweepModelReplay` replays the TLA+ traces directly against the Go implementation.
- `tla-manifest.lock.json` stores `source-v1` hashes of the mapped Go functions so Go and TLA+ cannot drift silently.
- A daily CronJob explores 26.8 million states across the suite.
- The reviewer runs a `model-verifier` sidecar on pull requests touching specs.

Two sibling models caught bugs the same way: `reaper_lease.tla` found a Postgres advisory lock leak in three steps, and `work_item_writer.tla` caught a `late_send` race that spawned duplicate coder runs.

## Public apps without home traffic spikes

Public pages and personal tools share the same cluster while keeping traffic spikes off home bandwidth.

- **Static edge on R2 (`jomcgi.dev`):** six `hikes` CronJobs and the five-minute `factory-storyboard` job write versioned JSON to Garage. `factory-public` mirrors those artifacts to Cloudflare R2. Every 30 minutes, `jomcgi-site` builds an assets-only Cloudflare Worker from those snapshots, and a headless Chromium `site-check` Job audits the build before promotion.
- **Public stateless API (`scotland-mcp.jomcgi.dev`):** a stateless Go REST and Streamable HTTP MCP server exposes `plan`, `check`, `light`, `aurora`, and `outlook` from R2 snapshots. Envoy enforces 120 requests per minute per IP plus a shared 12,000 requests per minute bucket for Anthropic's assistant egress CIDRs so Claude users do not throttle each other.
- **Friends-only app (`grimoire.jomcgi.dev`):** a D&D campaign manager sits behind Authentik OIDC (`grimoire-friends`), backed by CloudNativePG Postgres 18 with `pgvector` and Garage. Friends file in-app feedback to a private Postgres inbox, and I triage sanitized text into the `HOME` backlog so friend names and campaign plots stay off the public storyboard.

## What runs where

| Component | Version and model | Scale and boundary |
| --- | --- | --- |
| Cluster and edge | k3s `v1.37.2+k3s1`, Envoy Gateway `1.8.3`, Authentik `2026.5.8`, Garage `2.5.0` | 3 servers, single tunnel choke point, dual Garage |
| Backlog | `itsaplan` `1.13.0` | `HOME` board, up to 30 claimed issues |
| Coders | Codex CLI `0.169.1` on `gpt-6.2-astra` (`xhigh`) | 1 to 32 gVisor pods, placeholder tokens |
| Reviewers | Codex CLI `0.169.1` on `gpt-6.2-sol` (`xhigh`) | 12 concurrent reviews (12 to 14 pods), separate GitHub App with read-only git token |
| Arbiter | `claude-opus-5-5` | Zero write tokens; enforces coder scope holds |
| Bosun | Hermes `0.23.4` on `claude-opus-5-5` | Discord bot with read-only cluster and SQL tools |
| INTSEC triage | `claude-mythos-5-2` | Runs every 15 minutes |
| Hindsight memory | `voyage-4-large`, `typesafe/jev-1.14` (`rrf`), `claude-haiku-5-5` | Merge-gated `code` lessons; coder `retain` capped at 10/hr |
| Capacity forecast | CPU-only `Timestral 5M` | Publishes p90 memory curves to Grafana |

## Common questions and trade-offs

### What happens when home internet, power, or a node goes down?

The public site stays up because Cloudflare Workers serve static snapshots from R2 with zero origin dependency. If one node goes down, embedded etcd keeps quorum across the remaining two servers. Three of the four CloudNativePG clusters fail over; `grimoire` runs one instance. Main Garage (RF=2, `consistent` mode) continues serving reads while writes to partitions on the down node wait for recovery. Lost ephemeral snapshots on `garage-snapshots` (RF=1) start fresh sessions. If home power or internet drops, inbound cluster apps pause until `cloudflared` reconnects and queued work resumes automatically.

### Why one Envoy Gateway instead of per-app tunnels?

One gateway behind one tunnel puts Authentik OIDC, `CF-Connecting-IP` handling, and `edge-admission` policies on one choke point. A workload cannot accidentally expose an unauthenticated service by spinning up its own tunnel. Every public route requires an explicit policy exception in Git.

### Why Bazel, apko, k3s, and gVisor at home?

Bazel with BuildBuddy runs incremental remote builds across Go, Python, web, and TLA+ targets. Up to 30 concurrent agent pull requests build without saturating CI. `apko` produces minimal, reproducible, non-root amd64 images without Dockerfile drift. k3s runs three embedded-etcd Kubernetes servers directly on home hardware, and gVisor (`runsc`) isolates untrusted agent execution from the host kernel without full VM overhead.

### Why expose scotland-mcp instead of letting models browse HTML?

Scraping HTML burns tokens on page layout, breaks when templates change, and struggles to combine mountain weather, daylight, and aurora feeds accurately. `scotland-mcp` returns typed JSON directly from R2 snapshots over Streamable HTTP MCP with dedicated rate-limit buckets for assistant traffic.

### How much daily babysitting does the factory take?

Day-to-day triage takes minutes, mostly approving `/decide` cards on `factory.jomcgi.dev` or tagging Bosun in Discord from my phone. Routine bug fixes, dependency bumps, and doc drift run through `itsaplan`, Codex, automated review, BuildBuddy, and ArgoCD unattended. My time stays on architecture, `DefaultHumanGatePaths` reviews, and incident root causes.

## Explore the live surfaces

- Source repository: [github.com/jomcgi-org/homelab](https://github.com/jomcgi-org/homelab)
- Architecture overview: [jomcgi.dev/homelab](/homelab)
- Sanitized factory timelines: [jomcgi.dev/factory](/factory)
- Engineering posts: [jomcgi.dev/blog](/blog)
