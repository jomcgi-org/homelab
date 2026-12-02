# Renovate

The factory daily CronJob remains enabled through runner provisioning. The
replacement BuildBuddy schedule targets 12:00 UTC on the mirror default branch.

## GitHub credential

The factory OnePasswordItem `renovate/factory-renovate-gh-app` uses
`vaults/k8s-homelab/items/factory-renovate-gh-app`. Joe created the
`jomcgi-factory-renovate` GitHub App on 2026-11-15 and installed it only on
`jomcgi-org/homelab`. It has write access to contents, pull requests, workflows,
issues, commit statuses and merge queues, and read access to checks,
Dependabot alerts and metadata. It is absent from the ruleset's bypass list.
The SSH Key item's `private key` field becomes Secret key `private-key`,
alongside text fields `app-id` and `installation-id`, matching
[the factory App's layout](../../../../factory/ARCHITECTURE.md#inputs-from-joe).

The weekly helper and external scan read the App key from Operator-generated
Secret volumes. The external scan requires a separate BuildBuddy installation
with a dedicated workflow executor. Connect it to a read-only mirror that
has exactly one branch, `renovate-scan`, set as its default. Replicate only
reviewed upstream main commits into that ref. A push to it matches no action
in buildbuddy.yaml. Disable pull requests and
restrict all ref writes to the default-branch replication service. Restrict
ExecuteWorkflow and executor registration to the delivery operators. Shared
homelab CI must have no access to the executor, its Docker socket, its mirror
write credential, or its BuildBuddy control plane. An action name or pool
label in branch-controlled YAML cannot enforce this boundary.

On the external Cilium cluster, create the renovate namespace and install the
1Password Operator. From the chart directory, render the external item with
`helm template renovate . -n renovate -f values-factory.yaml --show-only templates/onepassworditem.yaml`
and apply that manifest in the external cluster. Apply `../external-runner` there. Apply its
`daemon-pod-patch.yaml` to the dedicated Docker daemon Deployment. Provide
Docker CLI 28.5.2 (the static Linux client for the runner architecture) at
`/opt/renovate/docker-cli/bin/docker` and its Unix socket at `/run/renovate-docker/docker.sock` inside the dedicated
workflow runner. Set the non-secret RENOVATE_ISOLATED_RUNNER=true only in
that installation to activate the action. Use a Unix-only daemon with no TCP listener and mount its
socket only into that runner. Both action containers join the daemon pod's
network namespace, so the same Cilium policy as the factory job controls DNS
and HTTPS. Only the minting container mounts the App key. The scan receives
the installation token and public author over stdin.

Push a mirror update and confirm it starts no action. Verify that scheduled
and manual dispatch select only `renovate`. Give the mirror no publishing
credentials.

Before cutover, confirm policy enforcement on the daemon pod, including a
denied connection to an unlisted HTTPS destination and denial of port 80.
Verify that a branch run in shared CI cannot access the socket and that the
isolated installation rejects branch refs. Keep the App key out of BuildBuddy
workflow secrets. This repository supplies the policy and volume configuration;
the isolated BuildBuddy installation, mirror and executor require provisioning.

## Operations

Renovate targets only `jomcgi-org/homelab`, requires the checked-in
`renovate.json`, and disables autodiscovery and onboarding. Package lifecycle
scripts and plugins are disabled. The sole allowlisted post-upgrade command,
`bazel/tools/format/update-python-requirements.sh`, regenerates the root
compiled Python locks. Native uv artifact commands receive `UV_NO_BUILD=true`;
the compiler also refuses source builds. The existing `bazelModDeps`
exception is retained for Bazel lock maintenance.

Ordinary PR creation defaults to before 06:00 Monday in America/Vancouver,
with five concurrent PRs, two per hour and a three-day release age. Security
alerts can open on any scan once a fix is one day old. Dependabot security updates remain
enabled.
See [coverage and holds](COVERAGE.md) for exclusions and generated files.

OpenTelemetry and Pydantic/core family PRs can be created on any scan,
including ordinary updates. Renovate 44.14.10 takes a grouped branch's
schedule from its first dependency, so an unaffected peer must also be
eligible outside Monday. Ordinary family updates keep the normal creation
limits, the three-day release age and `strict` internal checks: Renovate
proposes only releases at least three days old and creates no branch while
every member is pending. Each family publishes its members to PyPI within
minutes, so the members age together. Security alert members contribute
explicit unlimited PR, branch and hourly commit limits; Renovate's grouped
limit calculation honors an unlimited member even when it sorts after an
unaffected dependency.

## Review and auto-merge

Dependency PRs require manual landing through independent review, required
checks and the merge queue. Both Renovate and the weekly factory apko job
leave auto-merge disabled. The weekly job skips armed or queued PRs before
regenerating or pushing locks.

Before rollout, reconcile **all open Renovate PRs**, including daily dependency
updates. Inspect both `autoMergeRequest` and `mergeQueueEntry` in GitHub.
A queued PR can have an empty `autoMergeRequest`.

1. For each PR with auto-merge enabled, disable auto-merge on GitHub.
2. For each queued PR, check its timeline. Remove entries created by automatic
   landing from the merge queue. Preserve deliberate manual submissions through
   the normal review and queue controls. Resolve unclear provenance with the
   landing owner before proceeding.
3. Refresh the full list and confirm that no Renovate PR has an armed request
   or an automatic queue entry. Record the PR numbers, actions and verification
   time on HOME-88. Complete this check before rollout and repeat it after
   the first daily scan under the new policy before relying on manual landing.

The maintenance CronJob does not set `MAINTENANCE_AUTOMERGE_ENABLED`, so its
publisher never arms auto-merge. The separate CI credential isolation work is
[#7005](https://github.com/jomcgi-org/homelab/issues/7005).

## Network

The [namespace policy](../resources/network-policy.yaml)
selects only Renovate pods and permits TCP 443 to GitHub and the registries
used by the enabled managers: npm, PyPI, the Go proxy and checksum service,
GHCR, Docker Hub, Quay, ECR, Chainguard, registry.k8s.io, Bazel Central Registry,
and the Helm repositories declared in this repository. It includes their
artifact hosts and Node, Go, Bazel and Helm toolchain downloads.
Cilium selects the pod by its `app.kubernetes.io/name: renovate` and
`app.kubernetes.io/instance: renovate` labels. Its existing `api.github.com`
TCP 443 grant also covers the init container, which shares the pod's network
endpoint. Cilium's cluster baseline supplies DNS to CoreDNS through its DNS proxy.
There is no ingress, world egress or Kubernetes API grant.

Add a registry's DNS names with the dependency that first needs it.
`*.githubusercontent.com` and `*.quay.io` cover those providers' artifact
hosts; `*-docker.pkg.dev` covers registry.k8s.io's regional redirects.
The other entries are exact names. These are DNS/IP and port rules,
not URL-path filters. Check Cilium drops during the first run for any new
upstream redirect before proposing a narrower source addition.

## Verify one run

After the action reaches the default branch and the isolated runner is ready,
confirm no factory scan is in flight and start the manual scan between factory
runs, outside the 12:00 UTC trigger, with enough time for its 45-minute
deadline. Enable RENOVATE_ISOLATED_RUNNER for the manual dispatch and
disable it again before the daily trigger while the factory schedule exists.
Use ExecuteWorkflow with action name `renovate`. Check the invocation and
the resulting Python dependency PR for regenerated locks. Check that
`PodsUnschedulable{namespace="renovate"}` is inactive.

Outside Monday's PR window, a successful scan may create no ordinary PR;
that alone does not verify PR authorship or signed commits. For any PR the
run opens, verify author `jomcgi-factory-renovate[bot]` and every commit's
`verification.verified: true`:

```bash
gh pr view <pr-number> --repo jomcgi-org/homelab --json author,autoMergeRequest,headRefOid
gh api repos/jomcgi-org/homelab/pulls/<pr-number>/commits \
  --jq '.[] | {sha, author: .author.login, verified: .commit.verification.verified, reason: .commit.verification.reason}'
```

Verify that each dependency PR has no auto-merge request and requires review
and checks on its current head.

Only after the delivery owner verifies an isolated scan and eligible Python PR,
set `dailyScanEnabled: false` in the factory values through a reviewed
cutover change. This removes the daily CronJob from the Application render.
Retire its scan-only templates with that change. Confirm Argo CD prunes the Job schedule and the namespace alert is
inactive. Enable RENOVATE_ISOLATED_RUNNER for scheduled operation. To roll back, disable isolated dispatch and restore the factory
CronJob through GitOps after any in-flight scan finishes. Decommission the
external runner and its Operator item after any in-flight action finishes. Existing
PRs survive rollback.

## Repository checks

From the repository root, validate `renovate.json` with the deployed version:

```bash
pnpm --package=renovate@44.14.10 dlx renovate-config-validator --no-global renovate.json
```

HOME-279 validation on 2026-11-18 returned exit code 0 and
`Config validated successfully against 1 file(s)` for the repository config
with SHA-256 `9a4b11f4d38c862201cfcf1677bb3b9d210637eed4c37905b21c5265688a5d4f`.
The validator used its RegExp fallback because RE2 was unavailable.
Required CI runs `//projects/home-cluster/platform/renovate/chart:config_validator_test` in
the Renovate image and checks that an unknown repository option fails validation.

`ci` is the local validation entry point. CI runs the Bazel targets
`//projects/home-cluster/platform/renovate/chart:dependency_policy_test` and
`//projects/home-cluster/platform/renovate/chart:factory_deployment_test`, plus Helm rendering and
linting for the factory Application. The policy tests cover extraction,
manual landing for all update types, retained holds and queue preflight.
The deployment test follows the actual ArgoCD roots and values order,
checks the App item, init container, memory-backed token handoff, absence of a
Secret-backed `RENOVATE_TOKEN`, deadline and pod egress. The policy suite executes the init script with a
generated RSA key and mocked GitHub responses to check JWT claims/signatures,
bot identity, file permissions and credential-safe failure handling.

These checks validate repository configuration. Credential acceptance,
network reachability and the first run still require live verification.
