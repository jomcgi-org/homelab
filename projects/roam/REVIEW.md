Includes: projects/home-cluster/platform/REVIEW.md

# Review: Pi Roam (Stage R1)

- Keep `@earendil-works/pi-roam` pinned by exact version and hash in `package.json` and `pnpm-lock.yaml`, excluded from automatic Renovate updates.
- Keep `roam` isolated with zero raw model provider credentials, zero cluster RBAC (`automountServiceAccountToken: false`), and zero outbound internet egress (egress limited strictly to `roam-broker/roam-broker:8080`).
- Keep `roam-broker` in its own `roam-broker` namespace with zero external ingress (`ClusterIP` only), ingress restricted to `roam/roam:8080`, egress restricted to `openrouter.ai:443`, an explicit model allowlist, and `provider.data_collection: deny`.
- Keep widget frame responses under strict CSP (`connect-src 'none'`, `sandbox allow-scripts allow-modals`) and invite links disabled behind Authentik.
