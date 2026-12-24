# Authentik Edge Sign-In

Signs Pi Roam browsers in from verified Envoy Gateway Authentik headers (`X-Roam-User`, `X-Roam-Name`, `X-Roam-Groups`) guarded by a pod-local proxy secret (`X-Roam-Proxy-Secret`), advertises `PI_ROAM_PUBLIC_HOST`, checks WebSocket caller identity on `LinkOpened`, and exposes the `revoke-authentik` server command.
