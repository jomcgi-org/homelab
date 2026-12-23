# ArgoCD OutOfSync / Stuck Deploy Runbook

A decision tree for diagnosing ArgoCD apps that are OutOfSync, stuck mid-sync, or Degraded when nothing looks wrong. These are the failure modes that have actually shown up in this cluster, in the order to check them.

For an app the [healer](#healer) covers, the healer acts first when ArgoCDAppStuck fires, and holds back that alert for at most one hour. When ArgoCDHealFailed fires, or ArgoCDAppStuck pages, start at Step 0.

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

## Kept object that left the chart

**Symptom:** an app is `OutOfSync` but `Healthy`, and self-heal syncs it every five minutes with success. In `status.resources`, one object has `requiresPruning: true` and `status: OutOfSync`.

**Cause:** the object has `Prune=false`, and the chart does not render it any more. Argo CD may not prune it, so the app never becomes `Synced`. Each commit on main then also starts a full sync, which runs the hook Jobs. `software-factory` did this from 2026-12-15 to 2026-12-23 for the Namespace of the v1 planner.

**Fix:** use two chart versions, because Argo CD reads both options from the live object.

1. Render the object again. To keep it in the cluster, add `argocd.argoproj.io/compare-options: IgnoreExtraneous`. To delete it, leave out the `Prune=false` option.
2. After that sync, remove the object from the chart.

Do not delete a Namespace by hand while the chart renders objects into it. A missing namespace fails each sync.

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

Factory Applications retry failed automated syncs indefinitely with backoff (`retry.limit: -1`). With `retry.refresh: true`, each retry reads the latest commit. So an Application that follows `HEAD` picks up a fix merged to main.

An Application that pins a chart version does not. The operation keeps the source and the sync options that it started with ([argo-cd#28794](https://github.com/argoproj/argo-cd/issues/28794)), so each retry applies the broken version again. A fix in the inline Helm values has the same limit. On 2026-12-04, `jomcgi-site-dev` retried 0.202.16 for 12 hours, although main had newer versions. Ask an authorized Argo CD operator to terminate the operation. Auto-sync then starts with the new version.

After the fix lands on main, open the last sync result. If the old revision is still Running, check which resource it is waiting for. For example, inspect the PreSync hook Job, its Pod events and logs to confirm the hook has stopped making progress. If the operation is wedged, ask an authorized Argo CD operator to terminate it. Wait until no operation is active, then recheck the app. Select Sync for the fixed revision only if the app still needs it.

If the cause was fixed outside Git while retries are running, an authorized Argo CD operator can select **Terminate**, then **Sync**. The factory grants admin access to the `factory-operators` and `authentik Admins` groups. [Factory RBAC](../../projects/home-cluster/platform/argocd/chart/values-factory.yaml)

### Start a sync by hand

If an operation is active, terminate it first, because Argo CD refuses a second one.

Open the Application in the UI and select **Sync**, or run `argocd app sync <app>`. If the Argo CD API server is down, use [break-glass access](../../projects/home-cluster/README.md#break-glass): run `argocd app sync <app> --core` in a context whose namespace is `argocd`. Each of these copies the sync options of the Application into the operation.

Never patch a raw `{"operation":{"sync":{}}}` onto an Application. Argo CD reads the sync options [only from the operation](https://github.com/argoproj/argo-cd/blob/v3.6.7/controller/sync.go#L310-L412), so this sync runs without `ServerSideApply=true` and `RespectIgnoreDifferences=true`:

- A large CRD fails with `metadata.annotations: Too long`.
- Each value that `ignoreDifferences` protects goes back to the value in Git. On `edge`, the placeholder in Git replaces the sign-in client secret, and sign-in fails.

The admission policy [`argocd-sync-options`](../../projects/home-cluster/platform/argocd/chart/templates/sync-options-admission.yaml) refuses a sync that loses one of these two options. Do not work around it: start the sync as above.

One option in the request also replaces the whole list. Do not use the CLI flags `--server-side`, `--replace` or `--apply-out-of-sync-only`. In the **Sync Apps** panel for several Applications, do not tick a sync option.

## Fleet-wide freeze via the root app

`factory-root` syncs `projects/home-cluster/root`, whose Application `factory` syncs `projects/home-cluster`. If either is wedged, nothing downstream deploys, including merged chart bumps that look fine in git.

Known wedge modes:

- **Stuck PreSync hook Job**: a hook Job blocks the operation indefinitely.
- **Dangling kustomize reference**: a file was deleted but is still listed in a `kustomization.yaml`. This puts the root into `ComparisonError` with `sync=Unknown`.
- **Kept Job with a changed template**: since Argo CD 3.6, an Application with `ServerSideApply=true` dry-runs each object that is already in the cluster. A Job's pod template is immutable, so a new image or a new script hash fails the dry run with `field is immutable`. The Application goes to `ComparisonError` with `sync=Unknown`, and auto-sync skips it. `Replace=true,Force=true` on the Job does not help, because Argo CD compares before it syncs. `ignoreDifferences` does not stop the dry run. `software-factory` stopped this way on 2026-11-25 on `discord-import-1`, and `factory-db` on 2026-12-23 on `factory-db-init`.
  - **Recover:** an authorized operator deletes the old Job. Argo CD then creates the new one.
  - **Prevent:** make the Job a hook (`argocd.argoproj.io/hook: Sync` with `argocd.argoproj.io/hook-delete-policy: BeforeHookCreation`), because Argo CD does not compare hooks. Or give each run a new Job name, or stop rendering a finished Job. The Application annotation `argocd.argoproj.io/compare-options: ServerSideDiff=false` stops the dry run of all its objects, as in [garage](../../projects/home-cluster/platform/garage/application.yaml).
  - **Convert a live Job to a hook:** give the hook a new name. With the old name, the first sync deletes the old Job and does not run the hook. Argo CD takes the deletion for the result of the hook. It still ends as Succeeded, as on `hindsight` on 2026-12-23. A second full sync runs the hook. So check the Job, not only the sync status.
  - **Limit each Job:** set `activeDeadlineSeconds`. A Job whose pod cannot pull its image never fails. The sync then waits without end for a hook Job, and for each Job when it has a second wave or phase. It ignores new commits.
  - **Run a hook again:** start a full sync. A deleted hook does not make the Application OutOfSync, and a sync of selected resources runs no hooks.
  - **CI:** [`source_ratchet.py`](../../bazel/tools/ci/source_ratchet.py) refuses a new `Force=true` on a kept object and a new Job without a deadline. It does not see a kept Job without `Force=true`.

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

## Healer

The healer (`projects/home-cluster/platform/argocd/healer/`) clears a stale
render after a Git fix, with no person. It uses the stock
Argo CD API as the local account `sync-healer`, which holds only
`applications, get` and `applications, sync` on the enrolled apps
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1594#comment-24083),
[terminate and sync](https://factory-plan.jomcgi.dev/factory/issue/HOME-1595#comment-29387)).
It has no Kubernetes write grant. It never deletes, prunes, removes
finalizers or patches resources.

```mermaid
flowchart LR
  F[ArgoCDAppStuck firing] --> E{Enrolled app?}
  E -- no --> P[ArgoCDAppStuck pages]
  E -- yes --> B{Attempts left for this revision?}
  E -- "yes, after 1 h" --> P
  B -- no --> G[ArgoCDHealFailed pages]
  B -- "yes: attempt 1" --> R[Hard refresh]
  B -- "yes: attempts 2-3" --> H{App idle?}
  H -- no --> C{Eligible Running sync?}
  C -- yes --> D[Recheck, terminate, wait for idle] --> T
  C -- no --> X[Attempt fails]
  H -- yes --> T[Sync without prune]
```

- **Enrollment:** the account can read only the apps in
  `policy.healer.csv` (`argocd/chart/values-factory.yaml`). The admission
  policy `argocd-sync-healer` admits a healer operation only on those apps.
  To enroll an app, add both lines and the name in the policy.
- **Budget:** three attempts per app per revision, with backoff of 5 and
  10 minutes. The budget is on the StatefulSet's volume, so a restart
  keeps it. A new revision gets a new budget. While the sync status is Unknown,
  the revision is the text of the target, such as `HEAD`. So all these incidents
  of an app share one budget.
- **Termination scope:** in stock Argo CD, `sync` also lets the account
  terminate any active operation on `grafana` or `sync-healer-test`. The
  worker checks age, revision and hooks. The token itself has that broader
  termination capability on those two Applications. See the
  [scope decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1595#comment-29387).
  Before termination the worker refreshes the Application, so that Argo CD
  resolves the target again, and then reads it one more time. It must find the
  same Running operation in the default project, with no unfinished hook. The
  operation must be unable to reach the target: its running attempt applies
  another revision, or its next retry does. A retry reaches the target only with
  `retry.refresh`, and only if the operation started with the same
  `targetRevision`. The two revisions must also render different manifests,
  because most commits do not change the app. With sync status Unknown, Argo CD
  did not resolve the target, so the worker terminates nothing. The stock endpoint
  accepts no resource-version precondition. After termination the worker waits for
  the operation to clear and preflights the replacement sync.
- **Not terminated:** an operation with another path or other inline Helm values
  than the Application, or with a chart version that does not render. The healer
  gives up on it, and both alerts page.
- **Waiting:** after the first attempt, such an operation uses no attempt while it
  is less than one hour old or runs a hook.
- **Hooks:** the worker syncs with the `apply` strategy, which runs no hooks. It
  refuses an app whose manifests contain one, so do not enroll such an app.
- **Paging:** while the healer polls and has attempts left for an app,
  `ArgoCDHealerCovering` fires for it with no message, and Alertmanager holds
  back that app's `ArgoCDAppStuck`. This ends after one hour, because each
  commit on main gives the app new attempts. When the healer gives up,
  both `ArgoCDHealFailed` and `ArgoCDAppStuck` page. When the healer is down or
  stale for 5 minutes, `ArgoCDAppStuck` pages as before.
- **After a page:** the app has no cover until `ArgoCDAppStuck` was absent for
  two hours. An earlier cover would also hold back the resolved message, and
  Alertmanager would then send nothing for the next incident until
  `repeat_interval` (12 h) ends.
- **Metrics:** `argocd_healer_attempts_total`,
  `argocd_healer_outcomes_total{outcome}` (accepted, failed, recovered),
  `argocd_healer_gave_up`, `argocd_healer_covering` and
  `argocd_healer_last_poll_seconds`, scraped as job `sync-healer`. A termination
  counts as failed when automated sync starts the new sync before the healer.

### Activation and rollback

The healer runs from its own chart, `argocd/healer/chart`. Release CI
publishes it with the healer image digest and writes the chart version back
to `targetRevision` in `argocd/healer/deploy/application.yaml`. No values
file pins the image. The Application `argocd-healer` is not deployed until
activation. The delivery owner performs these steps:

1. Check that release CI published `argocd-healer`: `targetRevision` in
   `healer/deploy/application.yaml` is above `0.1.0`.
2. Verify the `argocd-sync-healer` admission policy and its Deny binding are installed. Set `argo-cd.configs.cm["accounts.sync-healer.enabled"]` to `"true"` in
   `values-factory.yaml` and let Argo CD sync.
3. Create an API token for `sync-healer` and store it in the `argocd`
   namespace Secret `sync-healer`, key `token`.
4. Add `healer/deploy/application.yaml` to `argocd/kustomization.yaml` in a
   PR.
5. Check `up{job="sync-healer"}` and `argocd_healer_last_poll_seconds`.
6. Prove the recovery with the disposable single-source Application
   `sync-healer-test` in namespace `argocd`, project `default`:
   - Give it no automated sync policy. With one, Argo CD can start the new sync
     before the healer, and the recovered counter stays the same.
   - Let it follow a branch that holds the fix and does not move. On main, each
     commit is a new revision with a new budget.
   - Start a sync of an older commit that stays Running without a hook. For
     example, its first sync wave holds a Deployment whose Pod never becomes ready,
     with `progressDeadlineSeconds: 14400`, and its second wave holds a ConfigMap.
   - When the sync is one hour old and `ArgoCDAppStuck` fires, wait 25 minutes.
     Verify the healer's sync in the operation history, the clearance of the alert,
     and an increase in the app's recovered outcome counter.

To roll back, remove `healer/deploy/application.yaml` from the
kustomization and disable the account. Argo CD keeps the Application, so
[delete `argocd-healer`](../../projects/home-cluster/README.md#removing-a-child-application)
too. `ArgoCDAppStuck` then pages for every stuck app. Revoke the token and delete
the Secret when the healer retires. The budget PVC stays until you delete it.
