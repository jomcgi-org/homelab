Run the DNS preflight locally from the repository root with PyYAML installed.
Supply the baseline and rendered workload policies together, for example

```bash
set -o pipefail
( cat projects/home-cluster/platform/network-policy/resources/baseline.yaml &&
  helm template factory projects/factory/chart -n kagent -f projects/factory/deploy/values.yaml
) | python3 projects/home-cluster/platform/network-policy/dns_preflight.py --namespace kagent
```

Each stdout row lists the declaring namespace, policy, external name and coverage.
Exit 1 indicates missing or wildcard-only coverage. Keep the output local.
The comparison checks DNS name rules covering the factory CoreDNS peer on port 53 for identical endpoint selectors
or matching subsets of workload labels. It does not simulate runtime reachability.

### Factory-library consumers

Run the following from the repository root to check each consumer using its
Argo CD release name, destination namespace and Helm overrides. The fixture
digest stands in for the digest supplied during packaging.

```python
from pathlib import Path
import subprocess
import sys

import yaml

platform = Path("projects/home-cluster/platform/network-policy")
baseline = (platform / "resources/baseline.yaml").read_text()
failed = False
for chart in sorted(Path("projects").glob("*/chart/Chart.yaml")):
    dependencies = yaml.safe_load(chart.read_text()).get("dependencies", [])
    if not any(dep["name"] == "factory-library" for dep in dependencies):
        continue
    for app in sorted((chart.parent.parent / "deploy").glob("application*.yaml")):
        spec = yaml.safe_load(app.read_text())["spec"]
        helm = spec["source"]["helm"]
        namespace = spec["destination"]["namespace"]
        rendered = subprocess.check_output(
            ["helm", "template", helm["releaseName"], str(chart.parent), "-n", namespace,
             "-f", "-", "--set-string", "image.digest=sha256:" + "0" * 64],
            input=yaml.safe_dump(helm.get("valuesObject", {})), text=True,
        )
        print(namespace, flush=True)
        for doc in yaml.safe_load_all(rendered):
            if not doc or doc.get("kind") not in {"CiliumNetworkPolicy", "CiliumClusterwideNetworkPolicy"}:
                continue
            for line in yaml.safe_dump(doc).splitlines():
                if "matchPattern:" in line:
                    print(doc["metadata"]["name"], line.strip(), flush=True)
        result = subprocess.run(
            [sys.executable, str(platform / "dns_preflight.py"), "--namespace", namespace],
            input=baseline + "\n---\n" + rendered, text=True,
        )
        failed |= result.returncode != 0
sys.exit(int(failed))
```

### Cluster-wide cutover

The baseline selects every Cilium endpoint. After Argo CD syncs the workload
policy revisions, inventory pods and policy selectors across all namespaces,
including workloads installed outside the factory-library charts:

```bash
kubectl get pods --all-namespaces --show-labels
kubectl get ciliumnetworkpolicies --all-namespaces -o yaml
kubectl get ciliumclusterwidenetworkpolicies -o yaml
```

Include scaled-down deployments and scheduled jobs when identifying workload
selectors. For each workload, match the pod template labels and namespace to
the deployed rules. Exercise the DNS names the applications actually use, including short
service names expanded by their resolver search paths. A successful lookup
with the wildcard active also needs a matching workload policy rule. After
syncing the narrowed baseline, repeat those lookups and check a resolvable,
undeclared name from each workload for a DNS policy denial.
