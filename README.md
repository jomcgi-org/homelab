# Homelab

Personal monorepo. A software factory writes, reviews, merges and deploys the
changes. I set the goals and make the decisions it cannot.

## How a change ships

```mermaid
flowchart LR
  J[Joe] -- "HOME issue" --> I[itsaplan]
  I -- "run" --> C[connector]
  C -- "task" --> K["coder agent<br/>(gVisor workspace)"]
  K -- "recall lessons" --> H[Hindsight]
  C -- "retain after merge" --> H
  K -- "branch and PR" --> G[GitHub PR]
  G --> T["pr-checks<br/>(BuildBuddy)"]
  G --> R["factory review<br/>(reviewer agent)"]
  R -- "findings start a revision round" --> C
  T -- "green" --> Q[merge queue]
  R -- "green" --> Q
  Q -- "main" --> P["CI publishes<br/>charts and images"]
  P -- "ArgoCD sync" --> X[cluster]
```

| Part | Role | Code |
| --- | --- | --- |
| itsaplan | Tracker. Project HOME holds every open task and Joe's decisions | [chart](projects/factory/chart/) |
| Connector | Relates an issue, its agent session and its PR. Starts revision rounds and enqueues | [connector](projects/factory/connector/) |
| Coder and reviewer | kagent agents on separate GitHub Apps. Each run gets an isolated gVisor workspace | [architecture](projects/factory/ARCHITECTURE.md) |
| Credential broker | Relays model calls and mints GitHub tokens. Credentials never enter a workspace | [broker](projects/factory/broker/) |
| Hindsight | Long-term memory that the coder shares between runs | [hindsight](projects/hindsight/) |

Every PR needs `pr-checks` and `factory review`, whoever wrote it. Joe decides
changes to the review rules themselves ([REVIEW.md](REVIEW.md)). The rules for
every change are in [AGENTS.md](AGENTS.md).

## Today and direction

Everything runs on the factory home cluster: three k3s nodes at home. The GKE
hub is scaled to zero and retired (HOME-262); its data stays in snapshots.

| Area | Today | Direction | Tracks |
| --- | --- | --- | --- |
| Factory and its platform | Factory home cluster | Unchanged | [home-cluster](projects/home-cluster/) |
| Grimoire | Private campaign app runs at `grimoire.jomcgi.dev` on the factory home cluster; public corpus is off. Hub code is at tag `hub-final` | Public corpus on the factory home cluster | [HOME-128](https://factory-plan.jomcgi.dev/factory/issue/HOME-128), [HOME-262](https://factory-plan.jomcgi.dev/factory/issue/HOME-262), [decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-178#comment-2358) |
| Public site jomcgi.dev | Static site on Cloudflare with its data on R2 | Unchanged | [HOME-178](https://factory-plan.jomcgi.dev/factory/issue/HOME-178), [decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-178#comment-2358) |
| Deploy | ArgoCD from Git | Kargo for every app. Cilium, 1Password Connect, ArgoCD, cert-manager and Kargo stay on ArgoCD. Verified Freight closes the HOME issue | [HOME-116](https://factory-plan.jomcgi.dev/factory/issue/HOME-116) |
| Pod-to-pod identity | Cilium network policy | SPIFFE workload identity | [HOME-254](https://factory-plan.jomcgi.dev/factory/issue/HOME-254) |
| Model choice | Codex coders, [reviewer on `gpt-6.3-astra`](projects/factory/deploy/values.yaml#L290-L291), and [scheduled planner on Codex with `gpt-6.3-astra`](projects/factory/deploy/values.yaml#L278-L280). [Coder trial weights](projects/factory/deploy/values.yaml#L793-L798) put 80% on `control` and 20% on `code-runner`. | Trial arms compared on production outcomes | [HOME-244](https://factory-plan.jomcgi.dev/factory/issue/HOME-244) |

The tracker links need a sign-in. Each domain's `ARCHITECTURE.md` records its
current state, its direction and the reasons.

## Systems

- [**Factory**](projects/factory/): the umbrella chart, connector, broker and reviewer above. Reusable for other repositories through a repository binding.
- [**Bosun**](projects/bosun/): standalone Helm chart, Argo CD Application and runtime helpers for Bosun on Factory v2 Agent Substrate pools.
- [**Capacity forecast**](projects/capacity-forecast/): shadow p90 memory forecasts for Hindsight pods with a baseline comparison in Grafana, and a weekly report of recommended memory requests.
- [**Factory home cluster**](projects/home-cluster/): node bootstrap and ArgoCD root. [platform](projects/home-cluster/platform/) holds one Application for each shared component.
- [**Public site**](projects/jomcgi-site/): static Astryx pages on a Cloudflare Worker. It replaced the monolith's public pages.
- [**Trips**](projects/trips/): staged Go service for private photo uploads and a daily export of approved trip points and photo derivatives; not currently deployed.
- [**Scotland connector**](projects/scotland-connector/): Go service that answers Scottish dark-sky and walk-weather questions over REST and MCP.
- [**Personal MCP**](projects/personal-mcp/): cluster-internal, read-only Go MCP service for Home Assistant, staged off with zero external ingress.
- Three frontends (public site, factory landing and Grimoire friends app) use Astryx with local styles. See the [public site palette](projects/jomcgi-site/web/src/palette.css), [factory landing palette](projects/factory-landing/web/src/palette.css) and [Grimoire sheet styles](projects/grimoire/web/friends/src/theme/sheet.css).
- [**Build system**](bazel/): Bazel rules for Helm and OCI images. Builds run remotely on BuildBuddy.
- **Retired hub code**: the monolith (knowledge graph, Discord bot, private apps) and its public tier, EmberVM, the Firecracker guests, oom-inference, the OCI Model Cache operator, Sextant, model-bench and the GKE hub overlays were deleted with the hub (HOME-262). Tag [`hub-final`](https://github.com/jomcgi-org/homelab/tree/hub-final) keeps them; [docs/archive.md](docs/archive.md) indexes each one.

## Applications

Public apps at [jomcgi.dev](https://jomcgi.dev) (`/hikes`, `/stars`, `/scotland`, `/factory`) and private apps on the factory home cluster:

- [**Factory storyboard**](projects/factory-storyboard/): live public snapshots of factory work at `jomcgi.dev/factory`.
- [**Scotland outdoors**](projects/scotland-connector/): Scottish dark-sky and walk-weather queries at `jomcgi.dev/scotland`.
- [**Stargazing**](projects/stars-forecast/): stargazing spots in Scotland with cloud-cover and darkness forecasts at `jomcgi.dev/stars`.
- [**Hiking routes**](projects/hikes/): Scottish route finder with weather-based recommendations at `jomcgi.dev/hikes`.
- [**Grimoire**](projects/grimoire/): D&D campaign manager. Its private campaign app runs at `grimoire.jomcgi.dev`; the public rules and lore corpus is off. See [projects/grimoire/ARCHITECTURE.md](projects/grimoire/ARCHITECTURE.md).
- [**Trip tracker**](projects/trips/): travel routes rebuilt from photo EXIF data, with elevation profiles. Not currently deployed.

## Infrastructure patterns

See [docs/security.md](docs/security.md) for the security model,
[docs/observability.md](docs/observability.md) for instrumentation, and
[docs/forks.md](docs/forks.md) for temporary upstream forks and exit criteria.

| Area | Factory home cluster |
| --- | --- |
| Ingress | Cloudflare Tunnel to Envoy Gateway; Authentik sign-in by default, with approved exceptions for Authentik login endpoints, public `scotland-mcp.jomcgi.dev`, IP-filtered HMAC `github-hooks.jomcgi.dev`, anonymous rate-limited Grimoire `/join` and bearer-JWT `kubectl` |
| Network | Cilium: default-deny, egress allowlists by domain name, WireGuard |
| Sandboxing | gVisor workspaces from Agent Substrate |
| Storage | Local disks. [Garage](projects/home-cluster/platform/garage/resources/garage.toml#L22) uses a replication factor of 2; a second 1-copy Garage (`garage-snapshots`) stores Substrate actor snapshots. CloudNativePG instance counts vary by database ([2 for Factory](projects/factory/db/resources/cluster.yaml#L26), [1 for Grimoire](projects/grimoire/data/resources/database.yaml#L16)). Cloudflare R2 stores public data. |
| Secrets | 1Password Operator syncs root secrets; External Secrets Operator in `factory-credentials` mints short-lived GitHub App tokens (Dependabot sync and triage). Nothing in Git |
| Observability | OpenTelemetry collector to Honeycomb, plus Prometheus, Grafana and Discord alerts |
| GitOps | ArgoCD; Kargo pipelines come next |

The cluster's non-root service images are [built with apko for Linux amd64](bazel/tools/oci/apko_image.bzl#L31-L36).
The [bootstrap tools image](bazel/tools/image/BUILD#L164-L230) uses rules_oci to publish one OCI index
for Linux amd64, Linux arm64, and Darwin arm64. `ci` validates locally and BuildBuddy runs PR checks remotely.

## Repo layout

```
projects/               # Services, operators and sites, each with its deploy config (major dirs shown)
├── factory/            #   Software factory: umbrella chart, connector, broker, reviewer, its databases
├── bosun/              #   Standalone Bosun chart, Argo CD Application and runtime helpers
├── home-cluster/       #   Home cluster: k3s nodes, Argo CD root and platform/<component> (chart + Application)
├── grimoire/           #   Grimoire and its data (database, buckets, identities)
├── inference/          #   CPU embedding service for Grimoire using voyage-4-nano
├── hindsight/          #   Hindsight memory service for the factory agents
├── hindsight-discord/  #   Hindsight memory bank for the Discord agents
├── home-assistant/     #   Home Assistant and Zigbee2MQTT
├── factory-landing/    #   Private landing page at factory.jomcgi.dev
├── factory-public/     #   Garage bucket and R2 mirror for public factory data
├── factory-storyboard/ #   Public factory snapshot schema, fixtures and 5-minute live /factory publisher
├── hikes/              #   Factory jobs that publish WalkHighlands routes and daylight forecasts
├── jomcgi-site/        #   Public jomcgi.dev: static Astryx pages on a Cloudflare Worker
├── personal-mcp/       #   Cluster-internal read-only MCP service for Home Assistant (staged off)
└── scotland-connector/ #   Scottish dark-sky and walk-weather service
bazel/                  # Build rules, tools and images
docs/                   # Cross-domain documentation and runbooks
```

The [agent reference](docs/agents/reference.md) has the commands and a map of
where to look next.

## What's next

Open work is in the itsaplan project
[HOME](https://factory-plan.jomcgi.dev/factory/HOME).

---

Built by [Joe McGinley](https://github.com/jomcgi). [MPL-2.0](LICENSE).
