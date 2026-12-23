# session-mesh

The Elixir/OTP control plane connects live agents and controls access to sandbox endpoints.
It runs locally with Docker Compose or on Kubernetes with Helm. Design and trust boundaries: [ARCHITECTURE.md](ARCHITECTURE.md), [RFC 1](../../docs/rfc-001-live-session-mesh.md), and [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md).

## Quickstart

From this directory, run Docker Compose with ports 4000 and 8080 free.
Use the public fixture credentials only on your laptop.

```bash
docker compose -f examples/docker-compose.yml up --build -d --wait
curl -fsS http://127.0.0.1:4000/healthz
docker compose -f examples/docker-compose.yml exec session-mesh ./mesh dev coordination
docker compose -f examples/docker-compose.yml exec session-mesh ./mesh dev ingress
curl -fsS -H 'x-mesh-authorization: Bearer dev-coder' http://dev-00000000000000000000000000000001.apps.localhost:8080/
```

The two CLI checks run isolated scenarios. Coordination checks discovery, ask, reply, reverse denial and acknowledgement.
Ingress checks access, denial, stream revocation and policy explanation.
The last request uses Envoy 1.40.2 and the gRPC runtime fixture.

## Inputs

| Input                                | Where it comes from                                                                       | Used for                                                   |
| ------------------------------------ | ----------------------------------------------------------------------------------------- | ---------------------------------------------------------- |
| `MESH_CONFIG`                        | [Coordination](examples/coordination.yaml) or [local ingress](examples/ingress.yaml) YAML | Select the listeners, adapters, limits and extensions      |
| `MESH_POLICY`                        | [Example policy](examples/multi-zone-policy.yaml)                                         | Set directed rules and admin zones for each tenant         |
| `MESH_CREDENTIAL`                    | Runtime credential for a tenant admin                                                     | Authorize `mesh explain`                                   |
| `x-mesh-authorization`               | `Bearer <credential>` on `POST /mcp` and sandbox requests                                 | Authenticate the caller with `RuntimeService.VerifyCaller` |
| `MESH_METER_DATA_DIR`                | Writable directory per broker                                                             | Keep the attempt journal across restarts                   |
| `cluster.distributionTls.secretName` | Kubernetes Secret with `tls.crt`, `tls.key`, `ca.crt` and `cookie`                        | Authenticate OTP peers in one region                       |

## Operate

### Build and check the release

From the repository root, run the verification targets on the remote build workers.

```bash
ci test -- //projects/session-mesh/control:release_boot_smoke //projects/session-mesh/chart:chart_test
```

The smoke target builds `:release_tar`. The tarball contains `/opt/session_mesh`. The release uses `include_erts: false` and needs the matching OTP runtime on `PATH`.
The smoke test installs OTP, starts the release and requires HTTP 200 from `/healthz` on port 4000.

For a standalone build, install Elixir 1.18, OTP 27 and `protoc`.
Run `mix deps.get`, `mix test`, then `mix escript.build` from `control/`.

### Deploy the control plane

1. Build or select an image with the release and OTP. Set its repository and tag in [the chart values](chart/values.yaml).
2. Create the region's Secret. Issue one SPIFFE URI SAN per certificate, such as `spiffe://mesh.local/region/eu-west-1/node`.
3. Set `adapters.runtime.endpoint` and `policy.tenants` in a values file. The default policy grants no access.
4. Run `helm upgrade --install mesh ./chart -f my-values.yaml`.
5. Check `kubectl rollout status statefulset/mesh-session-mesh`.

The [chart](chart/) starts three replicas. Its network policy accepts HTTP from the namespace and distribution traffic from peer pods.
Use one release per region. Set `cluster.distributionTls.enabled=false` only for isolated tests. This disables distribution.

### Keep meter data across restarts

1. Start `meter-adapter` with `-listen=:50052` and `-postgres-dsn` set to a PostgreSQL connection string.
2. Set `adapters.meter.endpoint` to the gRPC address. Enable `extensions.meter.enabled`.
3. Keep `extensions.meter.outbox.persistent` enabled for a separate claim per broker.

The adapter creates its ledger tables at startup. Without a DSN it uses memory.
The [Compose example](examples/docker-compose.yml) keeps PostgreSQL and the broker journal in separate named volumes.
Run `docker compose -f examples/docker-compose.yml down` to stop the local services and keep the data.

### Explain a policy decision

Set `MESH_CONFIG`, `MESH_POLICY` and `MESH_CREDENTIAL`. Run `./mesh explain --tenant <tenant-id> <source> <target>` from `control/`.
Prefix a runtime route ID with `route:`.

### Run benchmarks

Follow the [benchmark guide](benchmarks/README.md) to measure model actions, compare ingress modes and run the 24-hour soak.

## Troubleshooting

| Symptom                                                    | Cause                                         | Fix                                                                                        |
| ---------------------------------------------------------- | --------------------------------------------- | ------------------------------------------------------------------------------------------ |
| A local sandbox name does not resolve                      | The resolver lacks wildcard localhost support | Add `--resolve dev-00000000000000000000000000000001.apps.localhost:8080:127.0.0.1` to curl |
| MCP returns HTTP 401                                       | The credential is absent or expired           | Set the mesh header. Recreate the local runtime fixture after its two-day expiry           |
| A policy reload or explanation returns `audit_unavailable` | The audit sink is down                        | Restore the sink before retrying the operation                                             |
| An MCP call returns HTTP 429                               | A session, payload or mailbox limit applies   | Drain the inbox with `ack` or adjust the limit                                             |
