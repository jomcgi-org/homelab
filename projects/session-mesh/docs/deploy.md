# Deploying and operating ate-mesh

Production setup for the Helm chart, regional TLS and key rotation, PostgreSQL persistence, gRPC adapters, and policy debugging.
For ingress routing and spend APIs, see [docs/ingress.md](ingress.md) and [docs/metering.md](metering.md).

## Inputs

| Input | Source | Purpose |
| --- | --- | --- |
| `MESH_CONFIG` | [Coordination](../examples/coordination.yaml) or [ingress](../examples/ingress.yaml) YAML | Listeners, adapters, limits, and extensions |
| `MESH_POLICY` | [Multi-zone policy](../examples/multi-zone-policy.yaml) | Directed rules and admin zones per tenant |
| `MESH_CREDENTIAL` | Tenant admin runtime credential | Authenticates `mesh explain` |
| `MESH_CONTROL_URL` | Control plane base URL | Resolves live actors for `mesh explain` |
| `x-mesh-authorization` | `Bearer <credential>` on `/mcp` and sandbox requests | Verified via `RuntimeService.VerifyCaller` |
| `MESH_METER_DATA_DIR` | Writable volume per broker pod | Persists the pre-dispatch attempt journal across restarts |
| `cluster.distributionTls.secretName` | Regional Secret (`tls.crt`, `tls.key`, `ca.crt`) | Mutual TLS between BEAM peers in one region |
| `replyKeys.secretName` | Kubernetes Secret (`keys.json`) | Shared signing key ring for reply tokens across replicas |

## Build and verify the release

Run the release boot smoke test and Helm chart validation from the repository root:

```bash
ci test -- //projects/session-mesh/control:release_boot_smoke //projects/session-mesh/chart:chart_test
```

`:release_tar` packages `/opt/session_mesh` with `include_erts: false`, so the target image must provide the matching OTP runtime on `PATH`. The smoke test boots the release and checks HTTP 200 on `http://127.0.0.1:4000/healthz`.

For a standalone build outside Bazel, install Elixir 1.18, OTP 27, and `protoc`, then run from `control/`:

```bash
mix deps.get && mix test && mix escript.build
```

## Deploy the control plane

Select a release image in [chart/values.yaml](../chart/values.yaml).

### Single replica (dev or small footprint)

```bash
helm upgrade --install mesh ./chart --set replicaCount=1
kubectl rollout status statefulset/mesh-session-mesh
```

With `replicaCount=1`, the chart disables BEAM distribution and omits the PodDisruptionBudget. The in-memory mailbox uses an ephemeral reply key, so pod restarts invalidate outstanding reply tokens unless you set `replyKeys.secretName`.

### Regional deployment (3+ replicas)

The chart defaults to three replicas. Provision the [regional secrets](#regional-secrets-and-key-rotation) before installing or scaling above one replica, then supply `adapters.runtime.endpoint`, adapter secrets, and `policy.tenants` in a values file:

```bash
helm upgrade --install mesh ./chart -f my-values.yaml
```

The default policy denies all traffic. NetworkPolicy restricts BEAM distribution ports to release peers, and restricts HTTP to peers and same-namespace pods matching `networkPolicy.httpClientSelector` (by default, label `/mcp` client pods with `session-mesh.io/client: "true"`).

## Regional secrets and key rotation

Run one Helm release per region. Distribution TLS activates automatically at two or more replicas (force it on one replica with `cluster.distributionTls.enabled=true`).

- **With cert-manager:** Set `cluster.distributionTls.autoProvision.enabled=true` to generate a regional CA, peer certificate, and cookie Secret. You can also enable `autoProvision.certManager.enabled` or `autoProvision.cookie.enabled` individually; with either flag enabled, `cookieSecretName` defaults to `<fullname>-dist-cookie`. Helm reuses the generated cookie Secret across upgrades and retains it on uninstall. Because offline GitOps renderers cannot look up an existing cookie Secret, leave cookie auto-generation off in GitOps and supply the cookie separately.
- **Manual TLS:** Put `tls.crt`, `tls.key`, and `ca.crt` in `mesh-dist-tls` with one SPIFFE URI SAN per certificate matching `cluster.dataRegion` (for example, `spiffe://mesh.local/region/eu-west-1/node`). Supply the BEAM cookie in the `cookie` key of the same Secret, or point `cluster.distributionTls.cookieSecretName` (and `cookieSecretKey`, default `cookie`) to a separate Secret.

### Shared reply signing keys

Every replica in a region needs the same `keys.json` in `replyKeys.secretName` (`mesh-reply-keys` by default when distribution is on). Format it as JSON (`{"keys": [{"kid": "v1", "key": "<base64-32B>"}]}`) or one `kid:base64` entry per line, giving each key a unique `kid` and generating 32 random bytes with `openssl rand -base64 32`. You can clear `replyKeys.secretName` only at zero replicas or with distribution disabled.

The first key signs new tokens; all listed keys verify existing ones. Replicas load `keys.json` at startup. To rotate without dropping active reply tokens, finish each rollout before starting the next step:

1. Append the new key after the active key and roll all replicas.
2. Move the new key to the first position and roll all replicas again.
3. Wait at least the longest token lifetime after the final replica restarts.
4. Remove the old key and roll once more.

## Persistent mailboxes and routes

By default, session inboxes and pending asks stay in memory and are lost on replica restart. To persist them:

1. Ensure every replica is running a release that supports `adapters.mailboxStore`.
2. Set `adapters.mailboxStore.backend=postgres`, `adapters.mailboxStore.dsnSecretName`, and `replyKeys.secretName`.

`mailboxStore` accepts the same PostgreSQL DSN options as `routeStore` (SCRAM-SHA-256, `sslmode` values `disable`, `prefer`, `require`, `verify-ca`, `verify-full`, and `sslrootcert` for a private CA) and may target a separate database. If PostgreSQL is unreachable, the control plane refuses messages it cannot persist.

For durable route storage (`disk` or `postgres`), see [docs/ingress.md](ingress.md#readable-and-named-routes).

## Connect gRPC adapters

Start `kubernetes-adapter`, `substrate-adapter`, or `meter-adapter` with `-tls-cert` and `-tls-key` covering the endpoint hostname. Plaintext listeners are for isolated local tests only.

Configure each client under `adapters.runtime`, `adapters.provisioner`, or `adapters.meter`:

- **Server TLS:** Set `endpoint` (`host:port`) and `tlsSecretName` (Secret containing `ca.crt`). The chart mounts it read-only and sets `MESH_*_TLS_CA_FILE`.
- **Mutual TLS:** Pass `-tls-ca` to the adapter server, set `tlsMtls=true`, and include `tls.crt` and `tls.key` in the client Secret.
- **Bearer auth:** Set `authSecretName` (key `authSecretKey`, default `token`) and pass the same token to the adapter via `MESH_ADAPTER_AUTH_TOKEN`. Live backends require this bearer even when mTLS is enabled.

### Per-pod projected tokens for meter holders

When the meter binds each reservation to a single broker pod, set `adapters.meter.projectedTokenAudience` (for example, `session-mesh-meter`). Kubernetes projects a distinct, short-lived ServiceAccount token into each replica at `/var/run/secrets/mesh-meter/token` and rotates it before expiry.

The broker reads `MESH_METER_AUTH_TOKEN_FILE` on every RPC (taking precedence over `authSecretName`) and fails closed if the file is missing or empty. Configure the homelab `broker-meter` with `--kube-tokenreview-url`, `--kube-ca`, `--kube-bearer-file`, `--token-audience`, `--broker-namespace`, and `--broker-service-account` to bind callers to their `authentication.kubernetes.io/pod-name` holder identity. The standalone `meter-adapter` uses a single shared bearer token.

## Optional frontends

Enable `extensions.acp.enabled` for user ACP threads or `extensions.room.enabled` for multiplayer room events. Both keep state in local node ETS with no cross-replica sync or failover. Run them on one replica, or explicitly acknowledge non-HA behavior above one replica by setting `extensions.acp.allowNonHaMultiReplica=true` or `extensions.room.allowNonHaMultiReplica=true`.

## Debug policy with `mesh explain`

Export a tenant admin credential in `MESH_CREDENTIAL` and run the CLI from `control/`. Set `MESH_CONTROL_URL` (HTTPS or loopback HTTP, without `/explain`) to resolve live actors against the running cluster via `POST /explain`:

```bash
./mesh explain --tenant t1 alice bob
./mesh explain --tenant t1 --zone coder reviewer
```

Prefix a runtime route ID with `route:`. Pass `--zone` to evaluate literal zone names. Unsetting `MESH_CONTROL_URL` evaluates locally from `MESH_CONFIG` and `MESH_POLICY` without access to live session state.

## Migrate an existing Compose volume

Docker Compose only initializes the `mesh` database password when creating a new volume. If you reuse an existing volume, set `MESH_DEV_PG_PASS` to the current `mesh` password and export `MESH_DEV_METER_TOKEN`.

If an older volume lacks a SCRAM password, connect as a database admin before upgrading Compose, run `SET password_encryption = 'scram-sha-256';` followed by `\password mesh`, and enter `MESH_DEV_PG_PASS`.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Local sandbox hostname does not resolve | System resolver does not handle wildcard `*.localhost` | Pass `--resolve dev-00000000000000000000000000000001.apps.localhost:8080:127.0.0.1` to `curl` |
| `/mcp` returns HTTP 401 | Missing or expired mesh credential | Send `x-mesh-authorization: Bearer <token>`; recreate the local runtime fixture after its 2-day expiry |
| Policy reload or `explain` returns `audit_unavailable` | Audit sink is down (fail-closed per `MESH-12`) | Restore the audit sink and retry |
| `/mcp` returns HTTP 429 | Session, payload, or mailbox ceiling hit | Drain inbox messages with `ack` or raise the limit in `limits` |
| `/readyz` returns 503 with `dynamicModule.enabled=true` | Envoy module has not acquired a control-plane lease | Check Envoy sidecar logs and `/run/mesh-envoy/control.sock` permissions |
