# Scoped sandbox ingress

Configure the Envoy sidecar, browser OIDC login, wake-on-click launcher, readable or fixed sandbox hostnames, programmatic app routes, and shared mTLS upstream routers.
For the opt-in Rust warm-path module (`libmesh_envoy.so`), see [envoy-module/README.md](../envoy-module/README.md).

## Request path

```mermaid
flowchart LR
  Browser["Browser / Edge Proxy"] -- "HTTP / WS / gRPC" --> Envoy["Envoy Sidecar (:8080)"]
  Envoy -- "cold / miss: ext_authz (fail-closed)" --> Authz["Control Plane (:4000)"]
  Authz -- "VerifyCaller / ResolveEndpoint" --> Runtime["Runtime / Provisioner"]
  Envoy -- "approved: single-use grant or warm path" --> Proxy["Mesh.StreamProxy (:4001) or libmesh_envoy.so"]
  Proxy -- "scrubbed headers + optional mTLS" --> Sandbox["Sandbox / Upstream Router"]
```

## Enable the Envoy sidecar

Set `wedges.ingress.enabled=true` and `wedges.ingress.envoySidecar.enabled=true`. The chart adds Envoy to each pod and exposes Service `<fullname>-ingress` on `envoySidecar.port` (default `8080`).

- **Trusted proxy hops:** Set `envoySidecar.xffNumTrustedHops` to the exact number of reverse proxies in front of Envoy that append to `X-Forwarded-For`. An inaccurate count collapses callers into one rate bucket or trusts forged client IPs.
- **Browser OIDC login:** Configure `oidcAuthorizeUrl`, `oidcTokenUrl`, `oidcJwksUrl`, `oidcIssuer`, `oidcClientId`, and `oidcClientSecretName`. If the IdP uses a private CA, supply a `ClusterTrustBundle` in `oidcCaTrustBundleName`.
- **Browser launcher:** List allowed zones in `wedges.ingress.launchZones` (empty disables it). Signed-in users open `https://<authHost>/.mesh/launch` (requiring OIDC and `adapters.provisioner`) and see only zones where policy grants them `discover` and `route`. If your edge proxy forwards the bare `<sandboxDomain>` root to Envoy, `GET /` redirects straight to the launcher.
- **Concurrency and wake budgets:** Each user may run up to 4 concurrent launches. Launches and browser wakes wait up to `limits.coldWakeTimeoutMs`; all other requests wait up to `limits.wakeTimeoutMs`.

## Readable and named routes

Roll out a release that supports `routeIdFormat` and `namedRoutes` across every replica before enabling them.

1. **Configure a durable route store.** Required for word IDs and aliases (except single-replica `localDevOnly`):
   - Single replica: `adapters.routeStore.backend=disk` (adds a PVC; Kubernetes requires recreating the StatefulSet).
   - Two or more replicas: `adapters.routeStore.backend=postgres` with `adapters.routeStore.dsnSecretName`. Supports SCRAM-SHA-256, `sslmode` (`disable` default, `prefer`, `require`, `verify-ca`, `verify-full`), and `sslrootcert` (path to a private CA PEM file inside the container).
2. **Readable word IDs:** Set `wedges.ingress.routeIdFormat=words` for hostnames like `a-brave-otter.<sandboxDomain>`.
3. **Fixed aliases:** Set `wedges.ingress.namedRoutes.enabled=true` and list zones allowed to claim aliases in `namedRoutes.claimZones`. Tenant admins can always claim aliases.
4. **Reserved labels:** Protect labels from claims by adding them to `namedRoutes.reservedAliases`.

### Hostname precedence

The launcher assigns the shortest hostname permitted by configuration and ownership:

```mermaid
flowchart LR
  Start["App started"] -- "select host" --> Alias{"Alias enabled, allowed, and free or owned?"}
  Alias -- yes --> Named["&lt;alias&gt;.&lt;sandboxDomain&gt;"]
  Alias -- no --> Words{"routeIdFormat = words?"}
  Words -- yes --> Word["&lt;shard&gt;-&lt;word&gt;-&lt;word&gt;.&lt;sandboxDomain&gt;"]
  Words -- no --> Hex["&lt;shard&gt;-&lt;32 hex digits&gt;.&lt;sandboxDomain&gt;"]
```

Short routes copy the actor's zone, audience, and endpoint from `LookupRoute`. If the runtime does not recognize the actor or the store rejects the name, the launcher falls back to the next form. Subsequent launches reuse the existing host without overwriting an admin-set audience.

Saved URLs have no expiry and wake parked actors on click. Under PostgreSQL `routeStore`, another replica adopts the route if its owning replica disappears. Deleting and recreating an actor creates a new actor UID; its previous alias stays bound to the old actor until an admin rebinds it.

### Managing aliases

An agent claims an alias by passing `alias` to the MCP `expose` tool (collisions return `409`). Tenant admins bind, rebind, or delete aliases through the internal control Service:

```bash
curl -X PUT "$MESH_CONTROL_URL/routes/named/preview" \
  -H "x-mesh-authorization: Bearer $MESH_CREDENTIAL" \
  -d '{"tenant": "t1", "owner_actor_uid": "uid-1", "endpoint": "web"}'
```

The control plane resolves the actor's zone from its live session or `LookupRoute` (defaulting `source_route_id` to the actor UID without hyphens; pass `source_route_id` if your runtime uses a different key). Unknown actors return `422`. Passing `owner_zone` asserts the expected zone (`403` on mismatch).

- **Rebinding:** Include `"rebind": true` to move an alias to another actor in the same tenant. Rebinding increments the alias generation, cuts open streams, and invalidates existing browser sessions for the old binding. Only rebind between versions of the same application: browsers preserve local storage and cookies per origin, so crossing a trust boundary requires a distinct alias.
- **Deleting:** Send `DELETE /routes/named/preview?tenant=t1`. A deleted alias remains retired until explicitly rebound.

## Programmatic app routes

Enable a trusted service (such as a chat bot) to spin up apps in dedicated zones and set per-app group audiences. Deploy a supporting release across all replicas first.

1. Set `wedges.ingress.routeIdFormat=words` and `adapters.provisioner.endpoint`.
2. Set `wedges.ingress.appRoutes.enabled=true` and map caller zones to managed target zones in `appRoutes.managedZones` (for example, `{bridge: [apps]}`). `human_operator` is rejected in `managedZones`.
3. Grant `discover` and `route` in policy from both the service zone and user zones to the managed app zones.

```bash
curl -X POST "$MESH_CONTROL_URL/routes/apps" \
  -H "x-mesh-authorization: Bearer $MESH_CREDENTIAL" \
  -d '{"zone": "apps", "name": "quiz", "allow_groups": ["team-1"]}'
```

The endpoint returns `route_id`, `hostname`, `actor_uid`, and `owner_zone`. Set your client timeout above `limits.coldWakeTimeoutMs` to cover cold starts.

| Field | Description |
| --- | --- |
| `zone`, `name` | Target actor `<zone>/<name>`. Unmanaged zones return `403`. |
| `allow_groups` | 1 to 64 groups permitted to open the app. The caller's own zone is always allowed. |
| `endpoint` | Target actor endpoint (default `http`). |
| `route_id` | Optional expected route ID (`404` if it does not match). |

Re-sending `POST /routes/apps` wakes the actor or updates `allow_groups` on the same hostname; changing `allow_groups` bumps the route epoch and cuts active streams. Managed-zone actors cannot take named aliases (`PUT /routes/named/<name>` returns `403`) and their raw hex routes remain hidden. Remove a route with `DELETE /routes/apps/<route_id>` (the actor itself continues running; a future route allocates a new host; deleting a route the caller does not manage returns `404`). These endpoints are served only on the internal control Service, never on the public Envoy listener.

## Route sandboxes through a shared mTLS router

When the runtime returns one shared `https` router URL for every sandbox instead of per-pod IPs:

1. Set `wedges.ingress.upstreamTargetHeader` to the header name expected by the router. The proxy strips any caller-supplied value and injects the verified binding's `runtime_ref` (returning `502` if absent).
2. Enable `wedges.ingress.upstreamTls` and select one CA source: `caTrustBundle.name`, `caTrustBundle.signerName` (with optional `labelSelector`), or `caSecretName`.
3. For mTLS client identity, enable `clientPodCertificate` (`signerName`, `keyType`) or set `clientSecretName` (`tls.crt`, `tls.key`).
4. Set `upstreamTls.serverName` if the router's TLS certificate does not match the upstream URL host.

The proxy reads TLS files per connection, so certificate rotation requires no pod restart. Missing or malformed certificate files fail closed with `502`.
