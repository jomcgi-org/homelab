Includes: projects/home-cluster/platform/REVIEW.md

# Review: Pi Roam (Stage R2)

- Keep `@earendil-works/pi-roam` pinned by exact version and hash in `package.json` and `pnpm-lock.yaml`, excluded from automatic Renovate updates.
- Keep `roam` isolated with zero raw model or mesh credentials, zero cluster RBAC (`automountServiceAccountToken: false`), `pi.tools`/`pi.terminals` disabled, and zero outbound internet egress (egress limited strictly to `roam-broker/roam-broker:8080`).
- Keep `roam-broker` in its own `roam-broker` namespace with zero external ingress (`ClusterIP` only), ingress restricted to `roam/roam:8080`, egress restricted to `openrouter.ai:443` and `session-mesh/session-mesh:4000`, an explicit model allowlist, `provider.data_collection: deny`, and a pod-bound projected ServiceAccount token (`roam_ui`, non-admin, no `intsec` access) for `/mcp`.
- Keep widget frame responses under strict CSP (`connect-src 'none'`, `sandbox allow-scripts allow-modals`) and invite links disabled behind Authentik.
