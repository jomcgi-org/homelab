# Envoy module of the session mesh

`libmesh_envoy.so` is a Rust dynamic module for Envoy 1.40.2. It does the work
of `Mesh.StreamProxy` inside Envoy: lease, grants, routing, header rules and
stream cuts. It also answers warm requests itself, without a call to the control
plane. `Mesh.Ingress.EnvoyControl` is its control plane. The chart keeps the module
off by default, and then `Mesh.StreamProxy` carries the streams.

```mermaid
flowchart TD
  client -->|request| fast{"warm path: does the module know the answer?"}
  fast -->|allow| open[register the stream]
  fast -->|deny| client
  fast -->|does not know| ask["/.mesh/ext_authz callout, 20 s"]
  ask -->|signed grant| open
  ask -->|refusal, redirect or challenge| client
  open --> upstream
  plane[Mesh.Ingress.EnvoyControl] -->|"lease, keys, routes, policy, tombstones, callers"| facts[(facts and streams)]
  facts --- fast
  facts -->|cut| open
```

The module knows the answer only for a live route with a fresh endpoint and a
caller that it can verify: an Ed25519 session cookie, or a bearer token that the
control plane verified before. It has the HMAC of that token, never the token.
All other requests go to the control plane, which wakes a sandbox, starts a login
or asks for a confirmation.

| File                      | Content                                                                                    |
| ------------------------- | ------------------------------------------------------------------------------------------ |
| `src/lib.rs`              | The Envoy glue: the bootstrap extension, the filter and the callout                        |
| `src/fast_path.rs`        | The warm path: a pure function of the request, the facts and the time                      |
| `src/control.rs`          | The socket client, its reconnects and the deadline thread                                  |
| `src/protocol.rs`         | The messages of the control protocol                                                       |
| `src/grant.rs`            | The signature and the checks of a grant                                                    |
| `src/state.rs`            | The lease, the policy, the used grants, the cuts and the open streams                      |
| `src/headers.rs`          | Host, path, cookie and header rules, as in `headers.ex`                                    |
| `src/conformance_test.rs` | The Rust side of the [shared requests](../control/test/support/fast_path_conformance.json) |

[`experiment.yaml`](experiment.yaml) is the contract for an automatic search for a
faster warm path
([RFC 4](../../../docs/rfc-004-verification-guided-optimization.md)).
[`evaluator`](evaluator/BUILD) packs its judges. After a change to a file that
`oracle_inputs` names, an experiment needs the evaluator image of that commit.

## Switch it on

```yaml
wedges:
  ingress:
    enabled: true
    envoySidecar:
      enabled: true
      dynamicModule:
        enabled: true
        fastPath: true # false: ask the control plane about each request
        upstreamClusterAddress: "" # empty: connect to the address of each route
```

The chart then uses the image of [`image/envoy`](../image/envoy/BUILD), mounts
the control socket in both containers and starts no proxy listener. Set
`enabled: false` to go back. Each switch restarts the pods and ends their streams.

| `fastPath`       | Filters before the router                | A new policy version cuts       |
| ---------------- | ---------------------------------------- | ------------------------------- |
| `true` (default) | `local_ratelimit`, `mesh_stream_proxy`   | The streams that it now refuses |
| `false`          | `ext_authz`, `mesh_stream_proxy`         | Every stream                    |

A bearer token is warm only with `callerCacheTtlMs` above zero, and then for that
time. A session cookie needs no cache.

A warm request does not count against the rate limit of its address. Instead,
Envoy has one token bucket for all clients, before the module checks a signature.
It holds 10,000 requests and gets 2,000 each second. Above that, the client gets a
429. The `:local_rate_limit` option of `Mesh.Ingress.EnvoyBootstrap` changes it or,
with `nil`, turns it off. The chart has no value for it.

| `upstreamClusterAddress` | Upstream                                                         |
| ------------------------ | ---------------------------------------------------------------- |
| Empty                    | The address of the route, with a new connection for each request |
| A router                 | One cluster with pooled connections, for each route              |

With `upstreamTls`, Envoy reads the CA and the client certificate from files and
reloads them. It checks the server name, so set `upstreamTls.serverName` or
`upstreamClusterAddress`.

Without `upstreamClusterPort`, the port is 443 with `upstreamTls` and 80 without
it.

`/readyz` of the control plane gives 503 until Envoy has a lease, so Kubernetes
sends no request to a pod that would refuse it. `/healthz` does not check the
lease.

| Metric                                        | With the module                       |
| --------------------------------------------- | ------------------------------------- |
| `session_mesh_stream_proxy_active_streams`    | Open streams in Envoy at the scrape   |
| `session_mesh_stream_proxy_revocations_total` | Cuts of the module, by reason         |
| `session_mesh_revocation_cut_ms`              | From the revocation to the stream end |
| `session_mesh_ingress_requests_total`         | Warm requests have `mode="fast_path"` |
| `session_mesh_envoy_lease_valid`              | 1 with a lease. Absent without module |

## Configuration

`Mesh.Ingress.EnvoyBootstrap` writes this configuration.

| Envoy object                      | Name                | JSON configuration                                                  |
| --------------------------------- | ------------------- | ------------------------------------------------------------------- |
| `envoy.bootstrap.dynamic_modules` | `mesh_control`      | `{"control_socket": "/run/mesh/control.sock", "control_uid": 1000}` |
| HTTP filter `DynamicModuleFilter` | `mesh_stream_proxy` | `{"fast_path": true, "control_cluster": "mesh_control"}`            |

- `control_cluster` is the Envoy cluster of the control plane for the callouts.
  Without `fast_path`, the filter needs the `ext_authz` filter before it.
- `upstream_target_header`, such as `ate-target-actor`, is optional.
- `control_uid` is the user of the control plane. The default is the user of
  Envoy. The module reads the peer user from the kernel and refuses another one.
- The filter refuses its configuration without the bootstrap extension.
- Set `do_not_close: true` on both, because the control threads use the code.
- Use one socket for each Envoy process. The state belongs to the process.
- Set `delayed_close_timeout: 0.1s` on the connection manager (see Results).
- Disable the filter on the routes of the control plane, such as `/.mesh/`:

```yaml
typed_per_filter_config:
  mesh_stream_proxy:
    "@type": type.googleapis.com/envoy.config.route.v3.FilterConfig
    disabled: true
```

## Control protocol, version 1

The control plane listens and the module connects. Each line is one JSON object
of at most 8 MiB. The module sends `v` in `hello` only. The control plane can
leave `v` out, and any value other than 1 ends the connection.

| Control plane sends                                                  | Effect                                               |
| -------------------------------------------------------------------- | ---------------------------------------------------- |
| `{"type":"grant_key","kid":"k1","key_b64":"..."}`                    | Add a 32-byte key. The newest two are active.        |
| `{"type":"lease","epoch":7,"ttl_ms":15000}`                          | Start or renew the lease                             |
| `{"type":"expire"}`                                                  | End the lease, forget the keys and cut every stream  |
| `{"type":"cut","scope":"route","tenant_id":"t","route_id":"r"}`      | Cut the streams of a route. `tenant_id` is optional. |
| `{"type":"cut","scope":"principal","tenant_id":"t","actor_uid":"u"}` | Cut the streams of a user. `tenant_id` is optional.  |
| `{"type":"cut","scope":"tenant","tenant_id":"t"}`                    | Cut the streams of a tenant                          |
| `{"type":"cut","scope":"stream","stream_id":12}`                     | Cut one stream                                       |
| `{"type":"cut","scope":"all"}`                                       | Cut every stream and keep the lease                  |
| `{"type":"lookup_handle","req_id":1,"handle":"h"}`                   | Ask who owns a charge handle                         |
| `{"type":"stats"}`                                                   | Ask for `stats`                                      |

The warm path has more messages. Without `fastPath`, the control plane does not
send them:

| Control plane sends                                                                            | Effect                                                                    |
| ---------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------- |
| `{"type":"fast_path_config","enabled":true,...}`                                               | The part of the ingress configuration that a decision reads, and two keys |
| `{"type":"jwks","keys":[{"kid":"k","public_b64":"..."}]}`                                      | Replace the Ed25519 keys of the session cookies                           |
| `{"type":"policy","version":3,"tenants":{"t":{"edges":[["a","b",["discover","route"]]]}}}`     | Replace the policy and cut the streams that it refuses                    |
| `{"type":"route_snapshot","routes":[...]}`                                                     | Replace every route                                                       |
| `{"type":"route_upsert","route":{...}}`                                                        | Add or replace a route                                                    |
| `{"type":"route_delete","route_id":"r"}`                                                       | Forget a route. The next request for it asks the control plane.           |
| `{"type":"tombstone","kind":"route","tenant_id":"t","route_id":"r","expires_at_ms":9}`         | Cut as above, and refuse new warm requests until the expiry               |
| `{"type":"caller_cache_put","token_hmac_b64":"...","principal":{...},"cache_expires_at_ms":9}` | Remember a verified bearer token by its HMAC                              |

`kind` of a `tombstone` is `route`, `principal` or `tenant`, with the fields of
the same cut. A later `route_upsert` supersedes a tombstone of its route or
tenant. [`fast_path.rs`](src/fast_path.rs) has the fields of a route and of the
configuration.

After each `hello`, the control plane sends the configuration, the keys, the
policy, the tombstones and the routes before the first `lease`. The module
forgets them all when the lease ends.

No fact makes a line that the module refuses:

| Fact                                            | Result                                                                        |
| ----------------------------------------------- | ----------------------------------------------------------------------------- |
| A route or a caller above 256 KiB               | The module does not get it, so its requests ask the control plane             |
| Routes above 1 MiB together                     | The first ones are in `route_snapshot`, and each other one is a `route_upsert` |
| Configuration, keys or policy above 8 MiB       | A log line and a lease without facts, so each request asks the control plane  |

The next policy that fits brings the facts back.

Each cut and tombstone can have a `reason` for the log and for `stats`. The default is
`revoked`. It can also have `started_ms`, the Unix time of the revocation. Without
it, the time of the cut starts when the module gets the line.

| Module sends                                             | When                                                |
| -------------------------------------------------------- | --------------------------------------------------- |
| `{"type":"hello","v":1}`                                 | First line of each connection                       |
| `{"type":"handle_result","req_id":1,"open":false}`       | No open stream has the handle                       |
| `{"type":"handle_result","req_id":1,"open":true,...}`    | The stream is open. The fields below are set.       |
| `{"type":"stats","active_streams":2,"cuts":{"route":1}}` | After each `lease`, `cut`, `expire`, `stats`        |
| `{"type":"refresh_endpoint","route_id":"r"}`             | A warm request used an endpoint in its stale window |

An open result has `tenant_id`, `route_id`, `route_epoch`, `owner_actor_uid`,
`activation_id`, `runtime_ref`, `actor_id`, `actor_uid`, `zone`,
`expires_at_ms` and `stream_id`. `activation_id` and `runtime_ref` can be `null`.

`cuts` counts the streams that the module cut since the last `stats`, by reason. It
adds `lease_expired` and `expired` (credential) itself. It counts at most 32
reasons and then uses `other`. The cuts of a lost connection are in the first
`stats` of the next one. The control plane ignores `stats` that it cannot read.

`stats` can have two more fields, also since the last `stats`:

- `warm_requests`, such as `{"200":7,"429":2}`, counts the requests that did not ask
  the control plane, by the status that the client got.
- `cut_ms`, such as `[3,12]`, has the time of each cut until Envoy ended its stream.
  It has at most 1,000 values. It does not include `delayed_close_timeout`.

The module applies the lines in order. A `handle_result` proves that it applied
each earlier line.

### Lease and connection

| Event                                       | Result                                                            |
| ------------------------------------------- | ----------------------------------------------------------------- |
| Envoy starts                                | No lease. Every request gets a 503.                               |
| `lease` with a higher epoch                 | Cuts every stream, keeps the keys, starts the lease               |
| `lease` with the current epoch              | Extends the deadline. It never shortens it.                       |
| `lease` with an old epoch, or an ended one  | Ends the connection                                               |
| The deadline passes, or the connection ends | Ends the lease, forgets the keys and the facts, cuts every stream |
| Bad JSON, unknown cut scope, missing field  | Ends the connection                                               |
| Unknown `type`                              | A log line                                                        |

After each `hello`, send a key and a lease with an epoch above all earlier ones.
The module connects again after 50 ms, and the wait doubles up to 1 s.

## The order of a warm request and a change

A warm request holds a read lock on the facts from its decision until its stream
is in the registry. A change writes the facts first and then scans the streams.
Thus one of the two always sees the other: the request reads the new facts, or
the scan finds its stream. The request also compares the lease epoch before and
after. `state_loom_test` checks each interleaving.

## The callout

The filter sends the method, the path and the headers that the `ext_authz` filter
sends to `/.mesh/ext_authz`. It holds the body until the answer, up to the buffer
limit of the listener, and then stops reading from the client.

| Answer                                                         | Result for the client               |
| -------------------------------------------------------------- | ----------------------------------- |
| 200 with a grant                                               | The module redeems it as below      |
| 201 to 599, such as a refusal, a redirect or the 202 wake page | The same status, headers and body   |
| 200 without a grant, no answer, 20 s pass                      | 503, and `grpc-status: 14` for gRPC |

## Grants

```text
x-mesh-envoy-grant: P "." base64url(HMAC-SHA256(key, P))     P = base64url(JSON)
```

Both parts have no padding. The MAC covers the text of `P`, so the module parses
no JSON before the signature is good.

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

- `host` has no port and `path` has no query.
- `exp_ms` is at most 5 s ahead. A cut also refuses each matching grant from
  before the cut, and it uses this limit to know them.
- The module uses up a grant on its first use, also for the wrong request.
- `upstream.mode` is `original_dst` or `cluster`. With `cluster`, the Envoy route
  selects the upstream. `upstream.host` replaces `:authority`.
- With `upstream_target_header`, `runtime_ref` is the value of that header.
- `challenge` is `{"status", "headers": [[name, value]], "body"}`. The module
  answers with it and opens no upstream. Such a grant needs only the first two
  lines of the example.

The filter removes these headers of the request:

- `x-mesh-*` with the grant and the credential of the caller, except
  `x-mesh-user` and `x-mesh-groups`
- `x-runtime-*`, `x-actor-*`, `x-forwarded-*`, `forwarded`, `via`, `x-real-ip`
  and `x-envoy-external-address`
- `x-envoy-original-dst-host` and the target header
- `tracestate` and `baggage`
- The mesh cookies, from the `Cookie` fields that the client sent. It keeps the
  cookies of the application.

`ext_authz` joins separate `Cookie` fields with a comma, which can hide a second
mesh cookie. Without `fastPath`, the filter refuses such a request with a 403. For
an upgrade, it sets `Connection: Upgrade`, so the caller cannot name a header of
the mesh there and make the next proxy remove it.

It then sets `x-envoy-original-dst-host`, the target header, `x-mesh-route-id`,
`x-mesh-target-actor-uid`, `x-mesh-target-activation-id` and
`x-mesh-charge-handle` from the grant. `x-mesh-user`, `x-mesh-groups` and
`traceparent` come from the control plane. A warm request gets the same headers
from the module, with the same `x-mesh-user` for the same user and route.

| Refusal                                                  | HTTP | gRPC |
| -------------------------------------------------------- | ---- | ---- |
| No grant, bad, expired, used or revoked grant            | 403  | 7    |
| Wrong method, host, path or epoch, or expired credential | 403  | 7    |
| No usable upstream address or `runtime_ref`              | 502  | 14   |
| No lease, or a full replay table                         | 503  | 14   |

The body is generic. `%RESPONSE_CODE_DETAILS%` has the reason, such as
`mesh_grant_replayed` or `mesh_wrong_request`. A cut stream has `mesh_cut`,
`mesh_lease_expired` or `mesh_credential_expired`.

## Tests

Run `ci test -- //projects/session-mesh/envoy-module/... //projects/session-mesh/control/... //projects/session-mesh/benchmarks/...`.

| Target                                                                                  | Proof                                                                                                                    |
| --------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------ |
| `core_test`                                                                             | Unit and property tests, 3,000 random histories against a simple model, races on threads, the shared requests            |
| [`fast_path_conformance_test.exs`](../control/test/mesh/fast_path_conformance_test.exs) | `ExtAuthz` gives the answers of the same 107 requests, `Headers` keeps the same `Set-Cookie` values, and `EnvoyControl` sends the facts that the Rust side starts from |
| `state_loom_test`                                                                       | Each interleaving that loom finds for an admission and a cut, a tombstone, a policy or an expiry                         |
| `envoy_test`                                                                            | The library in the real Envoy, with a control plane and signer in Go                                                     |
| [`envoy_module_e2e_test.exs`](../control/test/mesh/envoy_module_e2e_test.exs)           | The real control plane, the real Envoy and the library                                                                   |
| [`loopback_test`](../benchmarks/loopback_test.go)                                       | Latency of the published release with and without the library                                                            |
| [`gate_test`](evaluator/gate_test.sh)                                                   | The gates of [`experiment.yaml`](experiment.yaml), with the instruction count of the warm path in [`microbench.rs`](evaluator/microbench.rs) |
| [`stream_cut`](../specs/stream_cut/README.md)                                           | TLA+ model of the admission order and the cuts                                                                           |

`ci test` hides the log of a passing test. To read the measured numbers, add
`--test_output=all` to a `bb remote` run.

## Results

Measured on 2026-12-28 on shared BuildBuddy executors, five runs. A cut time
starts before the command and ends when the client sees the end of its stream.
Cuts use `delayed_close_timeout: 0.1s`. The limit is 500 ms.

| Stream                    | Route cuts | p50 of each run   | Slowest cut |
| ------------------------- | ---------- | ----------------- | ----------- |
| SSE, HTTP/1.1             | 100        | 100.4 to 101.2 ms | 116.5 ms    |
| WebSocket after its `101` | 100        | 100.5 to 101.1 ms | 105.5 ms    |
| gRPC, HTTP/2              | 100        | 0.3 to 0.6 ms     | 7.5 ms      |

The other causes ran five times for each stream: principal, tenant and stream
cuts, `expire`, a lapsed lease, a lost connection and an expired credential. The
slowest took 104.3 ms on HTTP/1.1 and 6.0 ms on HTTP/2.

**HTTP/1.1 cuts need `delayed_close_timeout`.** Envoy holds the client socket for
this time after it ends the upstream:

| `delayed_close_timeout` | Idle WebSocket client sees the end | Client that stopped reading |
| ----------------------- | ---------------------------------- | --------------------------- |
| Default (1 s)           | 1000 to 1006 ms, over the limit    | Not measured                |
| 0.1 s                   | 100 to 101 ms                      | Closed after 102 to 104 ms  |
| 0 s                     | 1.2 to 2.0 ms                      | Still open after 3 s        |

Use a small value above zero. Zero removes the timer that closes a socket with
data that Envoy cannot flush.

Warm GETs on loopback, 5,000 for each path in each run, with 15 open streams on
each Envoy. The table has the fastest and the slowest of the five runs:

| Path                                | p50              | p95              | p99              |
| ----------------------------------- | ---------------- | ---------------- | ---------------- |
| Static Envoy                        | 0.230 / 0.489 ms | 0.528 / 1.290 ms | 1.126 / 3.916 ms |
| `ORIGINAL_DST`, no module           | 0.221 / 0.451 ms | 0.481 / 1.287 ms | 1.071 / 4.071 ms |
| `ORIGINAL_DST` + `libmesh_envoy.so` | 0.251 / 0.499 ms | 0.527 / 1.381 ms | 1.137 / 4.425 ms |

The module added 0.026 to 0.048 ms to the p50 of the same Envoy process without
it.

### Compared with `Mesh.StreamProxy`

[`loopback_test`](../benchmarks/loopback_test.go) runs the published release, the
generated bootstrap and the real Envoy. It sends 5,000 warm GETs in plaintext on
each path, one at a time, and changes the order of the paths. The module uses one
pooled upstream cluster. The table has the fastest and the slowest of five runs on
2026-12-29, in ms:

| Path                                       | p50           | p95           | p99           | Requests to the control plane |
| ------------------------------------------ | ------------- | ------------- | ------------- | ----------------------------- |
| A: static Envoy, no authorization          | 0.181 / 0.346 | 0.301 / 0.579 | 0.405 / 0.911 | None                          |
| B: `ext_authz` + `Mesh.StreamProxy`        | 1.011 / 1.868 | 1.545 / 3.140 | 2.179 / 4.155 | 5,000                         |
| C: `ext_authz` + module, `fastPath: false` | 0.829 / 1.556 | 1.257 / 2.784 | 1.809 / 3.818 | 5,000                         |
| C+: C with the caches of D                 | 0.597 / 1.138 | 0.898 / 1.955 | 1.305 / 2.610 | 5,000                         |
| D: warm path, cached bearer token          | 0.223 / 0.397 | 0.316 / 0.732 | 0.475 / 1.160 | 1 to 3, with E                |
| E: warm path, session cookie               | 0.190 / 0.333 | 0.323 / 0.664 | 0.444 / 0.979 | 1 to 3, with D                |

| Difference in each run | p50              | p95              | p99              |
| ---------------------- | ---------------- | ---------------- | ---------------- |
| B - A                  | +0.827 to +1.522 | +1.236 to +2.561 | +1.683 to +3.313 |
| C - B                  | -0.312 to -0.169 | -0.443 to -0.288 | -0.628 to -0.257 |
| C+ - B                 | -0.730 to -0.406 | -1.185 to -0.587 | -1.545 to -0.834 |
| D - B                  | -1.471 to -0.785 | -2.408 to -1.229 | -2.995 to -1.704 |
| E - B                  | -1.535 to -0.811 | -2.476 to -1.222 | -3.176 to -1.735 |
| D - A                  | +0.009 to +0.051 | +0.007 to +0.153 | -0.021 to +0.318 |
| E - A                  | -0.023 to +0.016 | +0.000 to +0.085 | -0.067 to +0.149 |

**The warm path removes most of the time that the mesh adds to a short GET.** Path
E is as fast as path A within the noise. The two paths have different Envoy
processes and configurations, so the test cannot show the cost of the module alone.
D and C+ use the same caches, so their difference is the call to the control plane.

With `ORIGINAL_DST`, Envoy opens a connection for each request, so that two
callers never share one. Four runs without the warm path on 2026-12-28 were 0.020
to 0.097 ms slower at p50 than `Mesh.StreamProxy`. The warm path was not measured
with `ORIGINAL_DST`. The test does not measure TLS or parallel requests.

## Envoy 1.40.2 facts

- `send_response` gives a gRPC request `grpc-status: 0` for any HTTP status. The
  filter sets `grpc-status` itself.
- A forged `x-envoy-original-dst-host` reaches any address through an
  `ORIGINAL_DST` cluster without the module.
- Envoy stops at TLS 1.2 for an upstream by default. It then refuses a P-384
  certificate with `BAD_ECC_CERT`. The bootstrap permits TLS 1.3 and P-384.
- Envoy opens no listener until the bootstrap extension calls
  `signal_init_complete`.
- Envoy destroys the worker dispatchers at exit, and no thread may commit to a
  scheduler after that. The extension stops its threads in `on_shutdown`, which
  runs earlier.
- Envoy does not check header values from a module. The module refuses control
  characters.
- The SDK runs bindgen at build time. The build uses libclang from a PyPI wheel
  and the three headers in `clang_include/`.
- Keep the SDK archive and the Envoy binary on one version. Envoy only logs a
  warning when their ABI versions differ.
- Take the library from `:libmesh_envoy`. It builds the crates with `-c opt`. An
  unoptimised build more than doubled the added time.

## Limits

- One mutex guards the state and one read-write lock guards the facts of the warm
  path. The tests do not measure them under high load.
- The replay table holds 131,072 grants. Above that, new requests get a 503.
- The filter does not limit streams for each principal or tenant.
- Without `fastPath`, a new policy version cuts every stream, also one that the
  policy still allows.
- The module keeps at most 10,000 bearer tokens. The others ask the control plane.
- A route with a DNS name as its upstream is never warm without
  `upstreamClusterAddress`.
- All clients of one Envoy share the token bucket of the warm path. One client can
  use it up, and the others then get a 429 too.
- A route whose `upstream_url` has a path gets a 502. So does an `https` route
  without `upstreamTls`, and an `http` route with it.
- A plaintext upstream gets HTTP/1.1, except for a gRPC request.
- A charge handle of the module has no principal groups.
