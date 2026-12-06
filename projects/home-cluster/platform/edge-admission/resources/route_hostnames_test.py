"""Check the per-application hostname restrictions in factory-edge-routes.

PLAT-3 remains unproven. The edge namespace has no general hostname allowlist,
and the namespace attachment selector lives in the Gateway chart.
HOME-1864 tracks the fix for edge routes that omit hostnames.
"""

from pathlib import Path

import pytest
import yaml


@pytest.fixture
def route_specs():
    docs = yaml.safe_load_all(Path(__file__).with_name("policies.yaml").read_text())
    return {
        doc["kind"]: doc["spec"]
        for doc in docs
        if doc["metadata"]["name"] == "factory-edge-routes"
    }


def assert_enforced(specs):
    assert specs["ValidatingAdmissionPolicyBinding"] == {
        "policyName": "factory-edge-routes",
        "validationActions": ["Deny"],
    }
    policy = specs["ValidatingAdmissionPolicy"]
    assert policy["failurePolicy"] == "Fail"
    assert not policy.get("matchConditions")
    [rule] = policy["matchConstraints"]["resourceRules"]
    assert set(policy["matchConstraints"]) == {"resourceRules"}
    assert set(rule) == {"apiGroups", "apiVersions", "operations", "resources"}
    assert rule["apiGroups"] == ["gateway.networking.k8s.io"]
    assert rule["apiVersions"] == ["*"]
    assert set(rule["operations"]) == {"CREATE", "UPDATE"}
    assert "httproutes" in rule["resources"]


def test_route_enforcement(route_specs):
    assert_enforced(route_specs)


def test_warn_only_binding_fails_enforcement(route_specs):
    route_specs["ValidatingAdmissionPolicyBinding"]["validationActions"] = ["Warn"]
    with pytest.raises(AssertionError):
        assert_enforced(route_specs)


@pytest.mark.parametrize(
    ("namespace", "predicate"),
    [
        ("factory", "h == 'factory-plan.jomcgi.dev'"),
        (
            "grafana",
            "h in ['factory-grafana.jomcgi.dev', 'factory-runbooks.jomcgi.dev']",
        ),
        ("factory-landing", "h == 'factory.jomcgi.dev'"),
        ("argocd", "h == 'factory-argocd.jomcgi.dev'"),
        ("trips", None),
    ],
)
def test_application_hostnames(route_specs, namespace, predicate):
    restriction = (
        f"size(object.spec.hostnames) > 0 && object.spec.hostnames.all(h, {predicate})"
        if predicate
        else "object.spec.hostnames == ['factory-trips.jomcgi.dev']"
    )
    expected = (
        f"request.namespace != '{namespace}' || "
        f"(has(object.spec.hostnames) && {restriction})"
    )
    validations = route_specs["ValidatingAdmissionPolicy"]["validations"]
    assert expected in {" ".join(v["expression"].split()) for v in validations}
