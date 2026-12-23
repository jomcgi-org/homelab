# Renovate

Renovate runs on the factory home cluster through the
[factory Application](../application.yaml).
It loads `values.yaml` then `values-factory.yaml` and renders two Kubernetes
CronJobs in namespace `renovate`. The factory has no Argo Workflows.

| CronJob | Runs (America/Vancouver) | Work |
| --- | --- | --- |
| `renovate` | each hour | Scans the repository and opens dependency PRs. |
| `renovate-apko-lock-maintenance` | Monday at 01:00, or up to 3 days later after an outage | Refreshes every `apko.lock.json` in one PR. |

Both open their PRs as `jomcgi-factory-renovate[bot]`, and the factory reviewer
reviews them. `suspend: true` in `values-factory.yaml` stops a schedule.
HOME-878 moves the scan to a scheduled BuildBuddy action.

Manual runs on 2026-11-15 verified the App's authentication, the bot authorship
and verified commits (#8075). The weekly job is on since 2026-12-19, but the
cluster was down when its first run was due. After the first run, check the Job
and its PR, or its log line `apko pins are current` (HOME-1197).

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

Each Pod's `github-app-token` init container uses Node from the same Renovate
image. It signs an RS256 App JWT with `iat` 60 seconds back and `exp` nine
minutes ahead, then calls `POST /app/installations/{installation-id}/access_tokens`
for `homelab`. It resolves the bot ID with
`GET /users/jomcgi-factory-renovate%5Bbot%5D` and checks the returned login
and type before constructing
`jomcgi-factory-renovate[bot] <id+jomcgi-factory-renovate[bot]@users.noreply.github.com>`.
This lookup uses GitHub's bot user ID, which differs from the App ID.

Only the init container mounts the App Secret. It writes the token and author
to owner-readable files in a memory-backed emptyDir. Renovate mounts that
volume read-only, loads `RENOVATE_TOKEN` and `RENOVATE_GIT_AUTHOR` at startup,
and runs with `username: jomcgi-factory-renovate[bot]` and
`platformCommit: enabled`. Commits go through GitHub's API for verification.
The init script never logs the key, JWT, token, API response bodies or raw
errors. Authentication or bot lookup failure prevents Renovate from starting.

The retired hub used the `renovate-github` OnePasswordItem and a PAT. Joe
deletes the old PAT and `k8s-homelab/renovate-github`.

## Operations

The scan runs hourly (`0 * * * *` in America/Vancouver) with `concurrencyPolicy: Forbid`.
Each Job has a 45-minute deadline and two retries. The deadline includes init
time and retries and stays below the installation token's one-hour lifetime.
Kubernetes retains one
successful Job and up to five failed Jobs, with finished Jobs expiring after
one day. The workspace is a disposable 4 GiB emptyDir.

The runner requests and limits memory at 4 GiB. The repository has more than
500 extracted dependencies; a 2 GiB limit was repeatedly killed during
registry metadata resolution. It runs as the image's non-root UID 12021
with a read-only root filesystem, no extra capabilities and no mounted
Kubernetes API token.

Renovate targets only `jomcgi-org/homelab`, requires the checked-in
`renovate.json`, and disables autodiscovery and onboarding. Package lifecycle
scripts and plugins are disabled. The sole allowlisted post-upgrade command,
`bazel/tools/format/update-python-requirements.sh`, regenerates the root
compiled Python locks. Native uv artifact commands receive `UV_NO_BUILD=true`;
the compiler also refuses source builds. The existing `bazelModDeps`
exception is retained for Bazel lock maintenance.

Ordinary PR creation runs on any scan, with ten concurrent PRs, five per hour
and a three-day release age. Minor and patch updates are batched by ecosystem
(Go, npm, Python, Bazel modules/rules, dev CLI tools and GitHub Actions) while
Helm charts, platform container images and major upgrades remain separate.
Security alerts can open on any scan once a fix is one day old. Dependabot
security updates remain enabled.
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

Every dependency PR needs the factory review, the required checks and the
merge queue. `renovate.json` arms auto-merge for minor, patch and digest
updates, but not for platform paths or held packages. All other PRs need manual
landing, and so does the weekly lock PR.

The weekly job works on the branch `lock-maintenance/apko`. The name is outside
`renovate/`, because Renovate closes a PR on that prefix that it did not open.
The job skips a PR that is held, armed or queued. It replaces only its own
commit: it reads the branch before these checks, and its push fails if the
branch has moved since. If the last commit is from somebody else, the job
leaves the branch and logs `Preserving lock-maintenance/apko`. Merge or close
that PR and delete its branch to let the job start again.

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
GHCR, Docker Hub, Quay, ECR, Chainguard, registry.k8s.io, gcr.io, Bazel Central Registry
and its archive mirror, and the Helm repositories declared in this repository.
It includes their artifact hosts and Node, Go, Bazel and Helm toolchain downloads.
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

After merge, wait for ArgoCD's `renovate` Application to be Synced and Healthy,
its OnePasswordItem to materialize `private-key`, `app-id` and `installation-id`
in Secret `factory-renovate-gh-app`, and its Cilium policy to exist. Check key
names only; do not display Secret values. Confirm `pr-checks` and `factory review`
are required and this App has no bypass.
Suspend the CronJob while re-verifying a credential change.

Ensure no other Renovate Job is running. Manually created Jobs bypass the
CronJob's concurrency policy.

```bash
export KUBECONFIG=~/.kube/factory.yaml
kubectl -n renovate get cronjob renovate
kubectl -n renovate get jobs
run="renovate-manual-$(date +%s)"
KUBECONFIG=~/.kube/factory.yaml kubectl -n renovate create job --from=cronjob/renovate "$run"
kubectl -n renovate logs --follow --pod-running-timeout=10m "job/$run" -c renovate
kubectl -n renovate wait --for=condition=complete "job/$run" --timeout=46m
```

Confirm the init container exits zero and extraction completes without
authentication failures, OOM kills or registry timeouts. If initialization
fails, inspect `kubectl -n renovate logs "job/$run" -c github-app-token` and
pod events; do not dump the Secret or token volume.

Outside Monday's PR window, a successful scan may create no ordinary PR;
that alone does not verify PR authorship or signed commits. For any PR the
run opens, verify author `jomcgi-factory-renovate[bot]` and every commit's
`verification.verified: true`:

```bash
gh pr view <pr-number> --repo jomcgi-org/homelab --json author,autoMergeRequest,headRefOid
gh api repos/jomcgi-org/homelab/pulls/<pr-number>/commits \
  --jq '.[] | {sha, author: .author.login, verified: .commit.verification.verified, reason: .commit.verification.reason}'
```

Verify that only PRs that `renovate.json` allows have an auto-merge request, and
that every PR requires review and checks on its current head.
Suspending the CronJob stops future scheduled Jobs; it does not stop a running
Job or cancel an armed PR.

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
