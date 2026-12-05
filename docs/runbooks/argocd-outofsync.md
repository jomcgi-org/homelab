# ArgoCD OutOfSync / Stuck Deploy Runbook

A decision tree for diagnosing ArgoCD apps that are OutOfSync, stuck mid-sync, or Degraded when nothing looks wrong. These are the failure modes that have actually shown up in this cluster, in the order to check them.

The healer acts first when ArgoCDAppStuck fires after one hour. It hard-refreshes the app, then terminates any wedged operation and requests a sync without pruning. It reserves at most three attempts per revision. When ArgoCDHealFailed fires, check the healer's availability and read the last sync result before intervening.

## Step 0: is the app actually progressing?

Always start here:

```bash
kubectl -n argocd get application <app> -o yaml
```

Look at `status.sync.status`, `status.operationState` (phase, message, startedAt), and `status.health.status`. Everything below is a diagnosis for a specific pattern in that output.

## Stale chart-render cache

**Symptom:** a chart TEMPLATE change (not just a values change) deployed, but the live pod is missing a newly added env var, volume, or similar, even though the OCI chart digest and the git values are correct.

**Cause:** ArgoCD's repo-server can serve a stale cached render of the chart.

**Fix:** if you have read-only access, give the Application name to a cluster operator with permission to patch Applications in the `argocd` namespace. The operator can force the repo-server to re-pull and re-render with a hard refresh:

```bash
kubectl -n argocd annotate application <app> argocd.argoproj.io/refresh=hard --overwrite
```

This has recurred at least three times: whenever git values and the OCI chart digest both look correct but the live manifest disagrees, suspect this first before digging further.

## Multi-app PR rollout ordering

**Symptom:** a PR that changes two apps (e.g. one service enabling auth + another sending the token) produces a window of real errors (401s) between the two rollouts, because ArgoCD rolls the apps at different speeds.

**Fix (prevention):** for a hard cutover, split into two PRs and ship the caller/compat side first, then the enforcing side. Post-merge errors during a known two-app rollout window are expected; verify both apps converged before debugging.

## Same-version chart republish wedge

**Symptom:** `sync=OutOfSync` and `operationState=Succeeded` coexist forever, and won't clear no matter how many times selfHeal runs.

**Cause:** a code merge without a chart version bump republishes the SAME chart version with new image tags. ArgoCD's last sync operation succeeded against what it pulled at the time, but the pull is mutated underneath it, so the diff never converges. This is largely prevented since the idempotent-publish change in `bazel/helm/push.sh.tpl`, but can still surface if a merge slips through without a version bump.

**Fix:** PRs carry no chart version. The version is computed and published on main and then committed back by `chart-version-bot`. If a merge has not deployed, check whether that write-back commit landed: `git log --author=chart-version-bot -3 origin/main`. If main CI's publish went green but the write-back did not, the chart is in the registry and main simply does not reference it yet, so re-run the action rather than opening a bump PR. Another sync is not the fix in either case.

## Main pr-checks run killed by the workflow wall clock before the publish

**Symptom:** a merged commit never deploys, and its `pr-checks` main invocation reports `Failed` after running for almost exactly one hour. Every `image.push` child invocation is green; there is no chart publish output after them and no `chart-version-bot` write-back commit (`git log --author=chart-version-bot -3 origin/main` shows nothing for the merge).

**Cause:** the third documented way a merge can end up deployed-but-for-nothing or not-deployed-at-all (alongside the same-version republish wedge above and the ruleset-refused write-back in `write-back-versions.sh`): the `pr-checks` main run hit BuildBuddy's default workflow wall clock BEFORE reaching the publish stage. The ordering runs the expensive, retryable work first (image builds) and the cheap, must-not-be-skipped work last (chart publish plus write-back), so a wide apko rebuild that fills the budget loses exactly the part that cannot be lost. Any change invalidating many apko images at once has this shape: a Renovate lock refresh, a base image bump.

First seen on 1e63fee7 (invocation 06feb469): #4862 refreshed 14 apko locks, all 14 images rebuilt cold, the pushes spanned ~52 green minutes, and the action was killed at 3600s with the publish never started.

**Fix:** re-run the `pr-checks` main run (an empty `ci:` retrigger commit or a re-run from the BuildBuddy UI). Every stage is idempotent: `push-changed.sh` skips content-identical images, `push.sh.tpl` skips versions already published, and the next clean run computes and writes back. If a kill lands MID-publish instead of before it, the result is charts in the registry with no write-back; check whether the highest published `charts/*` version outruns main's `Chart.yaml` and simply re-run to converge.

`pr-checks` now sets an explicit `timeout: "2h"` in `buildbuddy.yaml`, including for its main run, sized for a 14-image cold rebuild plus publish. Recurrence therefore needs a wider rebuild than that. If runs STILL die at almost exactly one hour, the cap is BuildBuddy-side (plan tier, or a remote_runner_default_timeout experiment clamping explicit requests), not the YAML field, and only BuildBuddy can lift it.

## Duplicate env var name in a container

**Symptom:** permanent phantom OutOfSync that never converges, even after repeated syncs.

**Cause:** the chart renders N env entries for a container, but two of them share the same name. The Kubernetes API server collapses duplicate env names on apply, last occurrence wins but keeps the first occurrence's position, so live reads back fewer entries than the chart renders. The diff is real but structural, not a transient sync issue.

**Diagnose:** render the exact OCI chart version with `helm template` and diff it against `kubectl get deploy -o json`, stripping server-added defaults and whatever the app's `ignoreDifferences` already excludes.

**Fix:** remove the duplicate in the chart. A CI check in `ci-diff-manifests.sh` now catches this at PR time, so it should not reach prod again, but old duplicates already deployed still need a manual chart fix.

## Phantom OutOfSync from ServerSideApply and an undeclared schema default

**Symptom:** an app is `OutOfSync` but `Healthy`, nothing in the cluster is wrong, and selfHeal re-syncs forever without converging. The offending resource differs only by a field nobody wrote, typically one a CRD schema defaults.

**Cause:** `ServerSideApply=true` changes what the diff means. Client-side apply does a 3-way merge against `last-applied-configuration` and treats a field that is in live but absent from both desired and last-applied as somebody else's, so server defaults are invisible. SSA diffs on field OWNERSHIP instead: a field the chart never declared is missing from the predicted state while the apiserver has defaulted it into live, and that gap can never close.

**Diagnose:** sign in to [factory Argo CD](https://factory-argocd.jomcgi.dev) through Authentik, open the Application, and inspect the diff for the OutOfSync resource to identify the defaulted field.

**Fix:** DECLARE the defaulted field in the chart, so ArgoCD owns it and the prediction matches live. Prefer that to ignoring the field. An ignore also hides real changes to it, and the list for this class naturally includes `backendRefs[].weight`, which is live traffic shaping: a deliberate weight change would be silently dropped while the app still reported Synced. Same lesson as `/spec/replicas` in `projects/home-cluster/platform/argocd/chart/values.yaml`.

Ignore only when the manifest comes from an upstream chart you cannot edit.

## ignoreDifferences at the Application level

An earlier note here said `spec.ignoreDifferences` on the Application is inert, observed on v3.1.6. That is NOT true on v3.1.8: an app-level block on the `argocd` Application demonstrably suppressed the HTTPRoute default drift while `kargo`, which lacked one, drifted on the identical fields. Verify against the running version before relying on either behaviour.

Note that suppressing the diff is not the same as not applying the value; that still needs `RespectIgnoreDifferences=true`.

Do not remove an associative list key with an ignore expression. Container ports
are keyed by `containerPort` and `protocol`. Ignoring `ports[].protocol` on the
SPIRE StatefulSet left ArgoCD's normalized object without that key, so server-side
diff failed with `associative list with keys has an element that omits key field
"protocol"`. The live ports already had `protocol: TCP`; the ignore expression
created the invalid comparison input. Preserve the key and let the API server
default TCP during the server-side dry run when the upstream chart omits it.

**Historic note (v3.1.6).** The global normalizer is still the right home for anything that should apply fleet-wide, and is the only option for a resource no single Application owns: `projects/home-cluster/platform/argocd/chart/values.yaml`, under `resource.customizations.ignoreDifferences`. This was proven by checking `/api/v1/applications/<app>/managed-resources` and confirming `normalizedLiveState` was unaffected by an app-level ignore but respected a global one.

## Stuck sync operation

[ArgoCDAppStuck](https://factory-runbooks.jomcgi.dev/ArgoCDAppStuck) fires after one hour with a Running or Terminating operation, a Failed or Error operation on an unsynced app, or Degraded or Missing health. OutOfSync alone after a successful sync is drift.

Factory Applications retry failed automated syncs indefinitely with backoff (`retry.limit: -1`). With `retry.refresh: true`, the next retry picks up a fix merged to main.

After the fix lands on main, open the last sync result. If the old revision is still Running, check which resource it is waiting for. For example, inspect the PreSync hook Job, its Pod events and logs to confirm the hook has stopped making progress. If the operation is wedged, ask an authorized Argo CD operator to terminate it. Wait until no operation is active, then recheck the app. Select Sync for the fixed revision only if the app still needs it.

If the cause was fixed outside Git while retries are running, an authorized Argo CD operator can select **Terminate**, then **Sync**. The factory grants admin access to the `factory-operators` and `authentik Admins` groups. [Factory RBAC](../../projects/home-cluster/platform/argocd/chart/values-factory.yaml)

## Fleet-wide freeze via the root app

`factory-root` syncs `projects/home-cluster/root`, whose Application `factory` syncs `projects/home-cluster`. If either is wedged, nothing downstream deploys, including merged chart bumps that look fine in git.

Known wedge modes:

- **Stuck PreSync hook Job**: a hook Job blocks the operation indefinitely.
- **Dangling kustomize reference**: a file was deleted but is still listed in a `kustomization.yaml`. This puts the root into `ComparisonError` with `sync=Unknown`.
- **Kept Job with a changed template**: an Application with `ServerSideDiff=true` dry-runs every rendered resource. If a kept Job's rendered template changes (a new image), the dry run fails with `field is immutable`, and the Application goes to `ComparisonError` with `sync=Unknown`. `ignoreDifferences` does not stop the dry run. `software-factory` stopped this way on 2026-11-25 on `discord-import-1`. Stop rendering the finished Job, or give each run a new Job name.

**Diagnose:**

```bash
kubectl -n argocd get application <app> -o jsonpath='{range .status.conditions[*]}{.type}: {.message}{"\n"}{end}'
```

**Fix:** correct the git issue (remove the stuck hook, the dangling reference or the kept Job), then follow the [hard-refresh operator handoff](#stale-chart-render-cache).

## App is Degraded but no resource in the tree looks degraded

**Cause:** this app has `status.resourceHealthSource: appTree`, which means per-resource health is not populated in `status.resources[]`. You have to walk the resource tree by hand to find the actual unhealthy resource.

**Example root cause seen in practice:** a `OnePasswordItem` was `Ready=False` because the underlying vault item was never created. Nothing about that showed up as a top-level Degraded resource until the tree was walked.

## "Is my fix live?"

The question that matters is "which commit is this chart version built from", not "did a newer chart deploy". A chart bump that merged just before yours can roll out first and look like your fix landed when it didn't.

```bash
git log origin/main -- <svc>/chart/Chart.yaml
```

Match the chart version currently synced against the version history here, and confirm your commit is actually included in that version, not just that some newer version deployed.

## CI flakes (not an ArgoCD issue, but shows up in the same investigations)

**BES sidecar flake:** BuildBuddy's BES sidecar occasionally produces `invalid-peer` WRN log lines and exit code 38 that look like a test failure but are not.

**Before retriggering:** verify there is no genuine test failure first, quote the actual log line, do not assume flakiness. Once confirmed:

```bash
git commit --allow-empty -m "ci: retrigger after BES sidecar flake"
git push
```

**Docker Hub anonymous-pull 429s:** CI handles this with an authenticated `docker login` using BuildBuddy secrets. If you see a 429 locally instead, authenticate your own Docker Hub session rather than treating it as a CI bug.

## Healer activation and rollback

Keep the healer disabled until release CI has passed the patched endpoint tests and published both server and worker digests. Pin `argo-cd.server.image.repository` to `ghcr.io/jomcgi-org/homelab/argocd-factory` and its tag to the published digest-qualified tag. Wait until all server pods run that digest. Verify the argocd-sync-healer admission policy and Deny binding, the get and sync grants for default/grafana and default/sync-healer-test, and the worker network policies. Then set `argo-cd.configs.cm["accounts.sync-healer.enabled"]` to `"true"`. After the account reconciles, provision an API token for `sync-healer`
in the `argocd` namespace Secret `sync-healer`, key `token`. Set the factory
overlay's `healerImage` to the published healer image pinned by digest. Check
`up{job="sync-healer"}` and `argocd_healer_last_poll_seconds` before planting a
stuck sync in the disposable default-project Application named `sync-healer-test` with a branch-tracking source and an apply-strategy sync (hook-capable operations escalate). Record its revision, the attempt
counter before and after restarting the worker, the recovered outcome, and its final sync and health status.

Before reverting the server image, clear `healerImage`, disable the account and verify its token is rejected. A firing stuck alert then pages
through ArgoCDHealFailed. The StatefulSet retains its budget PVC across
reinstalls. Revoke the account token and remove the separately provisioned
Secret when retiring the healer.

For automated Applications the server resolves the configured target. The
admission policy accepts a healer operation only if the resolved revisions
match the checked Application status and its resource version still matches
the snapshot used for manifest inspection. A concurrent edit or branch
advance can therefore consume an attempt without starting a sync.

The factory enrolls `default/grafana` and `default/sync-healer-test` by exact
name. Other stuck Applications escalate through ArgoCDHealFailed. Multi-source
recovery stops before render or termination on Argo CD v3.3.18.

The factory Argo CD server checks the authenticated local account before each
termination write, including a retry after an update conflict. For the healer
it requires the same Running sync to be at least an hour old. Operators retain
the normal Argo CD Terminate action during a recent rollout.
