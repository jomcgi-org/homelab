"""The deployed Pod policy must deny failed validations in the kagent namespace."""

from pathlib import Path

import yaml


def test_pod_policy_has_enforcing_binding():
    directory = Path(__file__).parent
    guard = "kagent-identity-guard.yaml"
    resources = yaml.safe_load((directory / "kustomization.yaml").read_text())
    assert guard in resources["resources"]

    docs = list(yaml.safe_load_all((directory / guard).read_text()))
    name = "kagent-controller-pods"
    assert any(
        doc["kind"] == "ValidatingAdmissionPolicy" and doc["metadata"]["name"] == name
        for doc in docs
    )
    assert any(
        doc["kind"] == "ValidatingAdmissionPolicyBinding"
        and doc["spec"]["policyName"] == name
        and "Deny" in doc["spec"]["validationActions"]
        and not doc["spec"].get("matchResources")
        for doc in docs
    ), "Pod policy requires an unrestricted Deny binding"
