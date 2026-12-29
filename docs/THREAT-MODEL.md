# Homelab Threat Model

_Reviewed against commit ba14c060c. The diagram, the GitHub row and the three
factory rows were reviewed again against commit a2594a2f1f on 2026-12-23. The
render gate row was reviewed against commit 02e694ee9e on 2026-12-25. The T3
usage row was reviewed against commit fbcf7fbe8a on 2026-12-26, with the change
that adds it (HOME-2750). The NativeLink row was reviewed against commit e3e789fc41 on
2026-12-29, with the change that shares one worker pool and Action Cache (HOME-2495).
The Bosun app row and the OpenRouter row were reviewed against commit 45038fb4c2 on
2026-12-29, with the change that adds the app tools (HOME-2798), and the OpenRouter
row again against commit d57143d115 on 2026-12-29, with the change that sends
attachments. The clinical-calc
row was reviewed against commit b54631631a on 2026-12-29._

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
| Provider and GitHub credentials | The two credential brokers; 1Password through the 1Password Operator |
| Agent memory and tracker text | Hindsight and itsaplan. Private: they must not reach the public repository or site |
| Cluster state and backups | etcd, five Postgres clusters (four CNPG: `authentik-pg`, `factory-db`, `grimoire`, `temporal-db`, plus Substrate Postgres in `ate-system`), two single-node RF=1 Garage clusters on `storage-1` (`garage` and `garage-snapshots`) |
| Public-site integrity: jomcgi.dev says what Joe published | The jomcgi-site Worker |
| Calculator integrity: `lacalc.jomcgi.app` serves the engine that the build verified | The clinical-calc Worker |

## Attacker positions

| # | Position | What it controls |
| --- | --- | --- |
| 1 | Anonymous internet | Requests to every published hostname |
| 2 | Author of untrusted content | A fork PR, an issue or comment, a Discord message, a web page or CI log that an agent reads |
| 3 | A prompt-injected or misbehaving agent | Everything inside one sandbox |
| 4 | A compromised upstream | An image, chart, module or action that the repository uses |
| 5 | One merged commit | Any file on `main`, and so what ArgoCD deploys |
| 6 | A compromised application pod | That pod's network position, identity and data |
| 7 | A device on the home LAN, or a compromised operator session on the workstation node | The node network; the operator's credentials |

## Trust boundaries

```mermaid
flowchart LR
  NET["internet (1)"] -- "Cloudflare Tunnel" --> EDGE["edge Gateway<br/>Authentik sign-in"]
  EDGE -- "admitted request" --> APPS["routed apps (6)"]
  GH["GitHub: PRs, CI (2, 4)"] -- "ruleset, merge queue" --> MAIN["main (5)"]
  MAIN -- "Argo CD sync" --> APPS
  TRK["tracker text (2)"] -- "issue" --> FW["factory workers<br/>App tokens"]
  GH -- "signed webhook, PR head" --> FW
  FW -- "branch, PR, factory review check" --> GH
  FW -- "turn inputs" --> SBX["agent sandbox (3)"]
  SBX -- "patch or findings" --> FW
  SBX -- "placeholders only" --> EGW["egress gateway<br/>and broker"]
  APPS -- "queries" --> DATA["Postgres, Garage, Hindsight"]
  DATA -- "recalled memory (Bosun)" --> SBX
  APPS -- "static output" --> WRK["jomcgi-site Worker"]
  MAIN -- "Argo CD deploy Job" --> CALC["clinical-calc Worker<br/>static files"]
  CALC -- "page and WebAssembly" --> NET
  WS["workstation, also a node (7)"] -- "holds copies of" --> DATA
```

Numbers in the diagram are attacker positions. The Controls column names
the file that enforces each control. Paths are under `projects/home-cluster/platform/`
(PF), `projects/factory/` (F), `projects/bosun/` (B),
`projects/home-cluster/` (FC) and `projects/shared/helm/factory-library/` (LIB).
The `INVARIANTS.yaml` in each of these directories gives each control a
permanent ID.

| Boundary | Untrusted input | Controls | Deep model |
| --- | --- | --- | --- |
| Cloudflare Tunnel to the edge Gateway to routed apps | Anyone on the internet | Gateway-wide Authentik OIDC sign-in (PF `edge/chart`); only named namespaces attach routes (PF `edge-admission/resources/policies.yaml`). Approved route controls cover `github-hooks.jomcgi.dev` (POST-only, GitHub CIDR, HMAC), `grimoire.jomcgi.dev` (friends OIDC, `/api` and `/internal` 404, anonymous rate-limited `/join`), `artifact.jomcgi.dev` (Discord groups, CSP sandbox, anonymous `/_lib/` and presigned `/s/`), `roam.jomcgi.dev` (staged Admins OIDC, isolated zero-egress pod, strict widget CSP), `notes.jomcgi.dev`, `t3.jomcgi.dev` (Admins OIDC with MFA, pairing that `/pair-me` mints for the signed-in admin, VAP-guarded Unix socket), `scotland-mcp.jomcgi.dev` (public with scoped rate-limit patch) and `codex-admin` OIDC | None yet |
| GitHub to `main` to ArgoCD | PRs, dependencies, CI logs | GitHub ruleset 9180009 requires `pr-checks` and `factory review`; `review-apply` posts its check on the exact head that it read, and an error gives no pass (F `v2/worker/review/verify.go`); an enqueue names its head with `expectedHeadOid` (F `v2/worker/author/clients.go`); CI alone raises pins (`bazel/tools/ci/chart_version_guard.py`) | STPA stale (`projects/home-cluster/platform/STPA.md`) |
| Tracker to factory workers to agent sandbox | Issue text, repository content, pages an agent reads, the result files of a turn | A sandbox holds placeholders (F `v2/turn-agent/runner.go`) and no ServiceAccount token (the pool files in PF `substrate/gvisor-fork`); its pod reaches only the egress gateway and DNS (PF `substrate/resources/network-policy.yaml`); a factory turn reaches only its artifacts service and the broker (F `v2/worker/activities/activities.go`); a command of an experiment gate gets namespaces of its own without a network (`HOME-2806-7`, F `v2/turn-agent/isolate.go`); a Claude reviewer turn loads no settings, hook, MCP server or skill of the checkout and has no Bash or file-write tool (F `v2/turn-agent/runner.go`); the Claude seed disables hooks by default, but the settings of a checkout can enable them again in a turn that is not a review (F `v2/seeds/claude/settings.json`); an apply worker checks the result files before it uses them (F `v2/worker/review/verify.go`, `v2/worker/author/bundle.go`, `v2/worker/intsec/verify.go`). INTSEC, Fable, the Arbiter and Bosun's Discord agents run in sandboxes of their own. Bosun's OpenRouter path starts no sandbox (next row). Fail-closed Betterleaks `egress-scan` inspects traffic to the factory's Hindsight and to `api.abliteration.ai` (PF `substrate/resources/egress-scan`) | None yet |
| Discord member to the Bosun bridge to OpenRouter (`bridge.openrouter` on in deploy values) | A Discord message, its attached images and text files, its channel context, recalled memory; the model's answer; web pages that a search returns | The bridge calls the model itself, with no sandbox and no broker grant. The tools of a turn run inside the bridge, with the server, channel and author of the turn. `memory_recall`, the history tools and the stats tools read only the channels that the turn recalls (`HOME-2681-1`, F `discord/openrouter_tools.go`, `discord/archive/read.go`, `discord/archive/stats.go`). A reminder comes back at most once for each scheduled time, in its own channel, and pings nobody. A repeating one runs until its author cancels it, its count ends, or the policy or Discord refuses the channel, and it counts in the author's limit of active reminders (`HOME-2681-2`, F `discord/reminders.go`). Only a turn in an open channel of a linked server gets the three peer tools (`peers_list`, `peer_ask`, `peer_post`), which run inside the bridge using its own turn place; a peer ask runs one tool-free turn on open-channel memories only (`HOME-2791-1`, `HOME-2791-2`, F `discord/openrouter_tools.go`, `discord/peers.go`). The bridge holds the API key (1Password item `factory-discord-llm`) and may reach `openrouter.ai` on 443 (B `chart/templates/bridge.yaml`). Each request sets `data_collection: deny` (`HOME-2799-1`, F `discord/openrouter.go`). The bridge downloads attachments without a token, only over HTTPS from Discord's two attachment hosts, redirects included, within a shared 30-second deadline, and limits their number and size. A text file's retained prefix (up to 32 KiB per file, 64 KiB total) must be UTF-8 without a NUL byte, and goes into the prompt as JSON marked as untrusted data (F `discord/images.go`, `discord/text_files.go`). Only the system prompt tells the model not to follow text inside an image. The turn that answers a peer ask gets no attachment. Cost limits for each user and for all users persist in `factory-db`, cover peer-answer turns too, bound missing-usage image calls at 16,384 input tokens per image, and no limited turn starts before the bridge has read the earlier spend (`HOME-2799-2`, F `discord/cost_quota.go`, `discord/openrouter.go`). Only an answer to Joe can pin, start a thread, create an event, start repository research or ask for a share link (`HOME-2799-3`, F `discord/actions.go`). With `webSearch`, a turn has `web_search` and `research_start`. Each search request holds a fixed prompt and the query only, and a research run has no tool but `web_search` (`HOME-2799-4`, F `discord/web_search.go`, `discord/research.go`). The query goes on to OpenRouter's search engine, which `data_collection` does not cover. The model writes the query after it read private context, so a prompt injection can put that context in a query; only the system prompt forbids it. Web text goes back to the turn as untrusted data, and the limits on tools, actions and mentions hold for it. In an opted-in server, a turn with a known place also has `app_create`, `app_read`, `app_update`, `app_list` and `app_delete` (F `discord/apps.go`); the next row covers them | None yet |
| Discord member to session-mesh to Bosun live app (`*.jomcgi.app`) | A Discord message that asks for an app; the page that the model writes, which is script in the browser of each viewer; the state that viewers write | Authentik gives `human_operator` only to its admin groups and `discord_member` to the members of four servers, and it strips each group with the prefix `mesh-zone:` (PF `authentik/chart/factory-blueprints/factory-session-mesh.yaml`). `Mesh.Ingress.Login` drops that prefix again, so no person gets the zone group of a service. The policy lets `discord_member` reach `bosun_app` only (`projects/session-mesh/deploy/application.yaml`). Each route of that zone needs an audience, and `session-mesh` hides its hex and named routes (`projects/session-mesh/control/lib/mesh/ingress/app_routes.ex`). Only the `atenet-router` guard of the atespace `bosun-apps` admits a request to an app. The app has deny-all egress, and no viewer starts a model call. The bridge gives the tools only to opted-in servers in a known place, and derives the audience from that place (`HOME-2798-1`, F `discord/apps.go`). An app of a private channel opens for `authentik Admins` only, an update keeps the audience, and only the creator or Joe deletes an app (`HOME-2798-2`, F `discord/apps.go`, `discord/archive/apps.go`, `discord/places.go`). `app_read` returns stored HTML bounded to 64 KiB and marked as untrusted data. Truly orphaned apps (deleted channel, or private app whose channel opened) can be listed and deleted by Joe with private titles and creators omitted; active private channels are never disclosed across channels. The bridge's token goes to `session-mesh` only and follows no redirect. A page can mislead its viewers, because a model writes it from Discord text | None yet |
| Sandbox to egress gateway to broker | A prompt-injected agent | The relay verifies the actor JWT (F `broker/actorjwt/verifier.go`) and holds each turn to the models and limits of its grant (F `broker/v2grants/store.go`); a GitHub token names one repository and its permissions (F `broker/github/app.go`), and of the workers only `author-apply` and `review-apply` get one (F `chart/templates/broker-network-policy.yaml`, `review-broker.yaml`), and both may reach `github.com` on 443 to fetch commits (F `chart/templates/v2-workers.yaml`); the only Secrets that the broker writes are its grant and `github-git` (F `chart/templates/broker-admission.yaml`); the push guard accepts only `author-apply` (F `chart/templates/push-guard.yaml`) and scans each new blob (F `push-guard/pre-receive`); a second broker holds the reviewer App key (F `chart/templates/review-broker.yaml`); ESO mints Dependabot tokens in `factory-credentials`; the gateway limits the Workers AI token to named run paths (PF `substrate/resources/atenet-egress-config.yaml`) | None yet |
| Review of a PR | The PR under review | Rules come from the base branch, and a publish reads them again (F `v2/worker/review/rules.go`, `activities.go`); the prompt quotes the text of the PR as untrusted data (F `v2/worker/review/prompt.go`); a checkout of the whole repository is on in deploy values (`v2.review.fullCheckout`, F `deploy/values.yaml`); the turn reports findings, and the code computes the verdict (F `v2/worker/review/policy.go`, `verify.go`); a Claude model reviews the changes of the Codex coder, and Codex does while Claude has no quota, with the changed files alone and no file that controls an agent (F `v2/worker/review/reviewers.go`); the reviewer App differs from the author App (F `broker/config/config.go`), and its write token for PR comments never leaves its broker (F `broker/github/comments.go`) | STPA stale (`projects/home-cluster/platform/STPA.md`) |
| Bosun page to the render gate | A page: HTML and script that a model wrote | The browser runs with no sandbox of its own, so gVisor is the sandbox between the page and the node; the pod has no egress, no ServiceAccount token and no Secret, and only the artifact service reaches it (`HOME-2682-1`, B `chart/templates/gate.yaml`); each page gets its own process and browser, with limits of time and memory (F `discord/gate/child.mjs`). The gate checks how a page looks. An empty list of faults is no security result, because a page with script of its own can write its own report ([gate README](../projects/factory/discord/gate/README.md)) | None yet |
| Shared data plane: Postgres, Garage, Hindsight | A compromised application pod; recalled memory text | Default-deny network policy (PF `network-policy/resources/baseline.yaml`); bucket claims by authorized namespace (PF `garage/resources/claim-admission.yaml`); library workload defaults (LIB `chart/templates/_workloads.tpl`) | None yet |
| Workstation node | A home LAN device; an operator session | Secrets encrypted at rest (FC `nodes/k3s-config.yaml`); nodes hold no `ghcr.io` credential (FC `nodes/registries.yaml`); pods meet the baseline Pod Security level outside the exempt namespaces (FC `nodes/pod-security.yaml`); agent workers and `garage-snapshots` isolate to `factory.jomcgi.dev/agents=true` nodes (`atelet` runs on all nodes); `t3.jomcgi.dev` relays to the operator workstation over a VAP-guarded `/run/t3-cluster` Unix socket | None yet |
| Workstation to the storyboard's T3 usage ingest to the public story | The token counts and model names of T3 sessions; an operator session | The pod listens on its loopback, and only the node session may forward a port to it (PF `kube-access/resources/sessions.yaml`); the policy of the pod has no ingress rule and allows egress to Garage only, and its one credential is a key that can only write the bucket of this usage (`HOME-2750-2`, `projects/factory-storyboard/chart/templates/ingest.yaml`). The pod and the publisher both refuse an unknown field and each text that is not a day, a time or a model name of a fixed list, and the story gets only sums and the newest day (`HOME-2750-1`, `projects/factory-storyboard/t3_usage_source.py`) | None yet |
| Workstation to the client endpoint of NativeLink | Bazel actions, cache reads and CAS uploads; an operator session | Only the node session may forward a port, and only to the pod `nativelink-session-forward-0` (PF `kube-access/resources/sessions.yaml`). The pod listens on its loopback, relays to one fixed upstream and holds no credential (PF `nativelink/resources/session-forward.yaml`). Its policy has no ingress rule and allows egress to NativeLink `:50051` and DNS only (PF `nativelink/resources/network-policy.yaml`). That port has a read-only Action Cache, a CAS that verifies each upload, and the scheduler of the worker pool that CI shares (PF `nativelink/resources/server.json5`). The writable Action Cache port `:50052` admits the worker pods only (PF `nativelink/resources/network-policy.yaml`). Fork pull requests start no job on this pool (`.github/workflows/pr-checks.yml`) | None yet |
| Workstation to the Bazel session server | Commands, commits and changed files; an operator session | Only the node session may forward a port, and only to the pod `bazel-remote-session-forward-0` (PF `kube-access/resources/sessions.yaml`). The pod listens on its loopback, relays to one fixed upstream and holds no credential; its policy has no ingress rule and allows egress to `bazel-remote` `:8080` and DNS only (PF `substrate/scaleset-bridge/deploy/remote-forward/session-forward.yaml`). The server accepts requests without credentials, so its policy admits that pod only. A command runs in a gVisor actor with the egress of an untrusted PR runner (PF `substrate/scaleset-bridge/deploy/remote-values.yaml`) | None yet |
| jomcgi-site Worker as the public output path | Data that the factory publishes | The `data/sources.json` list of published objects ([jomcgi-site README](../projects/jomcgi-site/README.md)); `public_content.py` in the CI Format stage | None yet |
| clinical-calc Worker (`lacalc.jomcgi.app`) as a public calculator | Requests from anyone on the internet; the release that the deploy Job publishes | The Worker serves static files and runs no script (`projects/clinical-calc/wrangler.jsonc`), and the calculation runs in the browser. Two Jobs have one egress host each: the deploy Job reaches only `api.cloudflare.com`, and the PostSync check Job holds no credential and reaches only `lacalc.jomcgi.app` (`projects/clinical-calc/chart/values.yaml`, `chart/templates/workloads.yaml`). Admission lets namespace `clinical-calc` read the Cloudflare token item `jomcgi-app-cloudflare` and the image pull item, and no other (PF `onepassword/admission.yaml`). The check compares the asset names of each page, the policy header and the bytes of the WebAssembly file with the build, and a difference fails the sync (`projects/clinical-calc/check.mjs`) | None yet |

The factory has no STPA security lens yet.

## Open findings

Findings are recorded privately. Fix work is in the itsaplan project HOME.
