# Security Model

Current state of the controls that hold the homelab together, and where
each one is enforced. Built controls, committed deployment gates and dated
live observations are distinct; repository configuration alone proves no
rollout. Findings are recorded privately. The [threat model](THREAT-MODEL.md)
lists assets and controls.

Read this first for any security-sensitive change. For anything that
serves data on the public apex, read the
[jomcgi-site architecture](../projects/jomcgi-site/ARCHITECTURE.md) next.

## Where things run

Everything runs on the factory home cluster. Its ingress, identity, network,
sandboxing and admission controls are in the
[factory cluster architecture](../projects/home-cluster/ARCHITECTURE.md):
"Ingress and identity" and "Security controls". The
[factory trust boundaries](THREAT-MODEL.md#trust-boundaries) map them to
attacker positions.

The GKE hub retired (HOME-262). Its lanes, Cloudflare Access gate, Tailscale
operator, Polylane agent and monolith controls are at tag
[`hub-final`](https://github.com/jomcgi-org/homelab/blob/hub-final/docs/security.md).

## Secrets

Every external credential enters the cluster as an `OnePasswordItem` CR
synced by the 1Password Connect operator; its bootstrap secrets are created
out of band (`projects/home-cluster/platform/onepassword/`). External Secrets
Operator is `live` in `external-secrets` and mints short-lived Dependabot
GitHub App tokens in `factory-credentials`; main broker keys and the R2
cutover stay `designed`
([credential design](../projects/home-cluster/platform/external-secrets/README.md)).
Never hardcode a secret; values files reference 1Password item paths or a
`secretRef`.

No automated check on secret hygiene runs in CI beyond Semgrep Managed
Scans' registry rules: the repo's own rules for a hardcoded secret or an
empty item path were removed (#4777), so review has to catch them.

**Why.** One external secret store with a CR per item keeps every
credential out of git and every consumer declarative.

## Public tier

`jomcgi.dev` is a static site on a Cloudflare Worker
([jomcgi-site](../projects/jomcgi-site/README.md)). The Worker serves only the
built pages and the published objects in `data/sources.json`; it has no
database role and no backend route.

- **Published posts pass a content gate.** `projects/jomcgi-site/posts/public_content.py`
  fails the posts generator on in-cluster hostnames, private addresses, node
  and brick names, bucket URIs, 1Password references and secret-shaped
  assignments. The PR content scan in `buildbuddy.yaml` reports the same
  markers. Only the 1Password admission list may add vault item paths
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1515#comment-23162)),
  and only the Home Assistant manifest may add private IPv4 addresses for LAN
  device egress
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2024#comment-32347)).
  The 1Password admission list runs in `Warn` and `Audit` mode (it does not
  `Deny`).
  It is a fixed marker list: an identifier matching no marker publishes
  verbatim. #5275 closed completed for that content gate; this
  residual limitation has no open tracker.

The hub public tier (`monolith-public`, `public_reader` on `monolith-pg`) is
retired with the hub (HOME-262). Its controls are at tag
[`hub-final`](https://github.com/jomcgi-org/homelab/blob/hub-final/docs/security.md#public-tier).

## Findings and threat model

[`docs/THREAT-MODEL.md`](THREAT-MODEL.md) holds the structure of the threat
model for the factory home cluster: assets, attacker positions, trust boundaries and
the controls on each boundary. It lists no open findings. A finding is
recorded in a private security project, and its fix is a HOME ticket in
neutral words. Depth lives in each project's STPA security lens
(`projects/<domain>/stpa/security.json`, rendered into `STPA.md`), where
every security row carries a `status` (`enforced-prod`, `enforced-dev`,
`shipped-off`, `designed`, `none`) and an `issue`. The procedure for adding,
closing and reviewing a finding is
[`docs/runbooks/threat-model-maintenance.md`](runbooks/threat-model-maintenance.md).

(see: `docs/THREAT-MODEL.md`, `docs/runbooks/threat-model-maintenance.md`, `projects/*/stpa/security.json`)

**Why.** Joe decided on 2026-11-17 that findings do not reach the public
repository
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-230#comment-2061)).
The earlier ranked index accepted the public cost because public GitHub
issues were the source of truth for each finding. Those issues moved to
itsaplan on 2026-11-15, so that reason ended. The first per-domain threat
model went stale within two days of merging (ADR security/007), and the STPA
security lens replaced per-domain prose models (#5294): it keeps each
project's analysis as extracted rows.

## Static checks and review gates

What a change is checked against, and by what. A row marked review-only is
a convention this document asks for and nothing enforces.

| Check | Mechanism | State |
|-------|-----------|-------|
| Semgrep registry rules | Semgrep Managed Scans, configured on the Semgrep side | live; not in this repo |
| Chart admissibility (kubeconform) | `//bazel/helm:chart_admissibility_test`, `chart-admissibility-test.sh` and `admissibility.bzl` | landed; validates the explicit `MANIFEST_SETS` in `bazel/helm/BUILD` against pinned Kubernetes and CRD schemas; completeness checks retain explicit skips |
| Pod hardening and privilege | Pod Security admission, `baseline` enforced by default (`projects/home-cluster/nodes/pod-security.yaml`) | live; named namespaces opt out by label |
| Published doc content | `public_content.py` in the Format stage | live in CI, marker list only |
| Retired ADR path guard | `bazel/tools/format/doc_links/check_doc_links.py` | live in CI |
| STPA security rows carry `status` and `issue` | the validator in `docs/agents/stpa.md` BLOCK A | at authoring time |
| Em-dashes, writes to the retired plans directory | PreToolUse hooks in `.claude/settings.json`, `bazel/tools/hooks/` | Claude-side only; a hand edit or any other agent bypasses them |
| Chart `version:` and `targetRevision:` moved on a branch | `bazel/tools/ci/chart_version_guard.py` in PR checks | every author; lowering a pin (the revert lever) is allowed |
| `kubectl` read-only (Claude may write to the factory home cluster with a `KUBECONFIG=~/.kube/factory.yaml` prefix while it is bootstrapped) | `bazel/tools/hooks/block-kubectl-mutate.sh` for Claude's shell; `source_ratchet.py` for writes committed into scripts | no agent-identity RBAC yet, so another agent's shell is unguarded |
| Hand-pinned digests on repo-built images, in-cluster URLs in source, sync Session I/O in `async def` | `bazel/tools/ci/source_ratchet.py` in PR checks | new instances only; existing ones grandfathered; `ratchet-allow` opt-outs visible in review |

**Adding or changing a service, what to verify by hand**, because the
column above says nothing will do it for you:

- Non-root (uid 65532), `readOnlyRootFilesystem`, `allowPrivilegeEscalation:
  false`, `drop: [ALL]`, `seccompProfile: RuntimeDefault` in the chart. Any
  exception needs a namespace Pod Security label and a stated reason.
- CPU and memory requests and a memory limit.
- What the pod reaches and what reaches it. The factory cluster is
  default-deny, so each flow needs a Cilium policy.
- Secrets only as `OnePasswordItem`.
- Ingress as an `HTTPRoute` on the `edge` Gateway, which applies Authentik
  sign-in; never a `LoadBalancer` or an `Ingress`.
- Anything served on the public apex: the jomcgi-site deploy source list
  (`projects/jomcgi-site/data/sources.json`).
- Identity comes from a verified claim or token, never from a header a
  caller can set; hand-pinned image digests go stale after the next
  rebuild.

(see: `bazel/tools/hooks/`, `.claude/settings.json`)

**Why.** Semgrep was moved into Bazel so a rule would run as a cached test
with hermetic, digest-pinned inputs (ADR security/001). Its fail-open wrapper
let the engine stop scanning without a red, so for months the repo's 93
custom rules enforced nothing, and the semgrep guest that also carried them
went unused. Both were removed (#4777) in favour of Semgrep Managed Scans,
which is why the list above states enforcement rather than intent.

## Decision history

The ADR files were removed on 2026-09-06 (#4667); `git log -- docs/decisions/`
has the full text.

Rationale only; these records describe decisions, not current state. This
document carries what shipped.

| ADR | Decision | Status today | Disposition |
|-----|----------|--------------|-------------|
| security/001 Hermetic Semgrep via Bazel | vendor `semgrep-core` as an OCI artifact and run rules as cached Bazel tests | Superseded: the Bazel layer never scanned and was removed; CI scanning is Semgrep Managed Scans (#4777) | deleted |
| security/002 Semgrep rule generation via RL | RL-finetuned model generates rules from CVEs | Deprecated; nothing live | deleted |
| security/003 gVisor RuntimeClass | `runsc` for agent sandbox pods | Superseded by Firecracker guests; #3894 closed not planned | deleted |
| security/004 Public read-only service isolation | separate public composition, `public_reader` on a replica, default-deny egress | Composition, role, replica, imports test and private rootfs hardening shipped; #3897 completed staged default-off policy support; [#5277](https://github.com/jomcgi-org/homelab/issues/5277) (private enforcement) closed not planned, so private enforcement is not done; umbrella #3895 closed not planned | deleted |
| security/005 Public chat adversarial hardening | Turnstile sessions, reserved headroom, server-side limits, DB-confined retrieval | Notes-chat retention and takedown built (#3899 completed); its public chat endpoint was later retired. Grimoire chat retains the budgets and off-cluster inference; the legacy purge covers only `chat_public` | deleted |
| security/006 Friends authorization lane | `/moving` on `friends.jomcgi.dev` behind an authentik `family` group | Accepted, shipped (#4968) | deleted |
| security/007 Aggregate threat model index | one ranked index over labelled issues, re-ranked by hand | Accepted; decisions 1, 2 and 4 live, decision 3 superseded by STPA lenses (#5294) | deleted |
