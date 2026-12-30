# Envoy dynamic module (`libmesh_envoy.so`)

Rust dynamic module for Envoy 1.40.2 that replaces `Mesh.StreamProxy` inside the Envoy process: lease tracking, single-use grants, routing, header scrubbing, and stream cuts. With `fastPath` enabled, it also evaluates warm requests in-process without calling the control plane. `Mesh.Ingress.EnvoyControl` drives it over a local Unix socket. The module is opt-in and disabled by default in the Helm chart.

```mermaid
flowchart TD
  Client["Client"] -- "request" --> Fast{"Warm path: known route + verifiable caller?"}
  Fast -- "allow" --> Open["Register stream"]
  Fast -- "deny" --> Client
  Fast -- "miss / cold" --> Callout["/.mesh/ext_authz callout (20s)"]
  Callout -- "signed grant" --> Open
  Callout -- "deny / redirect / wake 202" --> Client
  Open -- "scrubbed request" --> Upstream["Sandbox / Router"]
  Control["Mesh.Ingress.EnvoyControl"] -- "lease, keys, routes, policy, tombstones, callers" --> Facts[("In-memory facts & stream table")]
  Facts -- "read lock" --> Fast
  Facts -- "cut" --> Open
```

Warm decisions apply only to live routes with a fresh endpoint and a locally verifiable caller: an Ed25519 session cookie, or a bearer token whose HMAC the control plane pushed after prior verification (the raw token never crosses the socket). Every other request falls back to `/.mesh/ext_authz` to wake a sandbox, start OIDC login, or issue a confirmation challenge.

| File | Responsibility |
| --- | --- |
| `src/lib.rs` | Envoy bootstrap extension, HTTP filter, and `ext_authz` callout glue |
| `src/fast_path.rs` | Pure warm-path evaluator over request, synced facts, and clock |
| `src/control.rs` | Unix socket client, exponential reconnect, and lease deadline thread |
| `src/protocol.rs` | JSON line control protocol definitions |
| `src/grant.rs` | HMAC-SHA256 grant parsing and verification |
| `src/state.rs` | Lease state, policy table, replay cache, cuts, and active stream registry |
| `src/headers.rs` | Host, path, cookie, and header sanitization matching `headers.ex` |
| `src/conformance_test.rs` | Rust runner for the [107 shared conformance fixtures](../control/test/support/fast_path_conformance.json) |

[`experiment.yaml`](experiment.yaml) defines the automated warm-path optimization contract ([RFC 4](../../../docs/rfc-004-verification-guided-optimization.md)), with judges packaged under [`evaluator`](evaluator/BUILD). Changes to files listed in `oracle_inputs` require rebuilding the evaluator image for that commit.

## Enable in Helm

```yaml
wedges:
  ingress:
    enabled: true
    envoySidecar:
      enabled: true
      dynamicModule:
        enabled: true
        fastPath: true # false: send every request through ext_authz
        upstreamClusterAddress: "" # empty: connect to each route's resolved address
```

Enabling the module switches the sidecar to [`image/envoy`](../image/envoy/BUILD), mounts the shared control socket into both containers, and omits the `Mesh.StreamProxy` listener. Set `enabled: false` to revert. Toggling restarts pods and closes open streams.

| `fastPath` | HTTP filters before router | Policy reload cuts |
| --- | --- | --- |
| `true` (default) | `local_ratelimit`, `mesh_stream_proxy` | Only streams denied by the new policy |
| `false` | `ext_authz`, `mesh_stream_proxy` | Every open stream |

Bearer tokens take the warm path only when `callerCacheTtlMs > 0` (for that TTL); Ed25519 session cookies require no cache.

Warm requests skip per-IP rate limiting and pass through a single shared Envoy token bucket before signature verification (10,000 burst, 2,000 req/s refill, returning `429` above that). Override it via `:local_rate_limit` in `Mesh.Ingress.EnvoyBootstrap`, or pass `nil` to disable it (not exposed as a Helm value).

| `upstreamClusterAddress` | Upstream connection behavior |
| --- | --- |
| Empty | Connects directly to each route's IP via `ORIGINAL_DST` (new connection per request) |
| Router address | Single pooled Envoy cluster for all routes |

With `upstreamTls`, Envoy reloads CA and client certificate files from disk automatically. Because Envoy verifies the server name, set either `upstreamTls.serverName` or `upstreamClusterAddress`. When `upstreamClusterPort` is unset, it defaults to `443` with `upstreamTls` and `80` without.

The control plane's `/readyz` returns `503` until Envoy acquires a valid lease, keeping unready pods out of Service endpoints; `/healthz` does not check the lease.

| Metric | Behavior with module enabled |
| --- | --- |
| `session_mesh_stream_proxy_active_streams` | Active streams held in Envoy at scrape time |
| `session_mesh_stream_proxy_revocations_total` | Streams cut by the module, labelled by reason |
| `session_mesh_revocation_cut_ms` | Elapsed time from revocation command to stream termination |
| `session_mesh_ingress_requests_total` | Warm decisions tagged with `mode="fast_path"` |
| `session_mesh_envoy_lease_valid` | `1` when lease is active (omitted when module is off) |

## Envoy bootstrap configuration

`Mesh.Ingress.EnvoyBootstrap` emits the following module config:

| Envoy object | Name | JSON config (chart defaults) |
| --- | --- | --- |
| `envoy.bootstrap.dynamic_modules` | `mesh_control` | `{"control_socket": "/run/mesh-envoy/control.sock", "control_uid": 65532}` |
| HTTP filter `DynamicModuleFilter` | `mesh_stream_proxy` | `{"fast_path": true, "control_cluster": "mesh_control"}` |

- `control_cluster` names the Envoy cluster pointing to the control plane for callouts. Without `fast_path`, the `ext_authz` filter must precede `mesh_stream_proxy`.
- `upstream_target_header` (for example, `ate-target-actor`) is optional.
- `control_uid` specifies the peer UID verified via `SO_PEERCRED` (defaults to Envoy's own UID); mismatches are rejected.
- The HTTP filter fails initialization if the `mesh_control` bootstrap extension is missing.
- Set `do_not_close: true` on both module entries because background control threads remain live.
- Bind one control socket per Envoy process; all module state is process-local.
- Set `delayed_close_timeout: 0.1s` on the HTTP connection manager (see [Results](#results)).
- Disable the filter on control-plane routes such as `/.mesh/`:

```yaml
typed_per_filter_config:
  mesh_stream_proxy:
    "@type": type.googleapis.com/envoy.config.route.v3.FilterConfig
    disabled: true
```

## Control protocol (v1)

The control plane listens on the Unix socket and the module connects. Messages are newline-delimited JSON, capped at 8 MiB per line. The module sends `"v": 1` in `hello`; the control plane may omit `v`, and any version other than `1` closes the connection.

| Control plane message | Effect |
| --- | --- |
| `{"type":"grant_key","kid":"k1","key_b64":"..."}` | Registers a 32-byte HMAC key (newest two remain active) |
| `{"type":"lease","epoch":7,"ttl_ms":15000}` | Starts or extends the active lease |
| `{"type":"expire"}` | Drops lease, forgets keys and facts, cuts all streams |
| `{"type":"cut","scope":"route","tenant_id":"t","route_id":"r"}` | Cuts streams on one route (`tenant_id` optional) |
| `{"type":"cut","scope":"principal","tenant_id":"t","actor_uid":"u"}` | Cuts streams for one principal (`tenant_id` optional) |
| `{"type":"cut","scope":"tenant","tenant_id":"t"}` | Cuts all streams for a tenant |
| `{"type":"cut","scope":"stream","stream_id":12}` | Cuts one stream by ID |
| `{"type":"cut","scope":"all"}` | Cuts every stream while preserving the lease |
| `{"type":"lookup_handle","req_id":1,"handle":"h"}` | Queries the live owner of a charge handle |
| `{"type":"stats"}` | Requests an immediate `stats` frame |

Additional messages synced when `fastPath: true`:

| Control plane message | Effect |
| --- | --- |
| `{"type":"fast_path_config","enabled":true,...}` | Ingress config fields read on the warm path plus pseudonym/caller HMAC keys |
| `{"type":"jwks","keys":[{"kid":"k","public_b64":"..."}]}` | Replaces public Ed25519 keys used to verify browser session cookies |
| `{"type":"policy","version":3,"tenants":{"t":{"edges":[["a","b",["discover","route"]]]}}}` | Replaces policy table and cuts newly denied streams |
| `{"type":"route_snapshot","routes":[...]}` | Replaces the full route table |
| `{"type":"route_upsert","route":{...}}` | Inserts or updates one route |
| `{"type":"route_delete","route_id":"r"}` | Removes one route (subsequent requests fall back to `ext_authz`) |
| `{"type":"tombstone","kind":"route","tenant_id":"t","route_id":"r","expires_at_ms":9}` | Cuts matching streams and denies warm requests until expiry (`kind`: `route`, `principal`, or `tenant`) |
| `{"type":"caller_cache_put","token_hmac_b64":"...","principal":{...},"cache_expires_at_ms":9}` | Caches a verified bearer token by HMAC |

A later `route_upsert` clears a route or tenant tombstone. See [`src/fast_path.rs`](src/fast_path.rs) for exact route and config schemas. After `hello`, the control plane sends config, keys, policy, tombstones, and routes before issuing the first `lease`. Ending the lease wipes all cached state.

Oversized facts degrade gracefully to the cold path instead of failing the socket:

| Oversized fact | Fallback behavior |
| --- | --- |
| Single route or caller `> 256 KiB` | Omitted from sync; requests for it fall back to `ext_authz` |
| Combined routes `> 1 MiB` | First chunk sent as `route_snapshot`; remainder streamed as `route_upsert` |
| Config, keys, or policy `> 8 MiB` | Logged; lease issued without facts until a smaller policy fits |

Cut and tombstone frames accept optional `reason` (default `revoked`) and `started_ms` (Unix ms timestamp of the revocation; if omitted, cut-latency timing starts when the module receives the frame).

| Module message | Trigger |
| --- | --- |
| `{"type":"hello","v":1}` | First frame after connect |
| `{"type":"handle_result","req_id":1,"open":false}` | No active stream holds the queried charge handle |
| `{"type":"handle_result","req_id":1,"open":true,...}` | Active stream metadata (`tenant_id`, `route_id`, `route_epoch`, `owner_actor_uid`, `activation_id`, `runtime_ref`, `actor_id`, `actor_uid`, `zone`, `expires_at_ms`, `stream_id`; `activation_id` and `runtime_ref` nullable) |
| `{"type":"stats","active_streams":2,"cuts":{"route":1}}` | Emitted after every `lease`, `cut`, `expire`, or `stats` command |
| `{"type":"refresh_endpoint","route_id":"r"}` | Emitted when a warm request hits a stale-while-revalidate endpoint |

`cuts` reports streams terminated since the previous `stats` frame (adding `lease_expired` and `expired` internally, capped at 32 distinct reasons before bucketing into `other`; disconnect cuts flush on the next connect). `stats` may also include `warm_requests` (counts by HTTP status) and `cut_ms` (up to 1,000 cut durations excluding `delayed_close_timeout`). Commands execute strictly in order, so a `handle_result` acts as a barrier proving every prior line took effect.

### Lease state transitions

| Event | Action |
| --- | --- |
| Startup | No lease; all requests return `503` |
| `lease` with higher epoch | Cuts existing streams, keeps keys, activates new lease |
| `lease` with current epoch | Extends deadline (monotonic, never shortens) |
| `lease` with stale or ended epoch | Closes control socket |
| Deadline expiry or socket drop | Drops lease, wipes keys and facts, cuts all streams |
| Malformed JSON, unknown scope, or missing field | Closes control socket |
| Unknown message `type` | Logs warning and continues |

After every `hello`, the control plane must send a `grant_key` and a `lease` with a strictly higher epoch. On disconnect, the module retries with exponential backoff from `50 ms` to `1 s`.

## Admission and revocation ordering

Warm admission holds a read lock on synced facts from decision through stream registration. Mutations write new facts first and scan the stream registry second, guaranteeing either admission sees the update or the scan cuts the newly registered stream. Admission also verifies the lease epoch before and after registration. `state_loom_test` exhaustively checks every thread interleaving.

## Cold-path callout and grants

On a cold request, the filter sends method, path, and `ext_authz` headers to `/.mesh/ext_authz` while buffering the body up to the listener limit.

| `ext_authz` response | Client result |
| --- | --- |
| `200` with `x-mesh-envoy-grant` | Redeems grant and forwards upstream |
| `201`–`599` (deny, redirect, `202` wake page) | Returned directly with status, headers, and body |
| `200` without grant, transport error, or 20s timeout | `503` (`grpc-status: 14` for gRPC) |

Grants are unpadded base64url JSON signed with HMAC-SHA256 (`P "." base64url(HMAC-SHA256(key, P))`). The module verifies the MAC over raw bytes before parsing JSON.

```json
{
  "kid": "k1",
  "jti": "unique",
  "exp_ms": 1798500005000,
  "epoch": 7,
  "method": "GET",
  "host": "app.example",
  "path": "/events",
  "route_id": "r",
  "route_epoch": 3,
  "tenant_id": "t",
  "owner_actor_uid": "o",
  "activation_id": "a",
  "runtime_ref": "space/actor",
  "principal": {
    "actor_id": "i",
    "actor_uid": "u",
    "zone": "human",
    "expires_at_ms": 1798503600000
  },
  "charge_handle": "h",
  "upstream": {
    "mode": "original_dst",
    "addr": "192.0.2.1:80",
    "host": "app.example"
  },
  "csp": "frame-ancestors 'none'",
  "challenge": null
}
```

- `host` omits port; `path` omits query string.
- `exp_ms` is capped at 5 seconds ahead so cuts can reject grants issued before the cut within that window.
- Every grant is single-use and burned on first presentation, even on mismatch.
- `upstream.mode` is `original_dst` or `cluster`; `upstream.host` rewrites `:authority`.
- When `upstream_target_header` is configured, its value is populated from `runtime_ref`.
- A non-null `challenge` (`{"status", "headers": [[name, value]], "body"}`) answers locally without dialing upstream. Challenge grants still require `kid`, `jti`, `exp_ms`, `epoch`, `method`, `host`, and `path`, and omit route, principal, and upstream fields (`src/grant.rs`).

### Header sanitization and refusals

Before forwarding upstream, the filter strips:
- `x-mesh-*` (including grants and caller credentials), preserving `x-mesh-user` and `x-mesh-groups`
- `x-runtime-*`, `x-actor-*`, `x-forwarded-*`, `forwarded`, `via`, `x-real-ip`, and `x-envoy-external-address`
- `x-envoy-original-dst-host` and the configured `upstream_target_header`
- `tracestate` and `baggage`
- Mesh session cookies from `Cookie` headers, keeping application cookies intact

Because `ext_authz` joins duplicate `Cookie` headers with commas (which can hide a second mesh cookie), the filter rejects multi-header `Cookie` requests with `403` when `fastPath: false`. On protocol upgrades, it forces `Connection: Upgrade` so callers cannot nominate mesh headers for hop-by-hop removal. It then injects `x-envoy-original-dst-host`, the target header, `x-mesh-route-id`, `x-mesh-target-actor-uid`, `x-mesh-target-activation-id`, and `x-mesh-charge-handle` (plus `x-mesh-user`, `x-mesh-groups`, and `traceparent` on both warm and cold paths).

| Failure | HTTP | gRPC |
| --- | --- | --- |
| Missing, invalid, expired, replayed, or revoked grant | `403` | `7` |
| Method, host, path, or epoch mismatch; expired credential | `403` | `7` |
| Unusable upstream address or missing `runtime_ref` | `502` | `14` |
| No active lease or full replay table | `503` | `14` |

Client bodies stay generic; `%RESPONSE_CODE_DETAILS%` logs exact reasons (`mesh_grant_replayed`, `mesh_wrong_request`, `mesh_cut`, `mesh_lease_expired`, `mesh_credential_expired`).

## Tests

```bash
ci test -- //projects/session-mesh/envoy-module/... //projects/session-mesh/control/... //projects/session-mesh/benchmarks/...
```

| Target | Verification scope |
| --- | --- |
| `core_test` | Unit/property tests, 3,000 randomized state-machine histories, multi-threaded race tests, and 107 conformance fixtures |
| [`fast_path_conformance_test.exs`](../control/test/mesh/fast_path_conformance_test.exs) | Verifies Elixir `ExtAuthz`, `Headers`, and `EnvoyControl` agree with Rust across all 107 fixtures |
| `state_loom_test` | Exhaustive `loom` concurrency checks for admission vs cuts, tombstones, policy reloads, and expiry |
| `envoy_test` | Loads `libmesh_envoy.so` inside real Envoy 1.40.2 with a Go control plane harness |
| [`envoy_module_e2e_test.exs`](../control/test/mesh/envoy_module_e2e_test.exs) | End-to-end test with the real Elixir control plane and Envoy binary |
| [`loopback_test`](../benchmarks/loopback_test.go) | Latency comparison across static Envoy, `Mesh.StreamProxy`, and `libmesh_envoy.so` |
| [`gate_test`](evaluator/gate_test.sh) | Enforces [`experiment.yaml`](experiment.yaml) gates including warm-path instruction count via [`microbench.rs`](evaluator/microbench.rs) |
| [`stream_cut`](../specs/stream_cut/README.md) | TLA+ model checking admission order and socket FIFO cut delivery |

`ci test` suppresses passing logs; pass `--test_output=all` to `bb remote` to inspect raw latency output.

## Results

### Stream revocation latency

Five runs on shared BuildBuddy executors (2026-12-28) with `delayed_close_timeout: 0.1s` (500 ms acceptance ceiling). Measured from command send to client observing EOF:

| Stream type | Route cuts | Run p50 range | Worst cut |
| --- | --- | --- | --- |
| SSE (HTTP/1.1) | 100 | `100.4`–`101.2 ms` | `116.5 ms` |
| WebSocket (post-`101`) | 100 | `100.5`–`101.1 ms` | `105.5 ms` |
| gRPC (HTTP/2) | 100 | `0.3`–`0.6 ms` | `7.5 ms` |

Five runs each of principal, tenant, and stream cuts, `expire`, lease lapse, socket drop, and credential expiry peaked at `104.3 ms` on HTTP/1.1 and `6.0 ms` on HTTP/2.

**Why `delayed_close_timeout` must stay small and non-zero:**

| `delayed_close_timeout` | Idle WebSocket EOF | Client that stopped reading |
| --- | --- | --- |
| Default (`1 s`) | `1000`–`1006 ms` (over 500 ms ceiling) | Not measured |
| `0.1 s` | `100`–`101 ms` | Closed in `102`–`104 ms` |
| `0 s` | `1.2`–`2.0 ms` | Still open after `3 s` |

Setting `0 s` disables the flush timer that forces stalled TCP sockets closed.

### Warm GET overhead on loopback

5,000 sequential plaintext warm GETs per path across five runs (2026-12-28, 15 open streams per Envoy, fastest / slowest run):

| Path | p50 | p95 | p99 |
| --- | --- | --- | --- |
| Static Envoy | `0.230 / 0.489 ms` | `0.528 / 1.290 ms` | `1.126 / 3.916 ms` |
| `ORIGINAL_DST`, no module | `0.221 / 0.451 ms` | `0.481 / 1.287 ms` | `1.071 / 4.071 ms` |
| `ORIGINAL_DST` + `libmesh_envoy.so` | `0.251 / 0.499 ms` | `0.527 / 1.381 ms` | `1.137 / 4.425 ms` |

Module overhead on `ORIGINAL_DST`: `+0.026` to `+0.048 ms` at p50.

### Pooled cluster vs `Mesh.StreamProxy`

Five runs of [`loopback_test`](../benchmarks/loopback_test.go) (2026-12-29, 5,000 sequential plaintext warm GETs per path, randomized order, pooled upstream cluster, fastest / slowest run in ms):

| Path | p50 | p95 | p99 | Control-plane calls |
| --- | --- | --- | --- | --- |
| A: static Envoy, no authz | `0.181 / 0.346` | `0.301 / 0.579` | `0.405 / 0.911` | `0` |
| B: `ext_authz` + `Mesh.StreamProxy` | `1.011 / 1.868` | `1.545 / 3.140` | `2.179 / 4.155` | `5,000` |
| C: `ext_authz` + module (`fastPath: false`) | `0.829 / 1.556` | `1.257 / 2.784` | `1.809 / 3.818` | `5,000` |
| C+: C with D's caches | `0.597 / 1.138` | `0.898 / 1.955` | `1.305 / 2.610` | `5,000` |
| D: warm path, cached bearer token | `0.223 / 0.397` | `0.316 / 0.732` | `0.475 / 1.160` | `1`–`3` (shared with E) |
| E: warm path, session cookie | `0.190 / 0.333` | `0.323 / 0.664` | `0.444 / 0.979` | `1`–`3` (shared with D) |

| Per-run delta | p50 (ms) | p95 (ms) | p99 (ms) |
| --- | --- | --- | --- |
| `B - A` | `+0.827` to `+1.522` | `+1.236` to `+2.561` | `+1.683` to `+3.313` |
| `C - B` | `-0.312` to `-0.169` | `-0.443` to `-0.288` | `-0.628` to `-0.257` |
| `C+ - B` | `-0.730` to `-0.406` | `-1.185` to `-0.587` | `-1.545` to `-0.834` |
| `D - B` | `-1.471` to `-0.785` | `-2.408` to `-1.229` | `-2.995` to `-1.704` |
| `E - B` | `-1.535` to `-0.811` | `-2.476` to `-1.222` | `-3.176` to `-1.735` |
| `D - A` | `+0.009` to `+0.051` | `+0.007` to `+0.153` | `-0.021` to `+0.318` |
| `E - A` | `-0.023` to `+0.016` | `+0.000` to `+0.085` | `-0.067` to `+0.149` |

Path E tracks static Envoy within measurement noise; because Path A and Path E run in separate Envoy processes with different configs, that pair alone does not isolate module overhead. Comparing D against C+ (which share the same caches) isolates the cost of the `ext_authz` round trip. Under `ORIGINAL_DST` (no connection pooling so callers never share sockets), four runs without `fastPath` on 2026-12-28 were `0.020`–`0.097 ms` slower at p50 than `Mesh.StreamProxy`. Warm path with `ORIGINAL_DST`, TLS, and concurrent requests were not measured in this loopback harness.

## Envoy 1.40.2 implementation notes

- `send_response` defaults `grpc-status: 0` regardless of HTTP status; the filter sets `grpc-status` explicitly.
- Without the module, a forged `x-envoy-original-dst-host` header can reach arbitrary addresses on an `ORIGINAL_DST` cluster.
- Envoy caps upstream TLS at 1.2 by default and rejects P-384 certificates with `BAD_ECC_CERT`; the generated bootstrap explicitly enables TLS 1.3 and P-384.
- Envoy holds listeners closed until the bootstrap extension calls `signal_init_complete`.
- Worker dispatchers are destroyed during exit; `on_shutdown` stops all module threads before teardown.
- Envoy does not validate header values injected by dynamic modules; the module rejects control characters itself.
- SDK `bindgen` uses `libclang` from a PyPI wheel and the three headers in `clang_include/`.
- Keep the Envoy SDK archive and Envoy binary on the exact same version; Envoy only warns on ABI mismatch.
- Always ship `:libmesh_envoy` (compiled with `-c opt`); unoptimized builds more than double request overhead.

## Known limits

- One mutex protects mutable state and one `RwLock` protects warm-path facts; high-contention scaling is unmeasured.
- The grant replay table caps at 131,072 entries; overflow returns `503`.
- The filter does not enforce per-principal or per-tenant stream ceilings.
- With `fastPath: false`, any policy reload cuts all open streams, including still-permitted ones.
- The bearer token cache holds at most 10,000 entries; evictions fall back to `ext_authz`.
- Routes targeting a DNS hostname never take the warm path unless `upstreamClusterAddress` is set.
- All clients on one Envoy instance share the warm-path token bucket; one noisy client can trigger `429` for others.
- Routes with a non-empty `upstream_url` path, `https` without `upstreamTls`, or `http` with `upstreamTls` return `502`.
- Plaintext upstreams use HTTP/1.1 unless the request is gRPC.
- Charge handles emitted by the module omit principal groups.
