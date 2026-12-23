# invariant: PLAT-17
import os
import shutil
import subprocess
from pathlib import Path

import yaml

# Each policy, with the namespaces that its binding leaves out.
POLICIES = {
    "application-pod-host-access": ["kube-system"],
    "pod-image-digest": [],
}


def test_rendered_policies_report_on_every_pod(tmp_path):
    resources = tmp_path / "resources"
    shutil.copytree(Path(__file__).parent / "resources", resources)
    output = subprocess.check_output(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", resources], text=True
    )
    docs = list(yaml.safe_load_all(output))
    policies, bindings = (
        {doc["metadata"]["name"]: doc["spec"] for doc in docs if doc["kind"] == kind}
        for kind in ("ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding")
    )
    assert len(docs) == 2 * len(POLICIES)
    assert set(policies) == set(bindings) == set(POLICIES)
    for name, excluded in POLICIES.items():
        policy, binding = policies[name], bindings[name]
        assert policy["failurePolicy"] == "Ignore"
        assert policy["matchConstraints"] == {
            "resourceRules": [
                {
                    "apiGroups": [""],
                    "apiVersions": ["v1"],
                    "operations": ["CREATE", "UPDATE"],
                    "resources": ["pods", "pods/ephemeralcontainers"],
                }
            ]
        }
        assert "matchConditions" not in policy
        assert binding["policyName"] == name
        assert set(binding["validationActions"]) == {"Audit", "Warn"}
        assert binding.get("matchResources") == (
            {
                "namespaceSelector": {
                    "matchExpressions": [
                        {
                            "key": "kubernetes.io/metadata.name",
                            "operator": "NotIn",
                            "values": excluded,
                        }
                    ]
                }
            }
            if excluded
            else None
        )
