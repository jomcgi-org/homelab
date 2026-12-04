"""Check the complete rendered Secret write restriction for FACT-7."""

import os
from pathlib import Path

import pytest

from projects.factory.chart.render_helper import render


def _policy():
    chart = Path(__file__).resolve().parent
    docs = render(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(chart),
            "-n",
            "kagent",
            "-f",
            os.environ.get("DEPLOY_VALUES", str(chart.parent / "deploy/values.yaml")),
            "-s",
            "templates/broker-admission.yaml",
        ]
    )
    return {doc["kind"]: doc for doc in docs}


def _check(docs):
    policy = docs["ValidatingAdmissionPolicy"]
    spec = policy["spec"]
    assert spec["failurePolicy"] == "Fail"
    assert spec["matchConstraints"] == {
        "resourceRules": [
            {
                "apiGroups": [""],
                "apiVersions": ["v1"],
                "operations": ["CREATE", "UPDATE"],
                "resources": ["secrets"],
            }
        ]
    }
    broker = "'system:serviceaccount:factory:factory-broker'"
    review = "'system:serviceaccount:factory-review-broker:factory-review-broker'"
    assert spec["matchConditions"] == [
        {
            "name": "broker",
            "expression": f"request.userInfo.username in [{broker}, {review}]",
        }
    ]
    (validation,) = spec["validations"]
    expected = f"""
        (request.userInfo.username == {broker} && request.namespace == 'factory' &&
          object.metadata.name == 'factory-broker-grant-codex-primary') ||
        (request.namespace != 'factory' &&
          (request.userInfo.username == {broker} ||
            request.namespace in ['factory-r-homelab-review', 'factory-r-homelab-planner']) &&
          object.metadata.name == 'github-git' &&
          has(object.type) && object.type == 'Opaque')
    """
    assert validation["expression"].split() == expected.split()
    assert docs["ValidatingAdmissionPolicyBinding"]["spec"] == {
        "policyName": policy["metadata"]["name"],
        "validationActions": ["Deny"],
    }


def test_broker_secret_writes():
    _check(_policy())


def test_unconditional_allow_fails_proof():
    docs = _policy()
    (validation,) = docs["ValidatingAdmissionPolicy"]["spec"]["validations"]
    validation["expression"] += " || true"
    with pytest.raises(AssertionError):
        _check(docs)
