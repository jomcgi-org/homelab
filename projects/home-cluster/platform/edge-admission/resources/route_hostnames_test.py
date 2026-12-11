# invariant: PLAT-3
"""Check exact hostname restrictions in factory-edge-routes."""

from pathlib import Path

import pytest
import yaml


EDGE_HOSTNAMES = (
    "factory.jomcgi.dev",
    "factory-argocd.jomcgi.dev",
    "factory-auth.jomcgi.dev",
    "factory-trips.jomcgi.dev",
    "factory-plan.jomcgi.dev",
    "factory-grafana.jomcgi.dev",
    "factory-runbooks.jomcgi.dev",
    "factory-agents.jomcgi.dev",
    "factory-kube.jomcgi.dev",
    "scotland-mcp.jomcgi.dev",
    "t3.jomcgi.dev",
    "home.jomcgi.dev",
    "artifact.jomcgi.dev",
    "notes.jomcgi.dev",
    "github-hooks.jomcgi.dev",
    "friends.jomcgi.dev",
    "grimoire.jomcgi.dev",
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
        ("grimoire", "h == 'grimoire.jomcgi.dev'"),
        ("edge", "h in [" + ", ".join(repr(h) for h in EDGE_HOSTNAMES) + "]"),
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


def test_grimoire_corpus_hostname_owner(route_specs):
    host_check = "!object.spec.hostnames.exists(h, h == 'grimoire.jomcgi.dev')"
    validations = route_specs["ValidatingAdmissionPolicy"]["validations"]
    assert [
        " ".join(v["expression"].split())
        for v in validations
        if host_check in v["expression"]
    ] == [
        f"request.namespace == 'edge' || !has(object.spec.hostnames) || {host_check} || "
        "(request.namespace == 'grimoire' && request.kind.kind == 'HTTPRoute' && "
        "object.metadata.name == 'grimoire-corpus' && "
        "has(object.spec.rules) && size(object.spec.rules) > 0 && "
        "object.spec.rules.all(r, has(r.matches) && size(r.matches) > 0 && "
        "r.matches.all(m, has(m.path) && m.path.type == 'PathPrefix' && m.path.value == '/library')))"
    ]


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
