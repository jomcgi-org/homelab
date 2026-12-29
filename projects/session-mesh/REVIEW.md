# Review: session-mesh

Includes: projects/home-cluster/platform/REVIEW.md

- **Staged rollout and ingress boundary.** Stages 1–3 are live (`ate-bridge`, `broker-meter`, and the Envoy ingress wedge behind `edge` on `mesh-auth.jomcgi.dev`, `jomcgi.app`, and `*.jomcgi.app` under approved `PLAT-2`/`PLAT-3` exceptions in `projects/home-cluster/platform/INVARIANTS.yaml`). Publish chart changes before referencing new values in `deploy/application.yaml` so ArgoCD never reconciles active pods against an incompatible chart revision.
- **Activation prerequisites and live invariants.** Keep [TLS](deploy/resources/tls.yaml), [secrets](deploy/resources/secrets.yaml), [1Password pull secret](deploy/onepassword/templates/onepassword.yaml), [ReferenceGrant](deploy/resources/reference-grant.yaml), and [Cilium](deploy/resources/network-policy.yaml) managed through GitOps.
  - Check GHCR visibility for each image. For private images, assign the pull item in `projects/home-cluster/platform/onepassword/admission.yaml` and set `imagePullSecrets`.
  - Verify that cert-manager issues the regional SPIFFE certificate (`mesh-dist-tls` under `session-mesh-dist-ca`) and separate bridge/meter certificates (`ate-bridge-tls`, `broker-meter-tls`, and `session-mesh-runtime-client-tls` under `session-mesh-bridge-ca`), and that Cilium enforces both directions.
  - Store the shared BEAM `cookie` in `mesh-dist-cookie`, the reply signing ring in `mesh-reply-keys`, and the charge signing ring + public JWKS in `mesh-charge-keys`/`mesh-charge-jwks`, populated once by `session-mesh-secret-init` (so cert-manager renewals of `mesh-dist-tls` never overwrite keys or cookies).
  - Verify `ate-bridge` and `broker-meter` reload TLS credentials (and `broker-meter` reloads `mesh-charge-jwks`) from disk without a pod restart.
  - Keep `factory_v2.mesh_meter_accounts` funded per tenant/subject prefix before wiring live metered callers, and check database ingress from `broker-meter`. Add a migration for each new atespace that calls `factory-broker`, with its `funded` and its `daily_budget`. `mesh_meter_refill_accounts` tops up `funded` once per UTC day and never lowers `used`. Keep `UPDATE` on `funded`, `daily_budget`, `default_user_daily_budget` and `refilled_at` away from the meter roles.
  - List only zones of trusted services in `extensions.meter.chargeTokenMintZones`. A caller in that zone states the actor and session of each charge.
  - A zone in `extensions.meter.chargeHandleAdmitZones` never states who pays. `Mesh.Meter.Service` takes the tenant, user and actor from the open stream of the charge handle, and refuses `subjects`.
  - Set `upstream_target_header` only from the `runtime_ref` that `ResolveEndpoint` returned. Refuse the request when it is absent, and never forward a caller's value.
  - Enforce host-only upstream cookies in `Mesh.Ingress.Headers.sanitize_response/2` (drop any `Set-Cookie` with a `Domain` attribute or reserved mesh prefix). Sandbox previews run on `*.jomcgi.app`, a separate registrable domain from `jomcgi.dev` (RFC 1 §4.1), with durable Postgres route storage (`session-mesh-routes-db`), word-combo ephemeral route IDs, and named aliases restricted to `claimZones: ["coder"]` and tenant admins.
- **App routes.** Keep each list in `wedges.ingress.appRoutes.managedZones` to the zones that the service needs. `bosun_bridge` may manage `bosun_app` only.
  A route of this API always has `allow_groups`. Keep the refusal of the hex host in `Mesh.Ingress.AppRoutes.hidden?/2`, because that host has no audience. `Mesh.RouteSync` applies it to each read, so no grant of a peer or the store reaches the Envoy module.
  Refuse each alias of an actor in a managed zone.
  Drop the groups with the prefix `mesh-zone:` from each identity provider, in the Authentik mapping and in `Mesh.Ingress.Login`. Only the runtime adapter names a service.
  Give `discord_member` no edge to a zone other than `bosun_app`.
- **One-way security audit.** [RFC 1.1 §6](../../docs/rfc-001.1-elixir-envoy-implementation.md#6-example-instantiation-homelab-on-agent-substrate) accepts the write-down risk from `intsec` to `coder`, `reviewer`, `agent_operator` and `discord_guild`.
  Allow only `discover`, `ask` and `notify` with alias `security-audit`. Verify audit events before activation. Grant no reverse edge.
  Only `human_operator` can use `mesh explain` for this tenant. Keep `agent_operator` separate.
- **Core protocol invariants.** Preserve `MESH-1` through `MESH-12` ([RFC 1](../../docs/rfc-001-live-session-mesh.md)), including default-deny directed policy, fail-closed `ext_authz`, lease-checked stream cuts, and `$0` default outage fallback for finite spend.
- **OTP and apko pin alignment.** Keep `erlang-27` in `projects/session-mesh/image/apko.yaml` pinned to the exact OTP patch version in `bazel/erlang/repositories.bzl` (`include_erts: false`).
- **Standalone extraction boundary.** Keep homelab cluster manifests inside `projects/session-mesh/deploy/` and zero cluster-specific names inside `control/`, `proto/`, `adapters/`, `chart/`, or `specs/`.
