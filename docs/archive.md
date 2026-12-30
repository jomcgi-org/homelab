# Archived projects

These projects are no longer on `main`. Their full source stays at a git tag.
Read a project at its tag, not on `main`. The PR that deletes a project adds
its row here. A ruleset blocks deletion and moves of `hub-final` and other
`*-final` tags. A deleted part of a live project links the last `main` commit
that holds it.

`hub-final` is the last `main` commit with the GKE hub code (HOME-262). The
hub restore drill uses it.

| Project | What it was | Removed in | Source | Replaced by |
|---|---|---|---|---|
| design-system | Hub frontend Svelte components and CSS tokens | HOME-986 | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/design-system) | Frontend-local Astryx styles |
| embervm | Firecracker agent substrate for the hub | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/embervm) | ate (`projects/home-cluster/platform/substrate`) |
| firecracker | Guest images and utilities for Firecracker VMs | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/firecracker) | ate |
| model-bench | CLI that ran agent task fixtures and ranked models | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/model-bench) | None. The trial arms of factory v1 left with it (HOME-244) |
| operators | `oci-model-cache` Kubernetes operator | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/operators) | None |
| sextant | Generator for type-safe Go operator state machines | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/sextant) | None |
| mcp | Hub MCP gateway and servers | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/mcp) | None |
| loom | Cluster wiring for loom and its Postgres | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/loom) | None |
| inference | Hub CPU embeddings service (llama.cpp) | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/inference) | For Grimoire, the service of the same name on the factory cluster ([architecture](../projects/inference/ARCHITECTURE.md)). For Hindsight, Voyage 4 Large through OpenRouter |
| oom-inference | Inference engine for MoE models larger than GPU and RAM | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/oom-inference) | None |
| monolith-agents | Authenticated MCP and knowledge tier of the monolith | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/monolith-agents) | None |
| gke-cluster | Hub Argo CD root applications | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/gke-cluster) | `projects/home-cluster` |
| gke-apps | Hub application manifests | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/gke-apps) | `projects/home-cluster` |
| platform-gke | Hub platform services (Tailscale, Argo Workflows, Argo CD) | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform-gke) | `projects/home-cluster/platform` |
| platform/kyverno | Kyverno and its GHCR secret policies | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/kyverno) | None |
| platform/atlas-operator | Atlas schema operator values | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/atlas-operator) | None |
| platform/polylane | Polylane read-only Kubernetes agent | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/polylane) | None |
| platform/honeycomb | Honeycomb alert triggers for the hub | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/honeycomb) | Prometheus alerts |
| platform/priority-classes | PriorityClasses for memory oversubscription | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/priority-classes) | `projects/home-cluster/platform/priority` |
| platform/spire | SPIRE workload identity for EmberVM | [#8720](https://github.com/jomcgi-org/homelab/pull/8720) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/spire) | None yet (HOME-254) |
| ships | AIS vessel tracker | [#8719](https://github.com/jomcgi-org/homelab/pull/8719) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/ships) | None |
| tools/cli | `homelab` CLI for monolith knowledge, tasks and PR landing | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/tools/cli) | `gh pr merge --auto` |
| tools/session_collector | Uploaded agent sessions to the monolith knowledge API | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/tools/session_collector) | Hindsight |
| bazel/erlang | Prebuilt Erlang/OTP and hex deps for the EmberVM control plane | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/bazel/erlang) | [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh) builds the Elixir control plane |
| platform/argo-workflows | Argo Workflows; ran Renovate as a CronWorkflow | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/argo-workflows) | Renovate CronJob |
| platform/cf-ingress-library | Hub Cloudflare HTTPRoute library chart | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/cf-ingress-library) | `projects/home-cluster/platform/edge` |
| platform/authentik blueprints | Hub Authentik blueprints (MCP, moving, preview, Kargo, Grimoire) | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/authentik/blueprints) | `projects/home-cluster/platform/authentik/chart/factory-blueprints` |
| platform/stpa | STPA model of the hub CI and supply chain | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/stpa) | Regenerate (`docs/agents/stpa.md`) |
| docs/runbooks/daily-digest.md | Daily digest through the monolith notify tool | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/docs/runbooks/daily-digest.md) | None |
| platform/cloudflare-gateway | Hub Envoy Gateway, Cloudflare Tunnel and rate-limit patches | [#8854](https://github.com/jomcgi-org/homelab/pull/8854) | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/projects/platform/cloudflare-gateway) | `projects/home-cluster/platform/edge` |
| bazel/tools/hf2oci | Streamed model weights into OCI layers for the model cache operator | HOME-1292 | [hub-final](https://github.com/jomcgi-org/homelab/tree/hub-final/bazel/tools/hf2oci) | None |
| factory/harness/hermes | Hermes Agent image for the Discord agents on kagent | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/tree/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/harness/hermes) | `projects/bosun` on the images in `projects/factory/v2/seeds` |
| factory/codex-code-mode | Codex image for the tool-mode trial | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/tree/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/codex-code-mode) | None |
| factory/reviewer/image | Service image of the factory v1 reviewer | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/tree/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/reviewer/image) | Review workers in `projects/factory/v2/worker` |
| factory/connector/intsecaudit | v1 job that ran `intsec-harness` each week and filed its findings in INTSEC | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/tree/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/connector/intsecaudit) | v2 pass `intsec-audit`, which records no result yet (HOME-2507) |
| factory/connector/intsectriage | v1 job that triaged Semgrep and Dependabot findings | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/tree/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/connector/intsectriage) | v2 pass `intsec-triage` (HOME-2507) |
| factory/chart/files/ci_kick.py | v1 job that started `pr-checks` for a PR head without a run | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/blob/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/chart/files/ci_kick.py) | None |
| factory/chart/files/leaderboard.py | v1 job that refreshed the factory outcomes on `/llm-leaderboard` | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/blob/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/chart/files/leaderboard.py) | None. The page keeps the snapshot of 2026-12-12 |
| factory/chart/files/tla_check.py | v1 job that ran the tagged model tests from `main` | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/blob/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/chart/files/tla_check.py) | None yet (HOME-2508) |
| factory/chart/files prompts | Prompts and schedules of the v1 coder, reviewer and planners | HOME-2505 | [3164e4df78](https://github.com/jomcgi-org/homelab/tree/3164e4df789c0eaa9fe1c4e373f3826b157b6660/projects/factory/chart/files) | `projects/factory/v2/worker/schedules/catalog.go` |
