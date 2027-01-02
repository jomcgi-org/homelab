# Pi Roam (`projects/roam`)

Isolated Stage R2 deployment of `@earendil-works/pi-roam` (`1.11.0`, pinned) as a multiplayer UI and shared-state host behind Envoy Gateway and Authentik, with zero local model or mesh credentials, house visual widget guidelines, and cluster-internal model + `ate-mesh` MCP proxying through `roam-broker`.

```mermaid
flowchart LR
  Browser["Browser (desktop / 390px phone)"] -->|"Authentik OIDC"| Edge["Envoy Gateway (edge)"]
  Edge -->|"X-Roam-User / Name / Groups + WS"| Proxy["roam proxy (0.0.0.0:8799)"]
  Proxy -->|"X-Roam-Proxy-Secret (127.0.0.1:8798)"| Roam["pi-roam 1.11.0 (Node 26, SQLite PVC)"]
  Roam --- Plugin["homelab.edgeauth plugin"]
  Roam -->|"HTTP :8080 (models.json + mcp.json, zero raw keys)"| Broker["roam-broker (ns: roam-broker)"]
  Roam -.->|"SQLite PVC, read-only"| Backup["roam-backup CronJob"]
  Backup -->|"S3 :3900 (key for one bucket)"| Garage["Garage bucket roam-backups"]
  Live["live-app actors (ns: live-apps)"] -->|"HTTP :8081, actor JWT written by atenet-egress"| Broker
  Broker -->|"HTTPS :443 (allowlist + data_collection:deny)"| OR["openrouter.ai"]
  Broker -->|"HTTP :4000 /mcp (projected SA JWT, zone roam_ui)"| Mesh["session-mesh (ns: session-mesh)"]
```

## Components

| Component | Code | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| `proxy.mjs` | `projects/roam/proxy.mjs` | Exposes `0.0.0.0:8799`, `/healthz`, `/readyz`, refuses a path that is not in canonical form, enforces `Host`, disables invites, owner sign-in, and device links, redacts bootstrap owner tokens from logs, tightens widget frame CSP (`connect-src 'none'`), and supervises `pi-roam` on `127.0.0.1:8798`. | HTTP and WebSocket traffic from `edge-proxy` | Per-boot random `PI_ROAM_PROXY_NONCE` (pod-local only) |
| `backup.mjs` | `projects/roam/backup.mjs` | Runs in the CronJobs of `chart/templates/backup.yaml` with the image of the host. Copies the stores of the running host with SQLite's backup API, checks a copy, and stages it for the next start ([README](README.md#backup-and-restore)). | Stores that the host wrote | None. The `rclone` container beside it holds a Garage key for `roam-backups` only: read-write for the backup, read-only for the restore and its drill. No container has both a key and the volume. |
| `plugins` | `projects/roam/plugins` | `homelab.edgeauth` advertises `PI_ROAM_PUBLIC_HOST`, redirects signed-out browsers to `/_pi-roam/sign-in/authentik/`, maps verified Edge headers to Pi Roam sign-ins, checks the person and the groups of each request and each new connection that has a token, and exposes `revoke-authentik`. | Request headers from proxy | None (verifies `PI_ROAM_PROXY_NONCE`) |
| `broker` | `projects/roam/broker` | Isolated Go cluster-internal broker in namespace `roam-broker` (`replicas: 1`). Enforces OpenRouter model allowlist and `provider.data_collection: deny`, proxies Streamable HTTP `/mcp` to `session-mesh` with a pod-bound projected ServiceAccount token (`roam_ui`), and admits Cilium ingress from `roam` to `:8080`. The optional `:8082` listener lets Home Manager call Chat Completions and Messages with the same model policy and concurrency limit. It has no MCP or model list endpoint. The listener on `:8081` serves only the Messages API to Substrate actors of atespace `live-apps`, with an actor JWT for audience `roam-broker`. With `actorAuth.meter.enabled` (off by default), each call on `:8081` goes on the budget of the user whose request caused it ([steps](../live-app/ARCHITECTURE.md#step-2-bill-the-user)). | JSON inference and MCP calls from `roam`, Messages calls from [live apps](../live-app/ARCHITECTURE.md) | `factory-discord-llm` (OpenRouter key) and projected `session-mesh-service` SA token |
| `chart` | `projects/roam/chart` | Single-replica Deployment (`strategy: Recreate`) with `local-path` SQLite PVC, `automountServiceAccountToken: false`, `readOnlyRootFilesystem: true`, Cilium NetworkPolicy (ingress from `edge-proxy:8799`, egress only to `roam-broker:8080`), and `ReferenceGrant` for `edge`. | None | GHCR pull secret only |
| `deploy` | `projects/roam/deploy` | ArgoCD Application (`replicas: 1` for Stage R0) with PodSecurity `restricted` and `argocd_app` content-rule validation. | None | None |
| `fixtures` | `projects/roam/fixtures` | Self-contained Survey proof widget (`r0-survey-widget.html`) on `BlockHost` (`pi.state`, `pi.presence`, `pi.send`) for 390 px conformance testing. | Widget state | None |

## Trust boundaries

- **Backups stay apart:** The backup pods have their own ServiceAccount and Cilium policy, and may dial only the Garage S3 API. The Roam pod holds no Garage key and cannot reach Garage.
- **Edge and broker only:** Only `edge/edge-proxy` may reach `roam:8799`, and `roam` may dial only `roam-broker/roam-broker:8080` (zero internet egress, zero raw provider keys, zero Kubernetes API access).
- **Two callers, two ports:** `roam` reaches only `:8080` of the broker, and the Substrate egress gateway reaches only `:8081`. A live app gets no MCP proxy, model list or chat completions. Both callers share the model allowlist and the 8 call slots.
- **No unsandboxed agents:** Pi Roam ships without agent sandboxing in `1.11.0`, so `/etc/pi/pi.json` (Linux device policy) hard-denies `pi.tools` (`read`/`write`/`edit`/`bash`), terminals, SSH, Radius, and backup plugins, and locks `pi.mcp.server` to the administrator-listed `ate-mesh` HTTP endpoint (`make: "listed"`, blocking `stdio` MCP servers). Model providers load from the `pi` config layer (`/etc/roam/pi/server/default/models.json`) because the admin layer rejects literal non-secret placeholder keys and `pi.shell-env` is denied; Cilium default-deny egress still confines all model traffic strictly to `roam-broker` under a curated allowlist and `provider.data_collection: deny`, and live coordination bridges through `roam-broker/mcp` into `session-mesh` under the non-admin `roam_ui` zone (cannot reach `intsec`).
- **Built-in guidance:** Read-only `AGENTS.md`, `skills/` (`multiplayer-widget`, `ate-mesh`), and slash-command `prompts/` (`/widget`, `/redesign`, `/mesh`, `/board`) are baked into `/etc/roam/pi/` and mirrored into `~/.config/pi/` on boot by `proxy.mjs`. Their colours and font stacks are generated blocks from `projects/shared/design-system/`, which `tokens_test` compares with the source.
- **Strict widget CSP:** Both Envoy (`edge` route) and `proxy.mjs` overwrite `/x/pi.html-widgets/frame/*` `Content-Security-Policy` to enforce `connect-src 'none'` and restrict external assets to `https://artifact.jomcgi.dev/_lib/`.
- **Exact pin:** `@earendil-works/pi-roam` and its transitive graph (Chord, Durable, Elanor) are pinned in `projects/roam/pnpm-lock.yaml` and excluded from Renovate automatic updates.

## Member rules

These rules must hold before the group of a Discord server gets access. `PI_ROAM_ALLOWED_GROUPS` is empty until then. `members.test.mjs` shows each result on Pi Roam 1.11.0 in the pod alone, without the edge. A comment with `GAP` marks each line where the host permits more than the rule.

| Rule | Result on 1.11.0 | Test |
| --- | --- | --- |
| Two members share the state of a widget, also after a reconnect. | Holds | `a change by one member appears for another` |
| Each server has one workspace, and its group has one role there. | Holds with a setting: an administrator gives the group the role Viewer. The host knows the group after the first sign-in that names it. | `a member of another server has no access` |
| A member changes the state of widgets and does nothing else. | Holds with workspace settings and accepted `1.11.0` limits ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2620#comment-37763)). A Viewer makes nothing, calls no model, calls no MCP tool, and cannot redeem a device link (`proxy.mjs` blocks `/_pi-roam/sign-in/link/` and `/_p4/sign-in/link/` with `403`). Before admitting a Discord server group, set "Inherit things" off on that server workspace (hides `ate-mesh`) and keep admin agent sessions outside shared server workspaces. Accepted upstream `1.11.0` Viewer limits: self-rename (`Person.renamePerson`), reading `ShareList`, and reading members of their own group. | `the rights of a member` |
| Removal ends the session. | Holds with `revoke-authentik`, after the group is gone in Authentik. The command ends each sign-in of the person, also one from a device link, and closes each connection within 5 s. Administrators share one person, so the command signs all of them out. Without the command, the host refuses each new connection and each request that has a token but no permitted group. A connection that is already open keeps its rights until the person makes such a request, and stays open after it. | `removal ends the session` |
| A person who loses one of two groups loses its rights. | Holds from the next request or connection with a token: the host then replaces the groups of the person, also for a connection that is already open. The groups are only as new as the headers from the edge. A former administrator gets no access and revokes owner sign-ins (closing open admin sockets), because the host knows that identity as its owner; promoting a member to administrator revokes the previous member's sign-ins first. | `a person who keeps another group`, `a former administrator is no owner`, `promotion revokes the previous member sign-ins` |
| Invites stay off. | Holds. The proxy refuses a path that is not in canonical form with 400, so the host reads the same path that the proxy compares. | `invites stay off` |
| A widget frame reaches no outside origin. | Does not hold for WebRTC (HOME-2626): the policy header does not stop a peer connection. The browser refuses each other channel that `widget-frame.test.mjs` tries. A preconnect is not proven, because the Chromium of the test makes none. | `reaches an outside origin by WebRTC only` |

## Direction

Stage R0 proves the isolated host, Authentik sign-in, strict widget CSP, memory footprint, and Survey widget rendering before Stage R1/R2 (Bosun/`ate-mesh` bridge and one-server Discord pilot).
