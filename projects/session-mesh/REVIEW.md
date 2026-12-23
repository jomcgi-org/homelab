# Review: session-mesh

Includes: projects/home-cluster/platform/REVIEW.md

- **Staged off and internal.** Keep `projects/session-mesh/deploy/application.yaml` at `replicaCount: 0` with zero external ingress (`HTTPRoute`, `Gateway`, `Ingress`, Cloudflare Tunnel) until Joe approves live cluster activation.
- **Activation prerequisites.** Keep only `application.yaml` in the deployment Kustomization. After approval, enroll [TLS](deploy/resources/tls.yaml) and [Cilium](deploy/resources/network-policy.yaml) through GitOps before scaling.
  - Check GHCR visibility for each image. For private images, verify the namespace pull secret and set `imagePullSecrets`. Verify namespace admission and a pull with the release ServiceAccount.
  - Verify that cert-manager issues the regional SPIFFE certificate and that Cilium enforces both directions. Check the peer policies for Substrate and the broker.
  - Supply the shared BEAM `cookie` from 1Password. Verify that `mesh-dist-tls` retains it alongside `tls.crt`, `tls.key` and `ca.crt` across renewal.
  - Supply the same `replyKeys` Secret on all replicas. Check the broker holder IDs against the mounted service credentials and verify gRPC TLS.
  - Before enabling metering, apply the [meter schema](homelab/broker-meter/schema.sql) as the database owner. Fund every subject prefix in microdollars. Check database ingress from `broker-meter`.
  - Set `adapters.runtime.endpoint`. Enable distribution TLS and the disruption budget before scaling to three replicas. Keep external ingress disabled.
- **One-way security audit.** [RFC 1.1 §6](../../docs/rfc-001.1-elixir-envoy-implementation.md#6-example-instantiation-homelab-on-agent-substrate) accepts the write-down risk from `intsec` to `coder`, `reviewer`, `agent_operator` and `discord_guild`.
  Allow only `discover`, `ask` and `notify` with alias `security-audit`. Verify audit events before activation. Grant no reverse edge.
  Only `human_operator` can use `mesh explain` for this tenant. Keep `agent_operator` separate.
- **Core protocol invariants.** Preserve `MESH-1` through `MESH-12` ([RFC 1](../../docs/rfc-001-live-session-mesh.md)), including default-deny directed policy, fail-closed `ext_authz`, lease-checked stream cuts, and `$0` default outage fallback for finite spend.
- **OTP and apko pin alignment.** Keep `erlang-27` in `projects/session-mesh/image/apko.yaml` pinned to the exact OTP patch version in `bazel/erlang/repositories.bzl` (`include_erts: false`).
- **Standalone extraction boundary.** Keep homelab cluster manifests inside `projects/session-mesh/deploy/` and zero cluster-specific names inside `control/`, `proto/`, `adapters/`, `chart/`, or `specs/`.
