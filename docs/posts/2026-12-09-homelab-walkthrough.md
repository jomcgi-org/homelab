---
title: Inside the homelab and autonomous software factory
date: 2026-12-09
tags: homelab, kubernetes, factory, security
public: true
summary: An interactive walkthrough of the three-node k3s cluster, ingress and egress boundaries, and the autonomous software factory that ships changes to it.
---

Pick a request, factory job, egress path, or failure mode on the interactive walkthrough page to trace how traffic and work move through the cluster.

## Cluster service map

Traffic crosses five zones: Cloudflare Edge and R2, a single outbound `cloudflared` tunnel into Envoy Gateway with Authentik OIDC by default, the three-node k3s cluster (`apps`, `itsaplan` + `factory-connector`, gVisor coders, reviewer + ArgoCD), externalized egress and DLP gates (`atenet-egress`, `egress-scan`, `push-guard`), and state/external APIs (four CloudNativePG clusters, two Garage S3 clusters, Hindsight memory, LLM APIs, and GitHub + BuildBuddy).

Public pages on `jomcgi.dev` serve straight from Cloudflare R2 with zero home traffic. Friends apps like `grimoire` require Authentik sign-in, while explicit public exceptions in Git (`scotland-mcp` and the HMAC-verified GitHub webhook receiver) get rate limits or signature checks instead. On selected egress routes such as Hindsight and Bosun's browser, `egress-scan` runs Betterleaks fail-closed before forwarding.

## Sandbox boundaries

Coding agents run as untrusted code inside gVisor (`runsc`) sandboxes behind four walls: placeholder tokens inside the pod, `atenet-egress`, `egress-scan` (Betterleaks DLP), and `push-guard` outside the pod, a second GitHub App reviewer with exact-head human gates on policy and CI paths, and merge-gated Hindsight memory (`trust:merged`, with coder `retain` capped at 10 calls/hr).

## Failure modes

Three k3s servers share embedded etcd quorum: one is my workstation and two run sandboxed workers. Losing one node keeps Kubernetes quorum and public pages online; a home internet or power outage pauses live cluster apps while `jomcgi.dev` stays up on Cloudflare R2. After a December 3 NVMe saturation incident on my workstation, Garage split into durable RF=2 storage and ephemeral RF=1 agent snapshots on the two worker nodes.

## Notes from running it

Over 26 hours in November, the reviewer used 71% of my Codex calls (4,424 vs 1,755 for coders) because every push triggered a full re-review; `reuseUnchangedTree` and Postgres `NOTIFY` wakeups fixed it. A TLA+ model (`pool_sweep.tla`) caught a 3-step stale snapshot race in an `egress-scan` child pool before any re-enable after its November 24 run, alongside sibling models (`reaper_lease.tla`, `work_item_writer.tla`). When PRs hit holds, Arbiter (zero write tokens) resolves routine splits, routes policy calls to `/decide`, and `factory-connector` tracks 72-hour ArgoCD-verified `fix_verdicts` for `delivery-metrics` fixes.

## Live surfaces

- [Factory storyboard](/factory): sanitized timelines exported to R2 every five minutes.
- [Scotland MCP](https://scotland-mcp.jomcgi.dev): stateless mountain weather, daylight, and aurora API backed by R2 snapshots.
- [grimoire.jomcgi.dev](https://grimoire.jomcgi.dev): friends-only D&D campaign manager behind Authentik OIDC.
