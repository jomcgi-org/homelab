# personal-mcp architecture

`personal-mcp` serves read-only Home Assistant tools to Substrate agents over cluster-internal HTTP (`POST /mcp` on port 8080). It deploys into namespace `personal-mcp` on the home cluster with a ClusterIP Service and zero external ingress. The service stages off (`replicas: 0`) until an operator creates the Home Assistant token item in 1Password. Its one permitted caller is Bosun's homelab atespace.

```mermaid
flowchart LR
  BA["Bosun homelab actor (discord-1501965852042330302)"] -- "POST /mcp, no credential" --> EG["Substrate egress gateway (ate-system/atenet-egress)"]
  OA["Other atespaces"] -- "no egress rule" --x EG
  EG -- "POST /mcp + Actor JWT (8080)" --> PM[personal-mcp]
  subgraph T ["trusted: holds HOME_ASSISTANT_TOKEN"]
    PM -- "GET /.well-known + JWKS (8443)" --> IDP["Substrate IDP (ate-system/ate-idp-server)"]
    PM -- "GET /api/states + Bearer token (8123)" --> HA["Home Assistant (home-assistant/home-assistant)"]
  end
  K["kubelet"] -- "GET /healthz, /readyz (9090)" --> PM
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `personal-mcp` | Stateless MCP JSON-RPC handler, sharing policy, redaction, 48 KiB response cap, Home Assistant REST reader, Grimoire session reader | `projects/personal-mcp/` | `targetRevision` in [deploy/application.yaml](deploy/application.yaml) | Home Assistant entity states and attributes; verified caller tool arguments | `HOME_ASSISTANT_TOKEN` (from Secret `personal-mcp-home-assistant`) |
| `cmd` | Entrypoint (`cmd/personal-mcp`) wiring env config, `actorjwt` verifier, MCP listener on `:8080`, and admin probe listener on `:9090` | `projects/personal-mcp/cmd/personal-mcp/` | image built by `//projects/personal-mcp/image:image` | Environment configuration; HTTP requests on `:8080` and `:9090` | `HOME_ASSISTANT_TOKEN` (in memory from env) |

## Trust boundaries and controls

Every control below is `staged off` with `replicas: 0` until activation.

- **Zero external ingress (`staged off`).** The chart renders no `HTTPRoute`, `Gateway`, `SecurityPolicy`, `ReferenceGrant`, `Ingress`, or Cloudflare Tunnel resource. The `Service` template fails rendering if `service.type` is not `ClusterIP`. `projects/personal-mcp/chart/chart_test.py` checks these invariants on every build.
- **Network isolation (`staged off`).** `CiliumNetworkPolicy` admits ingress to port 8080 only from pods labeled `app: atenet-egress` in namespace `ate-system`. Egress reaches only Home Assistant (`home-assistant/home-assistant:8123`) and Substrate's actor JWT issuer (`ate-system/ate-idp-server:8443`). CoreDNS egress comes from the cluster baseline policy. The gateway's own policy (`projects/home-cluster/platform/substrate/resources/network-policy.yaml`) reaches port 8080 and no other port of this service.
- **Caller authentication (`staged off`).** `/mcp` rejects any request with an `Origin` header (`403`) and verifies the Substrate actor JWT against `ACTOR_JWT_ISSUER`, `ACTOR_JWT_AUDIENCE` (`personal-mcp`), and the non-empty `ACTOR_JWT_ATESPACES` allowlist. The deployment allows Bosun's homelab atespace only (`HOME-1936-1`). The Discord bridge gives the egress rule only to turns of the homelab server (`projects/factory/discord/mcp_servers.go`), so a turn of another server has no route and no valid token. The pod is ready when it has the signing keys of the issuer. A call before that gets `503`, not `401`.
- **Read-only Home Assistant access (`staged off`).** The client calls only `GET $HOME_ASSISTANT_URL/api/states` with redirects disabled. It exposes three read-only tools: `home_state`, `heating_status`, and `home_faults`. When Home Assistant refuses a read, the caller gets the HTTP status without the body. The pod has 64 MiB of memory, so the server accepts at most 100 connections, and calls take turns, from the read until the answer is ready. The reader refuses a body above 4 MiB and decodes one entity at a time. An entity above 16 KiB stays private.
- **Sharing policy (`staged off`).** Home Assistant returns every entity. The service keeps only the entities and attributes that `projects/personal-mcp/policy.go` lists (`HOME-2527-1`): the radiator valves and batteries of Zigbee devices. It adds their energy, humidity, power and temperature sensors and the humidifiers, but only while they are unavailable or unknown. It applies the policy to the decoded response, before a tool filters, counts or joins. People, locations, presence, calendars, cameras, media, lights, switches and helpers stay private. So do the target temperatures, presets and change times of the heating entities: they show when people are at home or asleep. Phones, watches and cars have battery and climate entities, but their entity IDs have no Zigbee address, so they stay private. The policy takes each Zigbee device for equipment that stays in the home.
- **Read-only Grimoire access (`staged off`).** The service lists `campaign_sessions` only when `GRIMOIRE_DATABASE_URL` is set, and the chart does not set it. The reader (`projects/personal-mcp/campaigns.go`) names three columns of the view `reporting.campaign_sessions`: `campaign`, `started_at` and `ended_at`. It binds each filter as a value and runs in a read-only transaction with a 10-second statement timeout, at most 200 rows and two connections.
- **Output sanitization (`staged off`).** Every tool answer passes `RedactValue` to replace secret-shaped strings and the values of secret-named keys. An answer above 48 KiB loses whole rows from the end of its longest lists. It stays valid JSON and sets `truncated`. The counts of `home_state` and `home_faults` include the lost rows.
- **Admin port separation (`staged off`).** `/healthz` and `/readyz` listen only on port 9090, which the ClusterIP Service omits.

**Why.** Putting Home Assistant reads behind a narrow Go MCP service keeps the Home Assistant long-lived token out of agent sandboxes and prevents agents from invoking Home Assistant service-call mutations. Rejecting `Origin` headers and omitting external routes eliminates browser CSRF and public exposure until Joe reviews an ingress design.

## Direction

Decided and not yet live.

| Direction | Tracks | State |
| --- | --- | --- |
| Activate `personal-mcp` for Bosun's homelab server: the Home Assistant token, one replica and the `serverAgents` route | [HOME-2502](https://factory-plan.jomcgi.dev/factory/issue/HOME-2502) | `staged off` behind `replicas: 0` and `homeAssistant.onepassword.enabled: false`. No turn runs in the homelab atespace yet |
| Give Bosun's v2 turns an MCP client | [HOME-2501](https://factory-plan.jomcgi.dev/factory/issue/HOME-2501) | `designed` |
| Give the Grimoire reader its view, `SELECT`-only login, connection string and network route | [HOME-1937](https://factory-plan.jomcgi.dev/factory/issue/HOME-1937) | `staged off`: the reader exists and the chart gives it no database |
| Add a `SELECT`-only Trips reader after the Trips database returns ([HOME-554](https://factory-plan.jomcgi.dev/factory/issue/HOME-554)) | [HOME-1937](https://factory-plan.jomcgi.dev/factory/issue/HOME-1937) | `designed` |
| Review any future external ingress proposal separately | [HOME-1938](https://factory-plan.jomcgi.dev/factory/issue/HOME-1938) | `designed` |

## Decision history

| Decision | Date | Record |
| --- | --- | --- |
| Keep `personal-mcp` cluster-internal with zero external ingress until Joe reviews | 2026-12-08 | [HOME-1935](https://factory-plan.jomcgi.dev/factory/issue/HOME-1935#comment-31062) |
