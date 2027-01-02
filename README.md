# Homelab

Personal monorepo. A software factory writes, reviews, merges and deploys the
changes. I set the goals and make the decisions it cannot.

## How a change ships

```mermaid
flowchart LR
  J[Joe] -- "HOME issue" --> I[itsaplan]
  I -- "delegated issue" --> W["Temporal workers"]
  W -- "one turn" --> A["coder or reviewer<br/>(gVisor actor)"]
  A -- "model calls" --> B["credential broker"]
  A -- "patch or findings" --> W
  W -- "branch and PR" --> G[GitHub PR]
  G -- "webhook" --> W
  G -- "head commit" --> T["GitHub Actions"]
  T -- "pr-checks" --> Q[merge queue]
  W -- "factory review" --> Q
  Q -- "main" --> P["CI publishes<br/>charts and images"]
  P -- "Argo CD sync" --> X[cluster]
```

| Part | Role | Code |
| --- | --- | --- |
| itsaplan | Tracker. Project HOME holds every open task and Joe's decisions | [chart](projects/factory/chart/) |
| Temporal workers | Start each turn, check its result, then push, open PRs and publish `factory review` | [v2](projects/factory/v2/) |
| Coder and reviewer | Codex writes a change and Claude reviews it. Each turn runs in its own gVisor actor, which holds no credential | [architecture](projects/factory/v2-architecture.md) |
| Credential broker | Relays model calls and mints GitHub tokens. Credentials never enter an actor | [broker](projects/factory/broker/) |

Factory v2 replaced the first version on 2026-12-15, and its [known
gaps](projects/factory/v2-architecture.md#known-gaps) list what does not work
yet. Every PR needs `pr-checks` and `factory review`, whoever wrote it. Joe
decides changes to the review rules themselves ([REVIEW.md](REVIEW.md)). The
rules for every change are in [AGENTS.md](AGENTS.md).

## Today and direction

Everything runs on the factory home cluster: three k3s servers and three k3s
agents at home. The GKE hub is scaled to zero and retired (HOME-262); its data
stays in snapshots.

| Area | Today | Direction | Tracks |
| --- | --- | --- | --- |
| Factory and its platform | Factory home cluster | Unchanged | [home-cluster](projects/home-cluster/) |
| Grimoire | Private campaign app runs at `grimoire.jomcgi.dev` on the factory home cluster; public corpus is off. Hub code is at tag `hub-final` | Public corpus on the factory home cluster | [HOME-128](https://factory-plan.jomcgi.dev/factory/issue/HOME-128), [HOME-262](https://factory-plan.jomcgi.dev/factory/issue/HOME-262), [decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-178#comment-2358) |
| Public site jomcgi.dev | Static site on Cloudflare with its data on R2 | Unchanged | [HOME-178](https://factory-plan.jomcgi.dev/factory/issue/HOME-178), [decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-178#comment-2358) |
| Deploy | ArgoCD from Git | Kargo for every app. Cilium, 1Password Connect, ArgoCD, cert-manager and Kargo stay on ArgoCD. Verified Freight closes the HOME issue | [HOME-116](https://factory-plan.jomcgi.dev/factory/issue/HOME-116) |
| Pod-to-pod identity | Cilium network policy | SPIFFE workload identity | [HOME-254](https://factory-plan.jomcgi.dev/factory/issue/HOME-254) |
| Model choice | Coder and scheduled Fable/Arbiter passes on `gpt-6.3-astra`. Orchestrators, code reviewer and INTSEC passes on `claude-opus-5-6`; Renovate reviewer on `claude-sonnet-5-6` ([passes](projects/factory/v2/worker/schedules/catalog.go)) | Models chosen from production outcomes | [HOME-244](https://factory-plan.jomcgi.dev/factory/issue/HOME-244) |

The tracker links need a sign-in. Each domain's `ARCHITECTURE.md` records its
current state, its direction and the reasons.

## Systems

- [**Factory**](projects/factory/): the umbrella chart, with the tracker, the Temporal workers and the broker above.
- [**Bosun**](projects/bosun/): standalone Helm chart, Argo CD Application and runtime helpers for Bosun on Factory v2 Agent Substrate pools.
- [**Capacity forecast**](projects/capacity-forecast/): a weekly report of recommended memory requests for steady services.
- [**Factory home cluster**](projects/home-cluster/): node bootstrap and ArgoCD root. [platform](projects/home-cluster/platform/) holds one Application for each shared component.
- [**Public site**](projects/jomcgi-site/): static Astryx pages on a Cloudflare Worker. It replaced the monolith's public pages.
- [**Trips**](projects/trips/): staged Go service for private photo uploads and a daily export of approved trip points and photo derivatives; not currently deployed.
- [**Scotland connector**](projects/scotland-connector/): Go service that answers Scottish dark-sky and walk-weather questions over REST and MCP.
- [**Personal MCP**](projects/personal-mcp/): cluster-internal, read-only Go MCP service for Home Assistant, staged off with zero external ingress.
- [**Roam**](projects/roam/): isolated Stage R1 Pi Roam host at `roam.jomcgi.dev` behind Authentik admins-only sign-in, backed by the cluster-internal `roam-broker` with zero raw keys and zero internet egress in the `roam` pod.
- [**Live app**](projects/live-app/): Node runtime for one page that admins can change while it runs in an `ate` sandbox, with shared state and version restore; its worker pool is deployed, but no app runs yet.
- [**Session mesh**](projects/session-mesh/): homelab deployment of [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh), with the bridges `ate-bridge` (Agent Substrate) and `broker-meter` (FACT-12 metering). Envoy serves `mesh-auth.jomcgi.dev` and `*.jomcgi.app` behind `edge`.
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
- [**Home manager**](projects/home-manager/): private household task, renovation, budget and reminder manager at `home.jomcgi.dev`, backed by CloudNativePG PostgreSQL and an isolated model-only `roam-broker` chat endpoint. See [projects/home-manager/ARCHITECTURE.md](projects/home-manager/ARCHITECTURE.md).
- [**Trip tracker**](projects/trips/): travel routes rebuilt from photo EXIF data, with elevation profiles. Not currently deployed.
- [**Clinical calculators**](projects/clinical-calc/): Rust-to-WebAssembly local anaesthetic dosing calculator with integrated Gherkin verification and Rust API docs. Argo CD deploys it to a Cloudflare Worker at `lacalc.jomcgi.app`.
- [**ate-ci-runner documentation**](projects/ate-ci-runner-docs/): static pages from the Markdown files of [`jomcgi-org/ate-ci-runner`](https://github.com/jomcgi-org/ate-ci-runner). Argo CD deploys them to a Cloudflare Worker at `ate-ci-runner.jomcgi.dev`.

## Infrastructure patterns

See [docs/security.md](docs/security.md) for the security model,
[docs/observability.md](docs/observability.md) for instrumentation, and
[docs/forks.md](docs/forks.md) for temporary upstream forks and exit criteria.

| Area | Factory home cluster |
| --- | --- |
| Ingress | Cloudflare Tunnel to Envoy Gateway; Authentik sign-in by default, with approved exceptions for Authentik login endpoints, public `scotland-mcp.jomcgi.dev`, IP-filtered HMAC `github-hooks.jomcgi.dev`, anonymous rate-limited Grimoire `/join` and bearer-JWT `kubectl` |
| Network | Cilium: default-deny, egress allowlists by domain name, WireGuard |
| Sandboxing | gVisor actors from Agent Substrate |
| Storage | Local disks. [Garage](projects/home-cluster/platform/garage/resources/garage.toml#L22) uses a replication factor of 2; a second 1-copy Garage (`garage-snapshots`) stores Substrate actor snapshots. CloudNativePG instance counts vary by database ([2 for Factory](projects/factory/db/resources/cluster.yaml#L26), [1 for Grimoire](projects/grimoire/data/resources/database.yaml#L16)). Cloudflare R2 stores public data. |
| Secrets | 1Password Operator syncs root secrets; External Secrets Operator in `factory-credentials` mints short-lived GitHub App tokens (Dependabot sync and triage). Nothing in Git |
| Observability | OpenTelemetry collector to Honeycomb, plus Prometheus, Grafana and Discord alerts |
| GitOps | ArgoCD; Kargo pipelines come next |

The cluster's non-root service images are [built with apko for Linux amd64](bazel/tools/oci/apko_image.bzl#L31-L36).
The [bootstrap tools image](bazel/tools/image/BUILD#L164-L230) uses rules_oci to publish one OCI index
for Linux amd64, Linux arm64, and Darwin arm64. `ci` validates locally. GitHub Actions runs the PR checks, and BuildBuddy publishes from `main`.

## Repo layout

```
projects/               # Services, operators and sites, each with its deploy config (major dirs shown)
├── factory/            #   Software factory: umbrella chart, Temporal workers, broker, tracker, its databases
├── ate-ci-runner-docs/ #   Documentation site of jomcgi-org/ate-ci-runner, on a Cloudflare Worker
├── bosun/              #   Standalone Bosun chart, Argo CD Application and runtime helpers
├── clinical-calc/      #   Rust-to-WASM clinical calculator with integrated BDD verification and Rust API docs, on a Cloudflare Worker
├── home-cluster/       #   Home cluster: k3s nodes, Argo CD root and platform/<component> (chart + Application)
├── grimoire/           #   Grimoire and its data (database, buckets, identities)
├── inference/          #   CPU embedding service for Grimoire using voyage-4-nano
├── hindsight/          #   Hindsight memory service of the factory; no factory turn uses it yet
├── hindsight-discord/  #   Hindsight memory bank for the Discord agents
├── home-assistant/     #   Home Assistant and Zigbee2MQTT
├── home-manager/       #   Private household task, budget and reminder manager at home.jomcgi.dev
├── factory-landing/    #   Private landing page at factory.jomcgi.dev
├── factory-public/     #   Garage bucket and R2 mirror for public factory data
├── factory-storyboard/ #   Public factory snapshot schema, fixtures and 5-minute live /factory publisher
├── hikes/              #   Factory jobs that publish WalkHighlands routes and daylight forecasts
├── jomcgi-site/        #   Public jomcgi.dev: static Astryx pages on a Cloudflare Worker
├── personal-mcp/       #   Cluster-internal read-only MCP service for Home Assistant (staged off)
├── roam/               #   Isolated Stage R0 Pi Roam host at roam.jomcgi.dev behind Authentik
├── session-mesh/       #   Homelab deployment and bridges of jomcgi-org/ate-mesh (Stage 3 live)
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
