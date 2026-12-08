# Review: personal-mcp

Includes: projects/home-cluster/platform/REVIEW.md

- **Zero external ingress.** Do not add an `HTTPRoute`, `Gateway`, `SecurityPolicy`, `ReferenceGrant`, `Ingress`, Cloudflare Tunnel, or Authentik client for `personal-mcp` without explicit approval from Joe.
- **ClusterIP and Cilium isolation.** Keep the Service type as `ClusterIP` on port 8080 only, never exposing admin port 9090. Keep `CiliumNetworkPolicy` ingress restricted to `ate-system/atenet-egress` and egress restricted to `home-assistant` and `ate-system/ate-idp-server`.
- **Read-only Home Assistant API.** Keep the client restricted to read-only `GET` requests against Home Assistant; reject any tool that calls Home Assistant write or service-invocation endpoints without a separate reviewed change.
