# Homelab Threat Model

_Reviewed against commit ba14c060c._

This page holds the structure of the threat model for the factory home
cluster: what is worth protecting, who attacks it, and where untrusted input
crosses a boundary. The GKE hub retired (HOME-262); tag
[`hub-final`](https://github.com/jomcgi-org/homelab/blob/hub-final/docs/THREAT-MODEL.md)
keeps its rows.
`HOME-N` names an issue in itsaplan, the private tracker.
[security.md](security.md#findings-and-threat-model) records why this page
has this shape, and the
[maintenance runbook](runbooks/threat-model-maintenance.md) is the procedure
for changing it. A project's deep model is the security lens in that
project's `STPA.md`.

## Assets

| Asset | Where it lives |
| --- | --- |
| Merge authority on `main` | The GitHub ruleset, the reviewer App's `factory review` check, Joe's approval |
| Deploy authority | ArgoCD on the factory home cluster. What merges is what runs |
| Provider and GitHub credentials | The credential broker; 1Password through the 1Password Operator |
| Agent memory and tracker text | Hindsight and itsaplan. Private: they must not reach the public repository or site |
| Cluster state and backups | etcd, five Postgres clusters (four CNPG: `kagent-pg`, `factory-db`, `authentik-pg`, `grimoire`, plus Substrate Postgres in `ate-system`), two Garage clusters (2-copy `garage`, 1-copy `garage-snapshots`) |
| Public-site integrity: jomcgi.dev says what Joe published | The jomcgi-site Worker |

## Attacker positions

| # | Position | What it controls |
| --- | --- | --- |
| 1 | Anonymous internet | Requests to every published hostname |
| 2 | Author of untrusted content | A fork PR, an issue or comment, a Discord message, a web page or CI log that an agent reads |
| 3 | A prompt-injected or misbehaving agent | Everything inside one sandbox |
| 4 | A compromised upstream | An image, chart, module or action that the repository uses |
| 5 | One merged commit | Any file on `main`, and so what ArgoCD deploys |
| 6 | A compromised application pod | That pod's network position, identity and data |
| 7 | A device on the home LAN, or a compromised operator session on node-1 | The node network; the operator's credentials |

## Trust boundaries

```mermaid
flowchart LR
  NET["internet (1)"] -- "Cloudflare Tunnel" --> EDGE["edge Gateway<br/>Authentik sign-in"]
  EDGE --> APPS["routed apps (6)"]
  GH["GitHub: PRs, CI (2, 4)"] -- "ruleset, merge queue" --> MAIN["main (5)"]
  REV["reviewer service<br/>and read-only agent"] -- "factory review check" --> GH
  MAIN -- "ArgoCD sync" --> APPS
  TRK["tracker text (2)"] --> CON["connector"]
  CON -- "task" --> SBX["agent sandbox (3)"]
  SBX -- "placeholders only" --> EGW["egress gateway"]
  EGW -- "injects credentials" --> BRK["broker and GitHub"]
  APPS --> DATA["Postgres, Garage, Hindsight"]
  DATA -- "recalled memory" --> SBX
  APPS -- "static output" --> WRK["jomcgi-site Worker"]
  N1["node-1: workstation and node (7)"] --> DATA
```

Numbers in the diagram are attacker positions. The Controls column names
the file that enforces each control. Paths are under `projects/home-cluster/platform/`
(PF), `projects/factory/` (F), `projects/home-cluster/` (FC) and
`projects/shared/helm/factory-library/` (LIB). The `INVARIANTS.yaml` in each of
these directories gives each control a permanent ID.

| Boundary | Untrusted input | Controls | Deep model |
| --- | --- | --- | --- |
| Cloudflare Tunnel to the edge Gateway to routed apps | Anyone on the internet | Gateway-wide Authentik OIDC sign-in (PF `edge/chart`); only named namespaces attach routes (PF `edge-admission/resources/policies.yaml`). Approved route controls cover `github-hooks.jomcgi.dev` (POST-only, GitHub CIDR, HMAC), `grimoire.jomcgi.dev` (friends OIDC, `/api` and `/internal` 404, anonymous rate-limited `/join`), `artifact.jomcgi.dev` (Discord groups, CSP sandbox, anonymous `/_lib/` and presigned `/s/`), `notes.jomcgi.dev`, `t3.jomcgi.dev` (Admins OIDC, pairing, VAP-guarded Unix socket), `scotland-mcp.jomcgi.dev` (public with scoped rate-limit patch) and `codex-admin` OIDC | None yet |
| GitHub to `main` to ArgoCD | PRs, dependencies, CI logs | GitHub ruleset 9180009 requires `pr-checks` and `factory review`; the reviewer posts its check on each head, and an error gives no pass (F `reviewer/review/engine.go`); an enqueue names its head with `expectedHeadOid` (F `connector/github/client.go`); CI alone raises pins (`bazel/tools/ci/chart_version_guard.py`) | STPA stale (`projects/home-cluster/platform/STPA.md`) |
| Tracker to connector to agent sandbox | Issue text, repository content, pages an agent reads | A sandbox holds placeholders and no ServiceAccount token (F `chart/templates/_binding.tpl`); a worker reaches only the egress gateway and DNS (PF `substrate/resources/network-policy.yaml`). Fail-closed Betterleaks `egress-scan` inspects traffic to Hindsight, Bosun browser and `api.abliteration.ai`; coders have recall-only Hindsight access (`FACT-21`). Additional sandboxed roles cover Bosun and Hermes Discord agents, INTSEC, Fable and Arbiter | None yet |
| Sandbox to egress gateway to broker and GitHub | A prompt-injected agent | A token names one repository and its permissions (F `broker/github/app.go`); the relay verifies the actor JWT (F `broker/actorjwt/verifier.go`); broker network policy and admission (F `chart/templates/broker-network-policy.yaml`, `broker-admission.yaml`); `push-guard` runs Mandoline scans on coder pushes; split `factory-review-broker`; ESO mints Dependabot tokens in `factory-credentials`; Workers AI path guard | None yet |
| Reviewer service and its read-only agent | The PR under review | Rules come from the base commit (F `reviewer/review/rules.go`); cross-family Claude Opus 5.5 reviewer uses a separate App with a read-only token plus broker-held `commentContentsWrite` (F `broker/config/config.go`); `model-verifier` TLA+ sidecar (`modelChecks: true`); `Arbiter` runs in observe mode on review and enforce mode on coder holds | STPA stale (`projects/home-cluster/platform/STPA.md`) |
| Shared data plane: Postgres, Garage, Hindsight | A compromised application pod; recalled memory text | Default-deny network policy (PF `network-policy/resources/baseline.yaml`); bucket claims by authorized namespace (PF `garage/resources/claim-admission.yaml`); library workload defaults (LIB `chart/templates/_workloads.tpl`) | None yet |
| Workstation node | A home LAN device; an operator session | Secrets encrypted at rest (FC `nodes/k3s-config.yaml`); nodes hold no `ghcr.io` credential (FC `nodes/registries.yaml`); pods meet the baseline Pod Security level outside the exempt namespaces (FC `nodes/pod-security.yaml`); agent workers and `garage-snapshots` isolate to `factory.jomcgi.dev/agents=true` nodes (`atelet` runs on all nodes); `t3.jomcgi.dev` relays to the operator workstation over a VAP-guarded `/run/t3-cluster` Unix socket | None yet |
| jomcgi-site Worker as the public output path | Data that the factory publishes | The `data/sources.json` list of published objects ([jomcgi-site README](../projects/jomcgi-site/README.md)); `public_content.py` in the CI Format stage | None yet |

The factory has no STPA security lens yet.

## Open findings

Findings are recorded privately. Fix work is in the itsaplan project HOME.
