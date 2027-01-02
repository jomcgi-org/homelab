# invariant: PLAT-3
"""Check exact hostname restrictions in factory-edge-routes."""

from pathlib import Path

import pytest
import yaml


EDGE_HOSTNAMES = (
    "factory.jomcgi.dev",
    "factory-argocd.jomcgi.dev",
    "factory-auth.jomcgi.dev",
    "factory-plan.jomcgi.dev",
    "factory-grafana.jomcgi.dev",
    "factory-runbooks.jomcgi.dev",
    "factory-kube.jomcgi.dev",
    "scotland-mcp.jomcgi.dev",
    "t3.jomcgi.dev",
    "home.jomcgi.dev",
    "ha.jomcgi.dev",
    "artifact.jomcgi.dev",
    "hindsight.jomcgi.dev",
    "gallery.jomcgi.dev",
    "github-hooks.jomcgi.dev",
    "grimoire.jomcgi.dev",
    "roam.jomcgi.dev",
    "mesh-auth.jomcgi.dev",
    "jomcgi.app",
    "*.jomcgi.app",
)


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
    conditions = [
        {"name": c["name"], "expression": " ".join(c["expression"].split())}
        for c in policy.get("matchConditions", [])
    ]
    assert conditions == [
        {
            "name": "allow-gc-finalizer-removal",
            "expression": (
                "!(request.operation == 'UPDATE' && "
                "has(oldObject.metadata.deletionTimestamp) && "
                "object.spec == oldObject.spec && "
                "request.userInfo.username == "
                "'system:serviceaccount:kube-system:generic-garbage-collector')"
            ),
        }
    ]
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
        ("grimoire", "h == 'grimoire.jomcgi.dev'"),
        ("edge", "h in [" + ", ".join(repr(h) for h in EDGE_HOSTNAMES) + "]"),
        ("factory", "h == 'factory-plan.jomcgi.dev'"),
        (
            "grafana",
            "h in ['factory-grafana.jomcgi.dev', 'factory-runbooks.jomcgi.dev']",
        ),
        ("factory-landing", "h == 'factory.jomcgi.dev'"),
        ("argocd", "h == 'factory-argocd.jomcgi.dev'"),
    ],
)
def test_application_hostnames(route_specs, namespace, predicate):
    restriction = (
        f"size(object.spec.hostnames) > 0 && object.spec.hostnames.all(h, {predicate})"
    )
    expected = (
        f"request.namespace != '{namespace}' || "
        f"(has(object.spec.hostnames) && {restriction})"
    )
    validations = route_specs["ValidatingAdmissionPolicy"]["validations"]
    assert expected in {" ".join(v["expression"].split()) for v in validations}


@pytest.mark.parametrize("namespace", ["session-mesh", "home-manager"])
def test_namespace_cannot_create_routes(route_specs, namespace):
    validations = route_specs["ValidatingAdmissionPolicy"]["validations"]
    assert f"request.namespace != '{namespace}'" in {
        v["expression"] for v in validations
    }


def test_t3_ate_admission_policies_enforced():
    docs = [
        d
        for d in yaml.safe_load_all(
            Path(__file__).with_name("policies.yaml").read_text()
        )
        if d is not None
    ]
    by_name: dict[str, dict[str, dict]] = {}
    for doc in docs:
        by_name.setdefault(doc["metadata"]["name"], {})[doc["kind"]] = doc["spec"]

    route_exprs = {
        " ".join(v["expression"].split())
        for v in by_name["factory-edge-routes"]["ValidatingAdmissionPolicy"][
            "validations"
        ]
    }
    assert "request.namespace != 't3-ate'" in route_exprs
    assert any("b.namespace != 't3-ate'" in e for e in route_exprs)

    for policy_name in ("factory-t3-ate-socket", "factory-t3-ate-bridge-owners"):
        specs = by_name[policy_name]
        assert specs["ValidatingAdmissionPolicy"]["failurePolicy"] == "Fail"
        assert specs["ValidatingAdmissionPolicyBinding"]["validationActions"] == [
            "Deny"
        ]
        assert specs["ValidatingAdmissionPolicyBinding"]["policyName"] == policy_name
