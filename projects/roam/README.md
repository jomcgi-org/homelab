# Pi Roam (`projects/roam`)

Isolated Stage R0 deployment of `@earendil-works/pi-roam` (`1.11.0`, pinned) behind Authentik and Envoy Gateway on `roam.jomcgi.dev`.
See [ARCHITECTURE.md](ARCHITECTURE.md) for trust boundaries and component roles.

## Stage R0 scope

- Runs a single-replica Deployment (`strategy: Recreate`) with a SQLite PVC, Wolfi `nodejs-26` (`26.15.1`), `runAsNonRoot: true`, `readOnlyRootFilesystem: true`, `automountServiceAccountToken: false`, and zero egress.
- Connects zero model providers and disables `pi.radius`, `pi.ssh`, `pi.ports`, `pi.terminals`, `pi.coding`, `pi.mcp`, `pi.git`, `pi.vcs`, `pi.shell-env`, `pi.agent-to-agent`, `pi.subagents`, `pi.onboarding`, and `pi.debug`.
- Authenticates browsers from Envoy Gateway's verified Authentik headers via the bundled `homelab.edgeauth` plugin (`authentik Admins` only in R0).
- Tightens `/x/pi.html-widgets/frame/*` CSP to `connect-src 'none'` and allows pinned assets only from `https://artifact.jomcgi.dev/_lib/`.

## Local validation

```bash
ci test -- //projects/roam/...
```

## Activation (two-step rollout)

1. PR 1 merges the image, plugin, chart (`replicas: 0`), Authentik redirect URI, and `edge-admission` rules so CI publishes `ghcr.io/jomcgi/homelab/projects/roam/image` and the `roam` chart.
2. After `chart-version-bot` writes back the published chart version, PR 2 sets `replicas: 1`, enables `roam` in `projects/home-cluster/platform/edge/chart/values.yaml`, and adds `roam.jomcgi.dev` to `projects/home-cluster/platform/edge-tunnel/resources/route.yaml`.
