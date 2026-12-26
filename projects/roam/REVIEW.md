Includes: projects/home-cluster/platform/REVIEW.md

# Review: Pi Roam (Stage R2)

- Keep `@earendil-works/pi-roam` pinned by exact version and hash in `package.json` and `pnpm-lock.yaml`, excluded from automatic Renovate updates.
- Keep `roam` isolated with zero raw model or mesh credentials, zero cluster RBAC (`automountServiceAccountToken: false`), `/etc/pi/pi.json` device policy denying `pi.tools`/`pi.terminals`/`pi.backup` and locking `pi.mcp.server` (`make: "listed"`, HTTP `roam-broker` only), and zero outbound internet egress (egress limited strictly to `roam-broker/roam-broker:8080`).
- Keep `roam-broker` in its own `roam-broker` namespace with zero external ingress (`ClusterIP` only), ingress restricted to `roam/roam:8080` and (on the separate actor listener) `ate-system/atenet-egress:8081`, egress restricted to `openrouter.ai:443`, `session-mesh/session-mesh:4000`, and `ate-system/ate-idp-server:8443` (JWKS), an explicit model allowlist, `provider.data_collection: deny` on every inference path, isolated concurrency slots per listener, Substrate Actor JWT authentication (`aud=roam-broker`, `atespace=live-apps`) exposing Messages only on `:8081`, and a pod-bound projected ServiceAccount token (`roam_ui`, non-admin, no `intsec` access) for `/mcp` on `:8080` only.
- Keep widget frame responses under strict CSP (`connect-src 'none'`, `sandbox allow-scripts allow-modals`) and invite links disabled behind Authentik.
