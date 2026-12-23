# Review: personal-mcp

Includes: projects/home-cluster/platform/REVIEW.md

- **Zero external ingress.** Do not add an `HTTPRoute`, `Gateway`, `SecurityPolicy`, `ReferenceGrant`, `Ingress`, Cloudflare Tunnel, or Authentik client for `personal-mcp` without explicit approval from Joe.
- **One caller.** Only Bosun's homelab atespace may call `personal-mcp` (`HOME-1936-1`). Do not add an atespace to `actorJwt.atespaces`, or name `personal-mcp` in the `mcpServers` of another Bosun pool, without explicit approval from Joe.
- **ClusterIP and Cilium isolation.** Keep the Service type as `ClusterIP` on port 8080 only, never exposing admin port 9090. Keep `CiliumNetworkPolicy` ingress restricted to `ate-system/atenet-egress` and egress restricted to `home-assistant` and `ate-system/ate-idp-server`.
- **Read-only Home Assistant API.** Keep the client restricted to read-only `GET` requests against Home Assistant; reject any tool that calls Home Assistant write or service-invocation endpoints without a separate reviewed change.
- **Campaign facts.** `campaign_sessions` returns a campaign's name and its session start and end. Do not add another fact, such as a player or character name, without explicit approval from Joe.
