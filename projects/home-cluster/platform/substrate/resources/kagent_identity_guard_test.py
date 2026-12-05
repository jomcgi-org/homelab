"""The deployed Pod policy must deny failed validations in the kagent namespace."""

from pathlib import Path

import pytest
import yaml


def _pod_validation(spec):
    expected = (
        "object.spec.?serviceAccountName.orValue('') != 'kagent-controller' && "
        "object.spec.?serviceAccount.orValue('') != 'kagent-controller'"
    )
    assert any(
        rule["expression"].strip() == expected for rule in spec["validations"]
    ), "missing protected service account validation"


@pytest.fixture
def pod_policy():
    docs = yaml.safe_load_all(
        (Path(__file__).parent / "kagent-identity-guard.yaml").read_text()
    )
    return next(
        doc["spec"]
        for doc in docs
        if doc["kind"] == "ValidatingAdmissionPolicy"
        and doc["metadata"]["name"] == "kagent-controller-pods"
    )


def test_protected_service_account_validation(pod_policy):
    _pod_validation(pod_policy)


def test_detects_permissive_validation(pod_policy):
    pod_policy["validations"] = [{"expression": "true"}]
    with pytest.raises(
        AssertionError, match="missing protected service account validation"
    ):
        _pod_validation(pod_policy)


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
