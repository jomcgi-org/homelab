Includes: projects/home-cluster/platform/REVIEW.md

# Review: Pi Roam (Stage R0)

- Keep `@earendil-works/pi-roam` pinned by exact version and hash in `package.json` and `pnpm-lock.yaml`, excluded from automatic Renovate updates.
- Keep `roam` isolated with zero model provider credentials, zero cluster RBAC (`automountServiceAccountToken: false`), and zero outbound internet egress in Stage R0.
- Keep widget frame responses under strict CSP (`connect-src 'none'`, `sandbox allow-scripts allow-modals`) and invite links disabled behind Authentik.
