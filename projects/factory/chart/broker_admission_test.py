"""Check the rendered broker admission policies for FACT-7 and FACT-8."""

import ast
import os
import re
from pathlib import Path

import pytest

from projects.factory.chart.render_helper import render


def test_review_binding_documents_admission_test():
    helpers = Path(__file__).parent / "templates/_helpers.tpl"
    before, definition, _ = helpers.read_text().partition(
        '{{- define "factory.reviewBrokerBindings"'
    )
    assert definition
    comment = before.rstrip().removesuffix("*/}}").rsplit("{{/*", 1)[-1]
    assert "broker-admission.yaml" in comment
    assert "//projects/factory/chart:broker_admission_test" in comment


def _policy(name, *values):
    chart = Path(__file__).resolve().parent
    docs = render(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(chart),
            "-n",
            "kagent",
            *values,
            "--set",
            "broker.operatorServiceAccount=factory-operator",
            "-s",
            "templates/broker-admission.yaml",
        ]
    )
    return {doc["kind"]: doc for doc in docs if doc["metadata"]["name"] == name}


def _check_secret(docs, namespaces=("sample-review",)):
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
            request.namespace in {list(namespaces)!r}) &&
          object.metadata.name == 'github-git' &&
          has(object.type) && object.type == 'Opaque')
    """
    assert validation["expression"].split() == expected.split()
    assert docs["ValidatingAdmissionPolicyBinding"]["spec"] == {
        "policyName": policy["metadata"]["name"],
        "validationActions": ["Deny"],
    }


def _check_operator(docs):
    policy = docs["ValidatingAdmissionPolicy"]
    spec = policy["spec"]
    assert spec["failurePolicy"] == "Fail"
    assert not spec.get("matchConditions")
    assert spec["matchConstraints"] == {
        "resourceRules": [
            {
                "apiGroups": [""],
                "apiVersions": ["v1"],
                "operations": ["CREATE", "UPDATE"],
                "resources": ["pods"],
            }
        ],
        "namespaceSelector": {
            "matchLabels": {"kubernetes.io/metadata.name": "factory"}
        },
    }
    (validation,) = spec["validations"]

    assert (
        validation["expression"].split()
        == (
            "!has(object.spec.serviceAccountName) || "
            "object.spec.serviceAccountName != 'factory-operator'"
        ).split()
    )
    assert docs["ValidatingAdmissionPolicyBinding"]["spec"] == {
        "policyName": policy["metadata"]["name"],
        "validationActions": ["Deny"],
    }


@pytest.mark.parametrize(
    ("name", "check"),
    [
        ("factory-broker-secrets", _check_secret),
        ("factory-broker-operator-pods", _check_operator),
    ],
)
def test_broker_admission(name, check):
    docs = _policy(
        name,
        "--set",
        "broker.enabled=true,reviewer.enabled=true,broker.config.codex.reasoningEffort=high",
        "--set-string",
        "agents.codex.resources.cpu=1,agents.codex.resources.memory=1Gi,"
        "agents.reviewer.resources.cpu=1,agents.reviewer.resources.memory=1Gi,"
        "kagent.config.server.auth.serviceAccount.authority=test",
        "--set-json",
        'kagent.rbac.namespaces=["kagent","sample","sample-review"]',
        "--set-json",
        'repositories=[{"name":"sample","namespace":"sample","repo":"sample",'
        '"owner":"example","baseBranch":"main","agent":"codex"}]',
    )
    check(docs)
    (validation,) = docs["ValidatingAdmissionPolicy"]["spec"]["validations"]
    validation["expression"] += " || true"
    with pytest.raises(AssertionError):
        check(docs)


def test_deployed_broker_admission():
    values = Path(__file__).resolve().parent.parent / "deploy/values.yaml"
    deploy = os.environ.get("DEPLOY_VALUES", str(values))
    docs = _policy("factory-broker-secrets", "-f", deploy)
    (validation,) = docs["ValidatingAdmissionPolicy"]["spec"]["validations"]
    (namespaces,) = re.findall(
        r"request\.namespace in (\[[^\]]*\])", validation["expression"]
    )
    enrolled = ast.literal_eval(namespaces)
    assert set(enrolled) == {
        "factory-r-homelab-review",
        "factory-r-homelab-planner",
        "factory-memory-audit",
    }
    _check_secret(docs, enrolled)
    _check_operator(_policy("factory-broker-operator-pods", "-f", deploy))
