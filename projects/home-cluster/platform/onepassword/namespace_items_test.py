from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).parent


def load_resources():
    assert (
        "admission.yaml"
        in yaml.safe_load((ROOT / "kustomization.yaml").read_text())["resources"]
    )
    return {
        doc["kind"]: doc
        for doc in yaml.safe_load_all((ROOT / "admission.yaml").read_text())
    }


def check_admission_scope(resources):
    config = resources["ConfigMap"]
    policy = resources["ValidatingAdmissionPolicy"]
    binding = resources["ValidatingAdmissionPolicyBinding"]["spec"]
    spec = policy["spec"]
    assert binding["policyName"] == policy["metadata"]["name"]
    assert binding["paramRef"] == {
        "name": config["metadata"]["name"],
        "namespace": config["metadata"]["namespace"],
        "parameterNotFoundAction": "Deny",
    }
    assert set(binding["validationActions"]) & {"Warn", "Audit", "Deny"}
    assert "matchResources" not in binding
    assert spec["paramKind"] == {"apiVersion": "v1", "kind": "ConfigMap"}
    assert spec["failurePolicy"] == "Fail"
    assert not spec.get("matchConditions")
    assert spec["matchConstraints"] == {
        "resourceRules": [
            {
                "apiGroups": ["onepassword.com"],
                "apiVersions": ["v1"],
                "operations": ["CREATE", "UPDATE"],
                "resources": ["onepassworditems"],
            }
        ]
    }


def test_namespace_admission_scope():
    check_admission_scope(load_resources())


def test_update_coverage_is_required():
    resources = load_resources()
    spec = resources["ValidatingAdmissionPolicy"]["spec"]
    spec["matchConstraints"]["resourceRules"][0]["operations"].remove("UPDATE")
    with pytest.raises(AssertionError):
        check_admission_scope(resources)
