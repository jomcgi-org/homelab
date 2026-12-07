"""Check ingress to Connect, Argo CD Redis and repo-server."""

import os
from pathlib import Path

import pytest
import yaml


def platform_path():
    platform = Path(__file__).resolve().parents[2]
    if "TEST_SRCDIR" in os.environ:
        platform = (
            Path(os.environ["TEST_SRCDIR"])
            / os.environ["TEST_WORKSPACE"]
            / "projects/home-cluster/platform"
        )
    return platform


def policies(filename="onepassword.yaml"):
    path = platform_path() / "network-policy" / "resources" / filename
    return list(yaml.safe_load_all(path.read_text()))


def assert_connect_ingress(documents):
    # Account for additive grants, including rules in Cilium's plural specs form.
    grants = [
        (doc["kind"], doc["metadata"]["namespace"], spec["endpointSelector"], rule)
        for doc in documents
        for spec in [doc.get("spec", {}), *doc.get("specs", [])]
        for rule in spec.get("ingress", [])
    ]
    assert grants == [
        (
            "CiliumNetworkPolicy",
            "onepassword",
            {"matchLabels": {"app": "onepassword-connect"}},
            {
                "fromEndpoints": [
                    {"matchLabels": {"app.kubernetes.io/component": "operator"}}
                ],
                "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
            },
        )
    ]


def test_connect_ingress():
    assert_connect_ingress(policies())


def test_namespace_wide_peer_is_rejected():
    documents = policies()
    connect = next(doc for doc in documents if doc["metadata"]["name"] == "connect")
    connect["spec"]["ingress"][0]["fromEndpoints"] = [{}]
    with pytest.raises(AssertionError):
        assert_connect_ingress(documents)


def test_namespace_wide_argocd_grant_precludes_live_state():
    rows = yaml.safe_load((platform_path() / "INVARIANTS.yaml").read_text())
    row = next(row for row in rows["invariants"] if row["id"] == "PLAT-7")
    for doc in policies("argocd.yaml"):
        if doc["metadata"]["namespace"] != "argocd":
            continue
        for spec in [doc.get("spec", {}), *doc.get("specs", [])]:
            if spec.get("endpointSelector") != {}:
                continue
            for rule in spec.get("ingress", []):
                if {} in rule.get("fromEndpoints", []) and not rule.get("toPorts"):
                    assert row["state"] == "unproven", (
                        "Namespace-wide callers can reach Redis and repo-server"
                    )


@pytest.mark.parametrize(
    ("target", "port", "clients"),
    [
        ("redis", "6379", ["application-controller", "repo-server", "server"]),
        (
            "repo-server",
            "8081",
            [
                "application-controller",
                "applicationset-controller",
                "notifications-controller",
                "server",
            ],
        ),
    ],
)
def test_argocd_service_ingress(target, port, clients):
    label = "app.kubernetes.io/name"
    name = f"argocd-{target}"
    grants = []
    for doc in policies("argocd.yaml"):
        for spec in [doc.get("spec", {}), *doc.get("specs", [])]:
            for rule in spec.get("ingress", []):
                selector = spec["endpointSelector"]
                labels = selector.get("matchLabels", {})
                if label in labels and labels[label] != name:
                    continue
                if any(
                    expr["key"] == label
                    and expr["operator"] == "NotIn"
                    and name in expr["values"]
                    for expr in selector.get("matchExpressions", [])
                ):
                    continue
                assert doc["metadata"]["namespace"] == "argocd"
                assert selector == {"matchLabels": {label: name}}
                grants.append(rule)
    assert grants == [
        {
            "fromEndpoints": [
                {
                    "matchExpressions": [
                        {
                            "key": label,
                            "operator": "In",
                            "values": [f"argocd-{client}" for client in clients],
                        }
                    ]
                }
            ],
            "toPorts": [{"ports": [{"port": port, "protocol": "TCP"}]}],
        }
    ]
