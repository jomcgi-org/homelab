# CloudNativePG operator

The `cloudnative-pg` Application applies [`resources/`](resources/kustomization.yaml)
from Git. Kustomize adds the network policy and requires two operator pods
on different nodes. The [render test](tests/operator_render_test.py) checks
the replica count, hostname anti-affinity and leader election flag.

After sync, check that both pods are Ready on different nodes.
Check that one pod holds the operator lease and renews it.

```sh
kubectl -n cnpg-system get pods -l app.kubernetes.io/name=cloudnative-pg,app.kubernetes.io/instance=cnpg -o wide
kubectl -n cnpg-system get leases --watch -o custom-columns=LEASE:.metadata.name,HOLDER:.spec.holderIdentity,RENEWED:.spec.renewTime
```

## Reproduce the upstream render

The upstream chart renders one replica before Kustomize applies the overlay.
Run this command from the repository root with Helm 3.16.4 to reproduce the chart render.

```sh
projects/home-cluster/platform/cloudnative-pg/render.sh > /tmp/cloudnative-pg-0.30.0.yaml
```

The script checks the 0.30.0 release archive, renders with release name `cnpg`, namespace `cnpg-system` and the ordered values files `deploy/values.yaml` and `values.yaml`, and checks the resulting digest before writing the manifests to standard output. The Kubernetes version follows `projects/home-cluster/nodes/install-node.sh`.

`tests/crd-objects.awk` writes the CRDs to `resources/upstream/crds.yaml`. `tests/operator-objects.awk` writes the other objects to `resources/upstream/operator.yaml`. The Bazel target `//projects/home-cluster/platform/cloudnative-pg/tests:render_test` compares both files byte for byte with the pinned archive.

## CRDs

A deleted CRD deletes every object of its kind, including each database `Cluster`. `resources/kustomization.yaml` annotates every CRD with `argocd.argoproj.io/sync-options: Prune=false,Delete=false`, so ArgoCD never prunes them and never deletes them with the Application. The Application uses server-side apply. Never add `Replace=true` or `Force=true`: both delete and recreate an object.

## Upgrade

1. Change the chart URL and both digests in `render.sh`, and the archive in `MODULE.bazel`.
2. Write the two files again from the new render.
3. Check the CRD diff for removed versions or fields that existing objects use.

Version 1.32 [removes the in-tree backups](https://cloudnative-pg.io/plugin-barman-cloud/docs/migration/)
(`barmanObjectStore`). `authentik-pg` and `grimoire` still use them, so move both
to the barman-cloud plugin first. `tests/backup_support_test.py` rejects the
upgrade while one of them still does.

## Preview automated pruning

Run `bazel test //projects:vendored_crds_test` from the repository root.
Record new object identities in the inventory and keep previous entries.
For an intentional removal, list the exact identity in the test allowlist.

From an authenticated Argo CD CLI, set `revision` to the full Git SHA
intended for deployment. Refresh the Application and preview the sync.

```sh
argocd app get cloudnative-pg --hard-refresh
argocd app sync cloudnative-pg --dry-run --prune --revision "$revision"
```

Record the SHA and every proposed deletion (kind, namespace and name), or
explicitly record an empty list after a successful dry run. Keep pruning off
if the preview fails or any proposed deletion is unexplained. Repeat the
preview if the revision or live resource inventory changes. Merge the GitOps
change enabling automated pruning only after both deletion inventories have been reviewed.
