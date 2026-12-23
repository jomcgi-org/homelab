# Factory credentials

External Secrets Operator (ESO) runs in `external-secrets`. The Application
applies a vendored render of the upstream `2.15.0` chart from `resources/`,
including CRDs, the `GithubAccessToken` and `Webhook` generators, and the
Kubernetes provider. The Application follows 1Password at wave 1. Its local
chart installs `factory-credentials` at wave -2 and the admission guards and
Cilium policies at wave -1, before ESO's deployments.

## Vendored render

`render.sh` checks the release archive, renders it with `values.yaml` and
checks the render digest. `tests/crd-objects.awk` writes the CRDs to
`resources/upstream/crds.yaml`, and `tests/operator-objects.awk` writes the
other objects to `resources/upstream/operator.yaml`.
`//projects/home-cluster/platform/external-secrets/tests:render_test`
compares both files byte for byte with the pinned archive.

A deleted CRD deletes every object of its kind. `resources/kustomization.yaml`
annotates every CRD with `argocd.argoproj.io/sync-options:
Prune=false,Delete=false`, so ArgoCD never prunes them and never deletes them
with the Application. The Application uses server-side apply. Never add
`Replace=true` or `Force=true`: both delete and recreate an object. To
upgrade, change the archive in `render.sh` and `MODULE.bazel`, write both
files again, and check the CRD diff for removed versions or fields.

This chart installs no root Secrets, generators, ExternalSecrets, consumer
grants or workloads in `factory-credentials`. Each consumer's chart adds them
(see "Add the next consumers"). The factory broker continues minting GitHub
tokens as described in
[its architecture](../../../factory/ARCHITECTURE.md#credential-broker).

## Keep roots apart from consumers

The 1Password Operator supplies root secrets to `factory-credentials`.
Generators and the ExternalSecrets that invoke them must live beside those
roots: ESO resolves generator secret references in the ExternalSecret's
namespace and ignores an explicit namespace on the reference. See the
[GitHub generator documentation](https://external-secrets.io/latest/api/generator/github/)
and [Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-67#comment-425).

Each consumer later gets a namespaced `SecretStore` using ESO's
[Kubernetes provider](https://external-secrets.io/latest/provider/kubernetes/)
with `remoteNamespace: factory-credentials`. It authenticates as a dedicated
ServiceAccount in the consumer namespace. A RoleBinding in
`factory-credentials` gives that identity a Role with `verbs: [get]` and
`resourceNames` naming only that consumer's minted Secret. The consumer's
ExternalSecret copies that Secret into its own namespace by explicit
`data[].remoteRef.key`. Root secrets never appear in a consumer grant. Do not
use discovery (`dataFrom.find`), which needs broader list access.

When using `auth.serviceAccount`, add a Role in the consumer namespace giving
ESO `create` on `serviceaccounts/token`, limited by `resourceNames` to that
ServiceAccount, and bind it to `external-secrets/external-secrets`. Global
ServiceAccount token creation is disabled in this installation. Use the local
`kube-root-ca.crt` ConfigMap for the Kubernetes provider's CA, and retain the
ServiceAccount's access to `SelfSubjectRulesReview` for store validation.

The API server rejects Pods in `factory-credentials`, and GitHub and Webhook
generators outside it. A GitHub generator must name only the `homelab`
repository. It may ask only to read or write `contents` or
`vulnerability_alerts`, and it must not set `spec.url`. ESO sends the signed
App JWT to that address. For the same reason, no SecretStore may use the GitHub
provider. The generator's App and installation IDs must be numbers or come from
the keys `app-id` and `installation-id`, because ESO can write them to its log.

Roles there can grant secret access only by name and only with `get`; wildcard
API groups and resources also count as secret access. ClusterGenerator,
ClusterSecretStore, ClusterExternalSecret, PushSecret and ClusterPushSecret are
rejected everywhere, and their reconcilers are disabled.
Every guard fails closed and retains its policy and binding on Application
deletion. The namespace is also protected from pruning and deletion.

ESO and 1Password remain trusted cluster controllers. Kubernetes RBAC must
keep consumers from authoring minting resources or changing ClusterRoles and
RoleBindings; the Role admission rule does not replace that authorization.
The built-in view/edit/admin roles receive no aggregated ESO permissions.

Cilium allows ESO egress only to the API server (TCP 443/6443) and webhook
ingress only from the API server (TCP 10250). The cluster baseline supplies
DNS to CoreDNS. This chart gives no internet egress; each consumer's chart
adds the egress its generator needs, to the controller only.

## Add the next consumers

Slice 2 adds the R2 parent token through a OnePasswordItem, a Webhook generator
and its minting ExternalSecret, all in `factory-credentials`. It adds
`api.cloudflare.com:443` egress to the ESO controller and a consumer Role,
RoleBinding, ServiceAccount, SecretStore and copying ExternalSecret. Grant
only the consumer's minted temporary credential Secret.

Slice 3 follows the same pattern for GitHub App private keys and
GithubAccessToken generators, each with explicit repositories and permissions.
It adds `api.github.com:443` egress to the controller and switches each
consumer from the broker after its copied Secret refreshes successfully.
Its first consumer is the factory INTSEC sync's Dependabot access
([`dependabot-token.yaml`](../../../factory/chart/templates/dependabot-token.yaml),
HOME-1161). Slice 2 is not built yet.
A consumer that needs another repository or permission first adds it to the
`factory-credentials-github-scope` guard, with a fixture in `checks/`.
Set refresh intervals below credential expiry and preserve any target Secret
names, keys and labels required by the consumer. Those slices own the broker
cutover and removal of its old root-secret mounts.

The `AGENTS.md` Boundaries change requires Joe's **APPROVED** review of the
reviewed PR head under root `REVIEW.md` "Joe decides".

## Validate the change

From the repository root, after the sandbox toolchain bootstrap:

```bash
source "${XDG_CACHE_HOME:-$HOME/.cache}/homelab-sandbox-tools/env.sh"
ci lint
ci regen
ci ratchet
helm template external-secrets projects/home-cluster/platform/external-secrets/chart \
  --namespace external-secrets
HELM_BIN="$(command -v helm)" python3 -m pytest -q \
  projects/home-cluster/platform/external-secrets/chart/external_secrets_test.py
projects/home-cluster/platform/external-secrets/render.sh >/dev/null
```

The guard render test has a Bazel target at
`//projects/home-cluster/platform/external-secrets/chart:external_secrets_test`.
It also checks the Application sources and the CRD annotation.

`//projects/home-cluster/platform/external-secrets/admission:admission_test` runs the
rendered guards against a private Kubernetes 1.37 API server and etcd using
envtest. Bazel pins the control-plane binaries and the released ESO chart by
checksum. The test verifies the vendored render comes from that chart version
and installs its real CRD schemas, with the deployment's values. It never starts
ESO controllers or uses a kubeconfig or real credentials.

The test first verifies every fixture is schema-valid without the guards,
then installs all six policies and their bindings. It checks both CREATE and
UPDATE admission for every allowed and denied fixture, including widening
existing Roles and GitHub scopes. The generators and Roles that the factory
chart renders with its deployed values must also pass. Additional cases cover
empty and added repositories and permissions, GitHub URLs, App IDs, wildcard
Role rules, and forbidden verbs. A denial must name the expected policy and its
validation message; schema, RBAC and CEL evaluation errors cannot count as
success. Missing tools or an API server startup failure fail the test instead of
skipping it.

BUILD generation and these tests run in PR CI. With the repository's normal
Bazel test environment, the scoped admission command is:

```bash
bazel test //projects/home-cluster/platform/external-secrets/admission:admission_test \
  --test_output=errors
```

## Verify after rollout

Run against the factory cluster after merge and ArgoCD sync. The Application
must report `Synced Healthy`, all three deployments must roll out, and the
admission policies must have no `expressionWarnings`. Use an identity allowed
to create these resource kinds so RBAC does not mask an admission failure.

```bash
export KUBECONFIG="$HOME/.kube/factory.yaml"
kubectl -n argocd get application external-secrets \
  -o jsonpath='{.status.sync.status}{" "}{.status.health.status}{"\n"}'
kubectl -n external-secrets rollout status deployment/external-secrets --timeout=180s
kubectl -n external-secrets rollout status deployment/external-secrets-webhook --timeout=180s
kubectl -n external-secrets rollout status deployment/external-secrets-cert-controller --timeout=180s
kubectl get validatingadmissionpolicies \
  factory-credentials-no-pods factory-credentials-generators \
  factory-credentials-github-scope factory-credentials-no-github-store \
  factory-credentials-no-cluster-or-push factory-credentials-secret-readers \
  -o jsonpath='{range .items[*]}{.metadata.name}{": "}{.status.typeChecking.expressionWarnings}{"\n"}{end}'
kubectl apply --dry-run=server \
  -f projects/home-cluster/platform/external-secrets/checks/allowed.yaml
kubectl apply --dry-run=server \
  -f projects/home-cluster/platform/external-secrets/checks/denied.yaml
```

All seven resources in `checks/allowed.yaml` must succeed: two scoped GitHub
generators, a SecretStore with another provider, a named get-only Role, a
Webhook in `factory-credentials`, and a Pod and broader Role outside it. All
seventeen resources in `checks/denied.yaml` must be refused by the following
admission policies. A missing CRD, schema error, webhook timeout or RBAC denial
does not pass this check. The last command is expected to exit nonzero. The
fixture commands use dry-run; they create no resources and need no real App key.

| Manifest name | Expected policy (prefix `factory-credentials-`) |
| --- | --- |
| `home-70-denied-pod` | `no-pods` |
| `home-70-denied-no-repositories` | `github-scope` |
| `home-70-denied-no-permissions` | `github-scope` |
| `home-70-denied-other-repository` | `github-scope` |
| `home-70-denied-other-permission` | `github-scope` |
| `home-70-denied-github-url` | `github-scope` |
| `home-70-denied-key-as-id` | `github-scope` |
| `home-70-denied-github-store` | `no-github-store` |
| `home-70-denied-outside-namespace` | `generators` |
| `home-70-denied-webhook` | `generators` |
| `home-70-denied-cluster-generator` | `no-cluster-or-push` |
| `home-70-denied-list` | `secret-readers` |
| `home-70-denied-unnamed-read` | `secret-readers` |
| `home-70-denied-cluster-store` | `no-cluster-or-push` |
| `home-70-denied-cluster-external` | `no-cluster-or-push` |
| `home-70-denied-push` | `no-cluster-or-push` |
| `home-70-denied-cluster-push` | `no-cluster-or-push` |

The `checks/` fixtures sit outside both Application source paths. ArgoCD never
applies them. Paste the commands and manifest list above into the PR body for
the rollout owner.

## Preview automated pruning

Run `bazel test //projects:vendored_crds_test` from the repository root.
Record new object identities in the inventory and keep previous entries.
For an intentional removal, list the exact identity in the test allowlist.

From an authenticated Argo CD CLI, set `revision` to the full Git SHA
intended for deployment. Refresh the Application and preview the sync.

```sh
argocd app get external-secrets --hard-refresh
argocd app sync external-secrets --dry-run --prune \
  --source-positions 1 --revisions "$revision" \
  --source-positions 2 --revisions "$revision"
```

Record the SHA and every proposed deletion (kind, namespace and name), or
explicitly record an empty list after a successful dry run. Keep pruning off
if the preview fails or any proposed deletion is unexplained. Repeat the
preview if the revision or live resource inventory changes. Merge the GitOps
change enabling automated pruning only after both deletion inventories have been reviewed.
