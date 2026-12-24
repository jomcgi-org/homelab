# Review: session-mesh

Includes: projects/home-cluster/platform/REVIEW.md

- **Staged rollout and internal boundary.** Keep external ingress (`HTTPRoute`, `Gateway`, `Ingress`, Cloudflare Tunnel) disabled until separately approved. Publish chart changes while scaled to zero before activating three replicas so ArgoCD never reconciles active pods against an incompatible chart revision.
- **Activation prerequisites.** Enroll [TLS](deploy/resources/tls.yaml), [secrets](deploy/resources/secrets.yaml), [1Password pull secret](deploy/onepassword/templates/onepassword.yaml), and [Cilium](deploy/resources/network-policy.yaml) through GitOps before scaling.
  - Check GHCR visibility for each image. For private images, assign the pull item in `projects/home-cluster/platform/onepassword/admission.yaml` and set `imagePullSecrets`.
  - Verify that cert-manager issues the regional SPIFFE certificate (`mesh-dist-tls` under `session-mesh-dist-ca`) and separate bridge mTLS certificates (`ate-bridge-tls` and `session-mesh-runtime-client-tls` under `session-mesh-bridge-ca`), and that Cilium enforces both directions.
  - Store the shared BEAM `cookie` in its dedicated `mesh-dist-cookie` Secret and the shared reply signing ring in `mesh-reply-keys`, populated once by `session-mesh-secret-init` (so cert-manager renewals of `mesh-dist-tls` never overwrite the cookie).
  - Verify `ate-bridge` reloads its TLS server certificate and client CA bundle from disk on cert-manager renewal without a pod restart.
  - Before enabling metering, apply the [meter schema](homelab/broker-meter/schema.sql) as the database owner. Fund every subject prefix in microdollars. Check database ingress from `broker-meter`.
  - Set `adapters.runtime.endpoint` with mutual TLS, enable distribution TLS, and enable the disruption budget when scaling to three replicas. Keep external ingress disabled.
- **One-way security audit.** [RFC 1.1 §6](../../docs/rfc-001.1-elixir-envoy-implementation.md#6-example-instantiation-homelab-on-agent-substrate) accepts the write-down risk from `intsec` to `coder`, `reviewer`, `agent_operator` and `discord_guild`.
  Allow only `discover`, `ask` and `notify` with alias `security-audit`. Verify audit events before activation. Grant no reverse edge.
  Only `human_operator` can use `mesh explain` for this tenant. Keep `agent_operator` separate.
- **Core protocol invariants.** Preserve `MESH-1` through `MESH-12` ([RFC 1](../../docs/rfc-001-live-session-mesh.md)), including default-deny directed policy, fail-closed `ext_authz`, lease-checked stream cuts, and `$0` default outage fallback for finite spend.
- **OTP and apko pin alignment.** Keep `erlang-27` in `projects/session-mesh/image/apko.yaml` pinned to the exact OTP patch version in `bazel/erlang/repositories.bzl` (`include_erts: false`).
- **Standalone extraction boundary.** Keep homelab cluster manifests inside `projects/session-mesh/deploy/` and zero cluster-specific names inside `control/`, `proto/`, `adapters/`, `chart/`, or `specs/`.
