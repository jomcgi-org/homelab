Run the DNS preflight locally from the repository root with Helm and PyYAML installed.
Supply the baseline and rendered workload policies together, for example

```bash
set -o pipefail
( cat projects/home-cluster/platform/network-policy/resources/baseline.yaml &&
  helm template factory projects/factory/chart -n factory -f projects/factory/deploy/values.yaml
) | python3 projects/home-cluster/platform/network-policy/dns_preflight.py --namespace factory
```

Each stdout row lists the declaring namespace, policy, external name and coverage.
Exit 1 indicates missing or wildcard-only coverage. Keep the output local.
The comparison checks DNS name rules covering the factory CoreDNS peer on port 53 for identical endpoint selectors
or matching subsets of workload labels. It does not simulate runtime reachability.

### On a Cilium agent

`tests/kind/run.sh` applies `resources/` to a kind node that runs the Cilium
version of the factory, with its values except for the flags in the script. It
checks what a pod can look up and reach with no policy of its own, and with one.
GitHub runs it for each pull request that changes the test, `resources/` or
`platform/cilium/`.

### Factory-library consumers

Run the following from the repository root to check each chart that uses the
factory library. The check uses the Argo CD release name, destination namespace
and Helm overrides of the consumer. The fixture digest stands in for the digest
supplied during packaging. The check does not see a policy behind a value that
is off, such as `enabled` in the corpus chart.

Install Helm, pytest and PyYAML, then run:

```bash
pytest -q projects/home-cluster/platform/network-policy/consumer_dns_test.py
```

A workload DNS or FQDN pattern fails the test even when an exact allowance
also exists. Keep the baseline wildcard in place during preparation.

### Policies outside the factory library

CI does the same comparison for each plain manifest under `projects/`
(`consumer_dns_inventory.py`) and for the charts that
`tests/policies_test.py` renders. It refuses two things:

- An outside name without a DNS rule in the same file for the same pods.
- A rule for every name, which is `*` or port 53 to CoreDNS without names.
  `ANY_NAME` in the script lists the files that may hold one.

The `backup-mirror`, `roam-broker`, `scotland-connector` and `t3-ate` charts pin
their rules in their own tests. The `kargo`, `personal-mcp` and Argo CD healer
charts open no outside name. CI does not see two cases:

- A `world` rule has no names to compare. Give its pods a DNS rule by hand.
- A Kubernetes `NetworkPolicy` cannot hold names, so port 53 in one allows every
  name. Use a Cilium policy instead.

### Cluster-wide cutover

The baseline selects every Cilium endpoint. After Argo CD syncs the workload
policy revisions, inventory pods and policy selectors across all namespaces,
including workloads installed outside the factory-library charts:

```bash
kubectl get pods --all-namespaces --show-labels
kubectl get ciliumendpoints --all-namespaces -o wide
kubectl get deployments,statefulsets,daemonsets,jobs,cronjobs --all-namespaces -o yaml
kubectl get ciliumnetworkpolicies --all-namespaces -o yaml
kubectl get ciliumclusterwidenetworkpolicies -o yaml
```

Include scaled-down deployments and scheduled jobs when identifying workload
selectors. For each workload, match the pod template labels and namespace to
the deployed rules. Exercise the DNS names the applications actually use, including short
service names expanded by their resolver search paths. A successful lookup
with the wildcard active also needs a matching workload policy rule. Once every required lookup has explicit coverage, narrow the DNS rule
in `resources/baseline.yaml` and sync it. Then repeat those lookups and check a resolvable,
undeclared name from each workload for a DNS policy denial.

Record the synced application revisions, workload and namespace, resolver
search list, query, matching policy rule and observed result for each probe.
For the undeclared name, confirm it resolves from an allowed control and
correlate the workload's failed query with a Cilium DNS policy denial.

If required lookups fail after cutover, revert the baseline change, sync it
and repeat the probes. This restores the wildcard and preserves workload allowances.
