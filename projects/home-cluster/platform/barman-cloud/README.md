# Barman Cloud Plugin

The wave 3 Application installs the plugin in the operator's namespace, `cnpg-system`.
A fresh install needs CloudNativePG 1.30 or later, cert-manager with its webhook ready,
and Cilium. The release includes a self-signed Issuer and client and server Certificates.
Installing the plugin registers its Service with the operator. Backup configuration
belongs to each database Cluster. [Upstream installation guide](https://github.com/cloudnative-pg/plugin-barman-cloud/blob/v0.16.0/web/versioned_docs/version-0.16.0/installation.mdx)

CloudNativePG calls the plugin before each reconcile of a Cluster that uses it, and
a failover is part of a reconcile. A failover therefore waits until a plugin pod
answers. The overlay runs two replicas on different nodes, because
[each replica serves the operator](https://github.com/cloudnative-pg/plugin-barman-cloud/blob/v0.16.0/internal/cnpgi/operator/start.go).
They protect against the loss of a node. An upgrade still stops both for a short time,
because upstream keeps the `Recreate` strategy, so that two versions never run together.

The overlay removes the upstream cluster-wide Secret grant. The kubelet supplies
the plugin configuration and TLS mounts. Add any Secret permissions needed for
backups in the participating database namespace when integrating that Cluster.
The plugin can read Roles and RoleBindings cluster-wide. Grant any required
RBAC writes through a RoleBinding in each participating namespace at opt-in.

## Upgrade

1. Check the release's operator requirements and download its published
   `manifest.yaml` into `resources/upstream/barman-install.yaml`. Update the release URL
   and SHA-256 in the repository root's `barman_cloud_release` rule in `MODULE.bazel`.
2. Resolve both release image tags with `crane digest`. Update the Deployment image
   digest in `resources/kustomization.yaml` and base64-encode the full digest-qualified
   sidecar image reference without a trailing newline. Update the Secret patch target
   to the name referenced by the new Deployment.
3. Review upstream RBAC, certificates, Service selectors and ports against
   `resources/network-policy.yaml`. Run `kustomize build resources` and the
   `//projects/home-cluster/platform/barman-cloud:render_test` Bazel target.
4. After sync, verify both Certificates are Ready, `kubectl -n cnpg-system rollout
   status deployment/barman-cloud` succeeds and the operator reports the plugin
   in its discovery logs.

Revert an upgrade by restoring the previous release and overlay together. Before
removing the Application, verify that no Cluster depends on the plugin. Argo CD
retains the ObjectStore CRD and its instances during pruning and deletion.
Check for certificate Secrets left behind by cert-manager's owner-reference setting.
