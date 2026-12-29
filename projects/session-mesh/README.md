# session-mesh

The Elixir/OTP control plane connects live agents and controls access to sandbox endpoints.
It runs locally with Docker Compose or on Kubernetes with Helm. Design and trust boundaries: [ARCHITECTURE.md](ARCHITECTURE.md), [RFC 1](../../docs/rfc-001-live-session-mesh.md), and [RFC 1.1](../../docs/rfc-001.1-elixir-envoy-implementation.md).

## Quickstart

From this directory, run Docker Compose with ports 4000 and 8080 free.
Use the public fixture credentials only on your laptop.

For a new ledger, generate both secrets. Save them in a password manager and export them again in each new shell.

```bash
export MESH_DEV_PG_PASS="$(openssl rand -hex 32)"
dev_meter_auth="$(openssl rand -hex 32)"
export MESH_DEV_METER_TOKEN="$dev_meter_auth"
```

For an existing ledger volume, set `MESH_DEV_PG_PASS` to the current password of the `mesh` role.
Compose only sets the database password when it creates the ledger.
If the role lacks a SCRAM password, connect through the old deployment as a database administrator before upgrading.
In `psql`, run `SET password_encryption = 'scram-sha-256';` and then `\password mesh`.
Enter the value of `MESH_DEV_PG_PASS` at the prompt.
Set `MESH_DEV_METER_TOKEN` for both the broker and meter adapter through Compose.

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
| `MESH_CONTROL_URL`                   | Base URL of the running control plane                                                     | Resolve live actors for `mesh explain`                     |
| `x-mesh-authorization`               | `Bearer <credential>` on `POST /mcp` and sandbox requests                                 | Authenticate the caller with `RuntimeService.VerifyCaller` |
| `MESH_METER_DATA_DIR`                | Writable directory per broker                                                             | Keep the attempt journal across restarts                   |
| `cluster.distributionTls.secretName` | Regional Secret with `tls.crt`, `tls.key` and `ca.crt`                                    | Authenticate peers in one region                           |
| `replyKeys.secretName`               | Kubernetes Secret with the shared key set in `keys.json`                                  | Verify reply tokens across replicas                        |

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

Select a release image in [the chart values](chart/values.yaml).
For a single replica, run the following commands without creating any Secrets.

```bash
helm upgrade --install mesh ./chart --set replicaCount=1
kubectl rollout status statefulset/mesh-session-mesh
```

With one replica, the chart disables peer connections and omits the disruption budget.
The in-memory mailbox uses a temporary reply key. A restart invalidates outstanding reply tokens.
Set `replyKeys.secretName` to keep the key across restarts.

For a regional deployment, the chart defaults to three replicas.
[Configure the regional Secrets](#configure-regional-secrets) before you install or scale up.
Set `adapters.runtime.endpoint`, the adapter Secrets and `policy.tenants` in a values file.
Run `helm upgrade --install mesh ./chart -f my-values.yaml`. The default policy grants no access.

Only release peers can reach the distribution ports.
HTTP accepts peers and pods in the same namespace that match `networkPolicy.httpClientSelector`.
By default, label each `/mcp` client pod with `session-mesh.io/client: "true"`.

### Run optional frontends

Enable `extensions.acp.enabled` for user threads or `extensions.room.enabled` for room events.
Use one replica. Each frontend keeps its own ETS state on one node. A worker restart loses that state.
For multiple replicas, set `extensions.acp.allowNonHaMultiReplica=true` or `extensions.room.allowNonHaMultiReplica=true` for each enabled frontend.
Each replica still has independent threads and room membership. Neither frontend supports failover.

### Run Envoy as a sidecar

Envoy checks requests with `ext_authz`. Set `wedges.ingress.enabled=true` and `wedges.ingress.envoySidecar.enabled=true`.
The chart then adds Envoy to each pod and the Service `<fullname>-ingress` on `envoySidecar.port`.
Set `envoySidecar.xffNumTrustedHops` to the number of proxies in front of Envoy that append to `X-Forwarded-For`. A wrong count puts all callers in one rate bucket or trusts a forged address.

For browser sign-in, set the `wedges.ingress.oidc*` URLs, `oidcClientId` and `oidcClientSecretName`.
For a provider behind a private CA, set `oidcCaTrustBundleName` to a ClusterTrustBundle.

To let signed-in users start apps, list the allowed zones in `wedges.ingress.launchZones`. An empty list turns the launcher off.
The page is `https://<authHost>/.mesh/launch`. It needs browser sign-in and `adapters.provisioner`.
A user sees only the zones where the policy gives them `discover` and `route`.
A browser that opens `https://<sandboxDomain>/` goes to this page if the proxy in front of Envoy also sends the bare domain to it.
Each user can have four launches in progress.
A launch or a browser wake waits up to `limits.coldWakeTimeoutMs` for a new worker. Other requests wait up to `limits.wakeTimeoutMs`.

### Keep messages after a restart

By default a session keeps its inbox and its open asks in memory, and they go when its replica stops.
To keep them, run a release that knows `adapters.mailboxStore` on every replica. Then set `adapters.mailboxStore.backend=postgres`, and put the connection string in the Secret `adapters.mailboxStore.dsnSecretName`.
The store needs the signing keys in `replyKeys.secretName`. It has the same connection string options as the route store below, and it can use a different database.
While the database is down, the mesh refuses a message that it cannot store.

### Choose readable or fixed host names

Before you change these values, run a release that knows them on every replica.

1. Set a durable route store. The chart refuses the next steps without one, except in `localDevOnly` with one replica.
   - One replica: set `adapters.routeStore.backend=disk`. This adds a volume claim, which Kubernetes accepts only in a new StatefulSet.
   - Two or more replicas: set `adapters.routeStore.backend=postgres`, and put the connection string in the Secret `adapters.routeStore.dsnSecretName`. The store supports SCRAM-SHA-256 and the `sslmode` values `disable` (the default), `prefer`, `require`, `verify-ca` and `verify-full`. For a private CA, `sslrootcert` names a PEM file in the container.
2. For readable IDs such as `a-brave-otter`, set `wedges.ingress.routeIdFormat=words`.
3. For fixed names, set `wedges.ingress.namedRoutes.enabled=true`. List the zones that may claim an alias in `namedRoutes.claimZones`. A tenant admin may always claim one.
4. To keep a label free, add it to `namedRoutes.reservedAliases`.

The launcher opens an app on the shortest host that these values permit:

```mermaid
flowchart LR
  start[App started] --> alias{Alias enabled, permitted, and free or bound to this actor?}
  alias -- yes --> named["&lt;name&gt;.&lt;sandboxDomain&gt;"]
  alias -- no --> words{routeIdFormat=words?}
  words -- yes --> word["&lt;shard&gt;-&lt;word&gt;-&lt;word&gt;.&lt;sandboxDomain&gt;"]
  words -- no --> hex["&lt;shard&gt;-&lt;32 hex digits&gt;.&lt;sandboxDomain&gt;"]
```

The launcher may claim an alias if the zone of the app is in `claimZones` or the user is a tenant admin.
The alias or word route copies the audience and the endpoint of the actor from `LookupRoute`. If the runtime does not know the actor, or the route store refuses the name, the app opens on the next form.
A later launch reuses the same host and does not change the audience that an admin set.
These hosts have no expiry, so users can save them. A saved URL wakes a parked actor. With the `postgres` store, another replica takes over the route if its replica is gone.
An app that the runtime deletes and creates again is a new actor. Its old alias stays with the old actor until an admin rebinds it.

An agent claims an alias with the `alias` argument of the `expose` tool. Another actor that asks for it gets 409.
A tenant admin binds an alias through the control Service:

```bash
curl -X PUT "$MESH_CONTROL_URL/routes/named/preview" \
  -H "x-mesh-authorization: Bearer $MESH_CREDENTIAL" \
  -d '{"tenant": "t1", "owner_actor_uid": "uid-1", "endpoint": "web"}'
```

The mesh takes the zone of the actor from its live session, or from the runtime with `LookupRoute`. The default route ID for that lookup is the actor UID without hyphens. Set `source_route_id` if the runtime uses another one.
An actor that neither source knows gets 422. The optional `owner_zone` states the zone that you expect, and another zone gets 403.

To move the alias to another actor of the tenant, add `"rebind": true`. This cuts the open streams and ends the browser sessions of the previous binding.
Rebind an alias only between versions of one application. The browser gives the stored data of the old owner to the new one, so another trust boundary needs another alias.
To remove it, send `DELETE /routes/named/preview?tenant=t1`. A removed alias needs a rebind before anyone can use it again.

### Let a service start apps

A service, such as a chat bot, can start apps in fixed zones and choose who may open each one. Before you enable this, run a release that knows it on every replica.

1. Set `wedges.ingress.routeIdFormat=words` and `adapters.provisioner.endpoint`.
2. Set `wedges.ingress.appRoutes.enabled=true`. In `appRoutes.managedZones`, map the zone of the service to the zones where it may start apps, for example `{bridge: [apps]}`.
3. In the policy, give `discover` and `route` to the zone of the service and to the zones of the users.

```bash
curl -X POST "$MESH_CONTROL_URL/routes/apps" \
  -H "x-mesh-authorization: Bearer $MESH_CREDENTIAL" \
  -d '{"zone": "apps", "name": "quiz", "allow_groups": ["team-1"]}'
```

The answer has `route_id`, `hostname`, `actor_uid` and `owner_zone`. The call waits for a new worker for up to `limits.coldWakeTimeoutMs`, so set the timeout of the client above it.

| Field | Meaning |
| --- | --- |
| `zone`, `name` | The actor `<zone>/<name>`. A zone that the caller does not manage gets 403 |
| `allow_groups` | The groups that may open the app, 1 to 64. The zone of the caller may always open it |
| `endpoint` | The endpoint of the actor. The default is `http` |
| `route_id` | Optional. The route that you expect. Another one gets 404 |

Send the same call again to wake the app or to change `allow_groups`. The host stays. A change cuts the open streams.
An actor in a managed zone gets no alias: `PUT /routes/named/<name>` answers 403.
To remove the route, send `DELETE /routes/apps/<route_id>`. The actor stays, and its next route has another host. A route that the caller does not manage gets 404.
The public listener does not serve these paths.

### Route sandboxes through a shared mTLS router

Use these values when the runtime returns one `https` router URL for all actors.

1. Set `wedges.ingress.upstreamTargetHeader` to the header that names the target actor.
   The proxy removes a caller's value and sends the `runtime_ref` of the verified binding. It answers 502 when the binding has none.
2. Enable `wedges.ingress.upstreamTls` and select one CA source: `caTrustBundle.name`, `caTrustBundle.signerName` or `caSecretName`.
3. For a client certificate, enable `clientPodCertificate` with its `signerName`, or set `clientSecretName` to a Secret with `tls.crt` and `tls.key`.
4. If the certificate does not name the URL's host, set `upstreamTls.serverName`.

The proxy reads the files on each connection, so rotation needs no restart. A missing or malformed file gives 502.

### Configure regional Secrets

Use one release per region. The chart enables distribution above one replica.
Set `cluster.distributionTls.enabled=true` to force it on a single replica.

For Helm installs with cert-manager, set `cluster.distributionTls.autoProvision.enabled=true`.
The chart creates a regional CA, a client and server certificate, and a separate cookie Secret.
To provision only one part, enable `autoProvision.certManager.enabled` or `autoProvision.cookie.enabled` under `cluster.distributionTls`.
With either option, `cookieSecretName` defaults to `<fullname>-dist-cookie`.
Helm reuses the cookie on upgrades and retains the Secret on uninstall.
Offline renderers cannot look up a previous cookie. For GitOps, supply the cookie separately and leave cookie generation off.

For manual setup, put the TLS files in `mesh-dist-tls`.
Issue one SPIFFE URI SAN per certificate, such as `spiffe://mesh.local/region/eu-west-1/node`.
Supply `cookie` in the same Secret or set `cluster.distributionTls.cookieSecretName` to a separate Secret.

With either setup, supply the same `keys.json` to all replicas in `mesh-reply-keys`.
Use `{"keys": [{"kid": "v1", "key": "<base64-32B>"}]}` or one `kid:base64` pair per line.
Give each key a unique ID and generate 32 random bytes with `openssl rand -base64 32`.
You can clear `replyKeys.secretName` only with zero replicas or distribution disabled.

The first key issues new tokens. Each replica reads the keys at startup.
To rotate keys without invalidating tokens, complete each rollout before the next step.

1. Append the new key after the old key and restart all replicas in turn.
2. Move the new key to the first position and repeat the rollout.
3. Wait at least the longest token lifetime after the last replica switches.
4. Remove the old key and repeat the rollout.

### Connect to gRPC adapters

For remote gRPC, start `kubernetes-adapter`, `substrate-adapter` or `meter-adapter` with both `-tls-cert` and `-tls-key`.
Use a PEM certificate chain that covers the endpoint hostname and its matching private key.
Without TLS flags the listener uses plaintext. Use plaintext only for isolated local tests.

Configure each client under `adapters.runtime`, `adapters.provisioner` or `adapters.meter`.

- Set `endpoint` to the server's `host:port`. Set `tlsSecretName` to a Secret with the server CA in `ca.crt`.
  The chart mounts it read-only and sets `MESH_RUNTIME_TLS_CA_FILE`, `MESH_PROVISIONER_TLS_CA_FILE` or `MESH_METER_TLS_CA_FILE`.
- For mutual TLS, pass the client CA bundle to the server with `-tls-ca`.
  Set `tlsMtls=true` and include the client certificate `tls.crt` and private key `tls.key` in the client Secret.
- For a shared bearer, set `authSecretName` to a Secret with the raw token in `authSecretKey` (default `token`).
  Give the adapter server the same token in `MESH_ADAPTER_AUTH_TOKEN`. Mutual TLS still requires this bearer for live backends.

### Isolate per-pod credentials for meter holders

For a meter that binds each reservation to a single broker holder, set `adapters.meter.projectedTokenAudience` (for example, `session-mesh-meter`).
Kubernetes projects a distinct, short-lived, pod-bound ServiceAccount token into each replica at `/var/run/secrets/mesh-meter/token` and rotates it automatically before expiry.
No replica can read another replica's credential.

The broker reads `MESH_METER_AUTH_TOKEN_FILE` on each RPC, taking precedence over `adapters.meter.authSecretName`. A missing or empty token file fails closed.
Configure the homelab `broker-meter` with `--kube-tokenreview-url`, `--kube-ca`, `--kube-bearer-file`, `--token-audience`, `--broker-namespace`, and `--broker-service-account` so it validates each projected token and binds the caller exclusively to its `authentication.kubernetes.io/pod-name` holder identity.
The standalone `meter-adapter` accepts a single shared bearer.

### Meter the provider calls of an external service

A service that calls the LLM provider itself can meter its calls without the session API.
It admits each call before it goes to the provider, and settles it after.

```mermaid
sequenceDiagram
  participant C as caller
  participant A as replica A
  participant B as replica B
  participant M as meter
  C->>A: POST /.mesh/meter/admit
  A->>M: Reserve, then register the attempt
  A-->>C: handle
  C->>C: provider call
  C->>B: POST /.mesh/meter/settle with the handle
  B->>A: forward to the owner in the handle
  A->>M: Settle, final
```

1. Enable `extensions.meter.enabled` and list the caller's zone in `extensions.meter.chargeTokenMintZones`. An empty list refuses every caller.
2. Send `POST /.mesh/meter/admit` with the runtime credential of the service in `Authorization: Bearer` or `x-mesh-authorization`, not in both.
3. Keep the `handle` of the answer. Call the provider only after a 200.
4. Send `POST /.mesh/meter/settle` with the handle and the cost.

```json
{
  "subjects": [{ "kind": "tenant", "id": "example" }],
  "unit_kind": "provider_cash_exposure",
  "estimated_units": 50000,
  "request_id": "call-1",
  "actor_uid": "uid-1",
  "activation_id": "uid-1",
  "session_id": "session-1",
  "trace_id": "trace-1",
  "cost_basis": { "model": "model-1", "credential_source": "provider-1" },
  "ttl_seconds": 3600
}
```

```json
{
  "handle": "...",
  "actual_units": 41000,
  "uncertain": false,
  "tokens": { "input_tokens": 900, "output_tokens": 200, "cached_tokens": 0, "reasoning_tokens": 0 }
}
```

| Settlement | Charge |
| --- | --- |
| `actual_units` up to the estimate | The cost. The rest goes back to the budget |
| `actual_units` above the estimate | The estimate, then the rest as a second reservation. The journal of the owner keeps the rest until the meter confirms it. This reservation has `incurred` set, so a ledger can skip the limits that only stop new work |
| `uncertain: true` | The estimate stays held as an uncertain cost |
| Neither | Nothing. Use this when the call never reached the provider |

| Status | Meaning |
| --- | --- |
| 402 | The budget refuses the admission: `{"allowed": false, "reason": "budget_exceeded"}` |
| 404 | No connected replica has the attempt |
| 409 | The same key with another request, or an attempt that has another settlement |
| 503 | The meter or the owner of the attempt is away. Send the same request again |

Both requests are idempotent. The key is `idempotency_key`, or `request_id` without one.
A caller that lost the answer of an admission can settle with `idempotency_key` in place of the handle.
`ttl_seconds` is optional, from 5 to 3600, and must outlast the provider call.
The public listener answers 404 for these paths.

### Charge the user of an ingress stream

An application behind the ingress can cause a provider call for the user of its request.
A service that relays such calls does not have to trust the application, and the mesh does not have to trust the service with the attribution.

```mermaid
sequenceDiagram
  participant U as user
  participant P as ingress proxy
  participant W as application
  participant S as relay service
  U->>P: request
  P->>W: request with x-mesh-charge-handle
  W->>S: model call with the same header
  S->>P: POST /.mesh/meter/admit with charge_handle
  P-->>S: admission for the user of the open stream
```

1. List the zone of the relay service in `extensions.meter.chargeHandleAdmitZones`. The list is empty by default.
2. Verify the runtime identity of the application in the relay service.
3. Admit with the fields above, but with `charge_handle` in place of `subjects`. Set `actor_uid` to the verified UID of the application.

The control plane builds the subjects from the stream: tenant, atespace, user, actor and actor UID.
It takes the atespace and the actor from a `runtime_ref` of the form `atespace/actor`.
It charges a user ID outside the claim alphabet by a digest with the prefix `h_`.

| Status | Meaning |
| --- | --- |
| 400 | `charge_handle` is malformed, or the request also has `subjects` |
| 403 `invalid_charge_handle` | No open stream has the handle, or its tenant or application is another one |
| 403 `forbidden` | The zone sent no `charge_handle` |

The handle ends with its stream: at the end of the answer, a revocation, or the end of the credential or lease.
A settlement does not need the stream.
These zones never get a charge token. Their attempts are separate from those of the mint zones, and neither can settle the other's.

### Mint charge tokens for an external broker

A service with its own meter client can mint a charge token and call the meter itself.

1. Enable `extensions.meter.enabled` and list the caller's zone in `extensions.meter.chargeTokenMintZones`. An empty list refuses every caller.
2. Send `POST /.mesh/meter/charge-token` with the runtime credential of the service in `Authorization: Bearer` or `x-mesh-authorization`, not in both.
3. Pass `charge_token` to the meter as the `x-mesh-charge-token` metadata of `Reserve`.

```json
{
  "subjects": [{ "kind": "tenant", "id": "example" }],
  "limits": [{ "unit_kind": "provider_cash_exposure", "max_units": 50000 }],
  "actor_uid": "uid-1",
  "activation_id": "uid-1",
  "session_id": "session-1",
  "request_id": "call-1",
  "trace_id": "trace-1",
  "ttl_seconds": 60
}
```

The answer holds `charge_token`, `jti` and `expires_at` in Unix seconds. `ttl_seconds` is optional, from 5 to 3600.
The control plane sets the tenant from the verified caller and sets `workload_asserted` to `false`.
The caller states the other attribution fields, so list only zones of trusted services.
The public listener answers 404 for this path.

### Keep meter data across restarts

1. Start `meter-adapter` with the credentials above, `-listen=:50052` and a PostgreSQL connection string in `-postgres-dsn`.
2. Set `adapters.meter.endpoint` to the gRPC address. Enable `extensions.meter.enabled`.
3. Keep `extensions.meter.outbox.persistent` enabled for a separate claim per broker.

The adapter creates its ledger tables at startup. Without a DSN it uses memory.
The [Compose example](examples/docker-compose.yml) keeps PostgreSQL and the broker journal in separate named volumes.
Run `docker compose -f examples/docker-compose.yml down` to stop the local services and keep the data.

### Explain a policy decision

Set `MESH_CREDENTIAL` to a tenant admin credential. Run the CLI from `control/`.
For live actor resolution, set `MESH_CONTROL_URL` to the control plane's base URL without `/explain`.
Use HTTPS or loopback HTTP. The CLI sends the request to `POST /explain`.

```bash
./mesh explain --tenant t1 alice bob
./mesh explain --tenant t1 --zone coder reviewer
```

Prefix a runtime route ID with `route:`. Use `--zone` to evaluate both names as literal zones.
For local evaluation, unset `MESH_CONTROL_URL` and set `MESH_CONFIG` and `MESH_POLICY`.
The local CLI starts a separate session registry and cannot see live actors.

### Run benchmarks

Follow the [benchmark guide](benchmarks/README.md) to time model actions and ingress requests, then run the 24-hour soak.

## Troubleshooting

| Symptom                                                    | Cause                                         | Fix                                                                                        |
| ---------------------------------------------------------- | --------------------------------------------- | ------------------------------------------------------------------------------------------ |
| A local sandbox name does not resolve                      | The resolver lacks wildcard localhost support | Add `--resolve dev-00000000000000000000000000000001.apps.localhost:8080:127.0.0.1` to curl |
| MCP returns HTTP 401                                       | The credential is absent or expired           | Set the mesh header. Recreate the local runtime fixture after its two-day expiry           |
| A policy reload or explanation returns `audit_unavailable` | The audit sink is down                        | Restore the sink before retrying the operation                                             |
| An MCP call returns HTTP 429                               | A session, payload or mailbox limit applies   | Drain the inbox with `ack` or adjust the limit                                             |
