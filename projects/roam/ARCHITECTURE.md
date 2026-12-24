# Pi Roam (`projects/roam`)

Isolated Stage R0 deployment of `@earendil-works/pi-roam` (`1.11.0`, pinned) as a multiplayer UI and shared-state host behind Envoy Gateway and Authentik, with zero local model provider keys and zero cluster credentials.

```mermaid
flowchart LR
  Browser["Browser (desktop / 390px phone)"] -->|"Authentik OIDC (admins-only in R0)"| Edge["Envoy Gateway (edge)"]
  Edge -->|"X-Roam-User / Name / Groups + WS"| Proxy["roam proxy (0.0.0.0:8799)"]
  Proxy -->|"X-Roam-Proxy-Secret (127.0.0.1:8798)"| Roam["pi-roam 1.11.0 (Node 26, SQLite PVC)"]
  Roam --- Plugin["homelab.edgeauth plugin"]
  Roam -->|"HTTP :8080 (models.json, zero raw keys)"| Broker["roam-broker (ns: roam-broker)"]
  Broker -->|"HTTPS :443 (allowlist + data_collection:deny)"| OR["openrouter.ai"]
```

## Components

| Component | Code | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| `proxy.mjs` | `projects/roam/proxy.mjs` | Exposes `0.0.0.0:8799`, `/healthz`, `/readyz`, enforces `Host`, disables invites, tightens widget frame CSP (`connect-src 'none'`), and supervises `pi-roam` on `127.0.0.1:8798`. | HTTP and WebSocket traffic from `edge-proxy` | Per-boot random `PI_ROAM_PROXY_NONCE` (pod-local only) |
| `plugins` | `projects/roam/plugins` | `homelab.edgeauth` advertises `PI_ROAM_PUBLIC_HOST`, redirects signed-out browsers to `/_pi-roam/sign-in/authentik/`, maps verified Edge headers to Pi Roam sign-ins, checks `LinkOpened`, and exposes `revoke-authentik`. | Request headers from proxy | None (verifies `PI_ROAM_PROXY_NONCE`) |
| `broker` | `projects/roam/broker` | Isolated Go cluster-internal OpenRouter model broker in namespace `roam-broker` (`replicas: 1`). Enforces model allowlist, `provider.data_collection: deny`, body/concurrency limits, and Cilium ingress from `roam` only. | JSON inference calls from `roam` | `factory-discord-llm` (OpenRouter key, isolated in `roam-broker` namespace) |
| `chart` | `projects/roam/chart` | Single-replica Deployment (`strategy: Recreate`) with `local-path` SQLite PVC, `automountServiceAccountToken: false`, `readOnlyRootFilesystem: true`, Cilium NetworkPolicy (ingress from `edge-proxy:8799`, egress only to `roam-broker:8080`), and `ReferenceGrant` for `edge`. | None | GHCR pull secret only |
| `deploy` | `projects/roam/deploy` | ArgoCD Application (`replicas: 1` for Stage R0) with PodSecurity `restricted` and `argocd_app` content-rule validation. | None | None |
| `fixtures` | `projects/roam/fixtures` | Self-contained Survey (`house-3`) proof widget (`r0-survey-widget.html`) on `BlockHost` (`pi.state`, `pi.presence`, `pi.send`) for 390 px conformance testing. | Widget state | None |

## Trust boundaries

- **Edge and broker only:** Only `edge/edge-proxy` may reach `roam:8799`, and `roam` may dial only `roam-broker/roam-broker:8080` (zero internet egress, zero raw provider keys, zero Kubernetes API access).
- **No unsandboxed agents:** Pi Roam ships without agent sandboxing in `1.11.0`, so shell/terminal/SSH/Radius/MCP plugins stay off and all model traffic passes through `roam-broker` under a curated model allowlist and `provider.data_collection: deny`. Future coding/tool interactions bridge out to `ate-mesh` Remote MCP actors.
- **Strict widget CSP:** Both Envoy (`edge` route) and `proxy.mjs` overwrite `/x/pi.html-widgets/frame/*` `Content-Security-Policy` to enforce `connect-src 'none'` and restrict external assets to `https://artifact.jomcgi.dev/_lib/`.
- **Exact pin:** `@earendil-works/pi-roam` and its transitive graph (Chord, Durable, Elanor) are pinned in `projects/roam/pnpm-lock.yaml` and excluded from Renovate automatic updates.

## Direction

Stage R0 proves the isolated host, Authentik sign-in, strict widget CSP, memory footprint, and Survey widget rendering before Stage R1/R2 (Bosun/`ate-mesh` bridge and one-server Discord pilot).
