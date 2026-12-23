# session-mesh

Elixir/OTP control plane and versioned protobuf contracts for live agent coordination and scoped sandbox ingress. Slice 1a delivers the single-node coordination core, Remote MCP HTTP server, `RuntimeService` gRPC bridge, and CLI.
Design and invariants: [RFC 1](../../docs/rfc-001-live-session-mesh.md) and [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md).

## Quickstart

```bash
ci test -- //bazel/erlang:otp_smoke //projects/session-mesh/...  # build protos and run ExUnit suite on RBE
cd projects/session-mesh/control && mix deps.get && mix test     # run standalone without Bazel (needs Elixir 1.18 + protoc)
cd projects/session-mesh/control && mix escript.build && ./mesh dev coordination  # prove discovery, ask/reply, deny, and ack
```

## Inputs

| Input | Where it comes from | Used for |
| --- | --- | --- |
| `MESH_CONFIG` | YAML config file path (optional; defaults to `Mesh.Config.default/0`) | Cluster timers, feature flags, adapter endpoints, limits, and HTTP bind settings |
| `MESH_POLICY` | YAML policy file path (optional) | Tenant directed zone rules, topic join rules, and admin scopes |
| `MESH_CREDENTIAL` | Environment variable for `mesh explain` | Authenticates the tenant-admin caller via `RuntimeService.VerifyCaller` |
| `x-mesh-authorization` | `Bearer <credential>` HTTP header on `POST /mcp` | Authenticates MCP tool callers without self-asserted body fields (`MESH-2`) |

## Operate

### Run `mesh explain`

1. Set `MESH_CONFIG`, `MESH_POLICY`, and `MESH_CREDENTIAL` for a tenant admin.
2. Run `./mesh explain --tenant <tenant-id> <source> <target>` (prefix runtime-derived route IDs with `route:`).

### Extract as a standalone repository

This directory contains zero repository-specific names or imports in Elixir code or `.proto` files. Bazel integration lives only in `control/BUILD` and `proto/mesh/v1/BUILD`.

1. Split the subtree (`git subtree split --prefix=projects/session-mesh`) into the target repository.
2. Delete the thin `BUILD` files if Bazel is not used there; `control/mix.exs` switches automatically from offline `HEX_OFFLINE=1` path deps to standard Hex packages and `protoc`.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `POST /mcp` returns HTTP `401` | Missing `x-mesh-authorization: Bearer ...` header, or an `Authorization` header carries a JWT | Send the mesh credential only in `x-mesh-authorization` |
| `mesh explain` or `Policy.reload` fails with `audit_unavailable` | Audit sink is down and the action is in `audit.fail_closed_actions` (`MESH-12`) | Restore the audit sink; live MCP traffic keeps serving while it recovers |
| `attach`, `notify`, or `ask` returns HTTP `429` | Session cap, `max_payload_bytes`, `mailbox_max_msgs`, or `mailbox_max_bytes` exceeded | Drain `mesh_inbox` with `ack` or raise the configured tenant limit |
