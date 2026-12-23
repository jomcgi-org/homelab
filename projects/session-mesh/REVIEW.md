# Review: session-mesh

Includes: projects/home-cluster/platform/REVIEW.md

- **Staged off and internal.** Keep `projects/session-mesh/deploy/application.yaml` at `replicaCount: 0` with zero external ingress (`HTTPRoute`, `Gateway`, `Ingress`, Cloudflare Tunnel) until Joe approves live cluster activation.
- **Core protocol invariants.** Preserve `MESH-1` through `MESH-12` ([RFC 1](../../docs/rfc-001-live-session-mesh.md)), including default-deny directed policy, fail-closed `ext_authz`, lease-checked stream cuts, and `$0` default outage fallback for finite spend.
- **OTP and apko pin alignment.** Keep `erlang-27` in `projects/session-mesh/image/apko.yaml` pinned to the exact OTP patch version in `bazel/erlang/repositories.bzl` (`include_erts: false`).
- **Standalone extraction boundary.** Keep homelab cluster manifests inside `projects/session-mesh/deploy/` and zero cluster-specific names inside `control/`, `proto/`, `adapters/`, `chart/`, or `specs/`.
