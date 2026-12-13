import os
import shutil
from pathlib import Path

import pytest

from projects.factory.chart.render_helper import render

CHART = Path(__file__).parent
PLATFORM = Path("projects/home-cluster/platform")
NS = "k8s:io.kubernetes.pod.namespace"
NAME = "app.kubernetes.io/name"
INSTANCE = "app.kubernetes.io/instance"


def assert_ingress(rules, expected):
    actual = {}
    for rule in rules:
        assert set(rule) == {"fromEndpoints", "toPorts"}
        (ports,) = rule["toPorts"]
        (port,) = ports["ports"]
        assert port["protocol"] == "TCP"
        assert set(port) == {"port", "protocol"}
        peers = actual.setdefault(port["port"], set())
        assert rule["fromEndpoints"]
        for peer in rule["fromEndpoints"]:
            assert set(peer) == {"matchLabels"}
            peers.add(frozenset(peer["matchLabels"].items()))
    assert actual == {
        port: {frozenset(labels.items()) for labels in peers}
        for port, peers in expected.items()
    }


def broker_ingress_policies(documents):
    # Exclude a policy only when its scope or selector rules out the broker.
    labels = {
        NAME: "factory-broker",
        INSTANCE: "factory",
        NS.removeprefix("k8s:"): "factory",
    }
    for doc in documents:
        kind = doc["kind"]
        if kind not in {
            "CiliumClusterwideNetworkPolicy",
            "CiliumNetworkPolicy",
            "NetworkPolicy",
        }:
            continue
        if (
            kind != "CiliumClusterwideNetworkPolicy"
            and doc["metadata"].get("namespace", "kagent") != "factory"
        ):
            continue
        for spec in ([doc["spec"]] if "spec" in doc else []) + doc.get("specs", []):
            if not spec.get("ingress"):
                continue
            selector = spec.get("endpointSelector", spec.get("podSelector", {}))
            if any(
                labels.get(k.removeprefix("k8s:"), v) != v
                for k, v in selector.get("matchLabels", {}).items()
            ):
                continue
            if any(
                expr["operator"] == "In"
                and expr["key"].removeprefix("k8s:") in labels
                and labels[expr["key"].removeprefix("k8s:")] not in expr["values"]
                for expr in selector.get("matchExpressions", [])
            ):
                continue
            yield {**doc, "spec": spec}


@pytest.mark.parametrize("leaderboard", [True, False])
def test_broker_ingress(leaderboard):
    documents = render(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(CHART),
            "-n",
            "kagent",
            "-f",
            os.environ.get("DEPLOY_VALUES", str(CHART.parent / "deploy/values.yaml")),
            "--set",
            f"leaderboard.enabled={str(leaderboard).lower()}",
        ]
    )
    (policy,) = broker_ingress_policies(documents)
    assert policy["kind"] == "CiliumNetworkPolicy"
    assert policy["metadata"]["namespace"] == "factory"
    assert policy["spec"]["endpointSelector"] == {
        "matchLabels": {NAME: "factory-broker", INSTANCE: "factory"}
    }
    admin = [
        {NS: "factory", NAME: "factory-connector"},
        {
            NS: "edge",
            "gateway.envoyproxy.io/owning-gateway-name": "edge",
            "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
        },
        {NS: "factory", NAME: "factory-reviewer", INSTANCE: "factory"},
        {
            NS: "factory",
            NAME: "factory-v2-worker",
            "factory.jomcgi.dev/v2-role": "author-apply",
        },
        {
            NS: "factory",
            NAME: "factory-v2-worker",
            "factory.jomcgi.dev/v2-role": "review-apply",
        },
    ]
    if leaderboard:
        admin.append({NS: "factory", NAME: "factory-leaderboard"})
    expected = {"8081": admin, "8080": [{NS: "ate-system", "app": "atenet-egress"}]}
    rules = policy["spec"]["ingress"]
    assert_ingress(rules, expected)
    with pytest.raises(AssertionError):
        assert_ingress([*rules, {"fromEntities": ["all"]}], expected)


def platform_policies(path):
    documents = render(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", str(PLATFORM / path)]
    )
    return list(broker_ingress_policies(documents))


def assert_no_platform_broker_ingress(resources):
    grants = [policy["metadata"]["name"] for policy in platform_policies(resources)]
    assert not grants, f"Unexpected broker ingress from {grants}"


def test_platform_network_policy_broker_ingress():
    assert_no_platform_broker_ingress("network-policy/resources")


def append_broker_grant(path):
    with path.open("a") as manifest:
        manifest.write(
            """
---
apiVersion: cilium.io/v2
kind: CiliumClusterwideNetworkPolicy
metadata:
  name: unexpected-broker-grant
spec:
  endpointSelector:
    matchLabels:
      app.kubernetes.io/name: factory-broker
  ingress:
    - fromEntities: [all]
"""
        )


def test_rejects_broker_grant_in_baseline(tmp_path):
    resources = tmp_path / "resources"
    shutil.copytree(PLATFORM / "network-policy/resources", resources)
    append_broker_grant(resources / "baseline.yaml")
    with pytest.raises(
        AssertionError, match="Unexpected broker ingress.*unexpected-broker-grant"
    ):
        assert_no_platform_broker_ingress(resources)


def assert_prometheus_scrape_ingress(stack):
    policies = platform_policies(stack)
    assert len(policies) == 1, [policy["metadata"]["name"] for policy in policies]
    (policy,) = policies
    assert policy["kind"] == "CiliumClusterwideNetworkPolicy"
    assert policy["spec"]["endpointSelector"] == {
        "matchLabels": {NS: "factory", NAME: "factory-broker"}
    }
    assert_ingress(
        policy["spec"]["ingress"], {"8081": [{NS: "prometheus", NAME: "prometheus"}]}
    )


def test_prometheus_scrape_ingress():
    assert_prometheus_scrape_ingress("prometheus/stack")


def test_rejects_second_broker_grant_in_prometheus_stack(tmp_path):
    stack = tmp_path / "stack"
    resources = tmp_path / "resources"
    shutil.copytree(PLATFORM / "prometheus/stack", stack)
    shutil.copytree(PLATFORM / "prometheus/resources", resources)
    append_broker_grant(resources / "network-policy.yaml")
    with pytest.raises(AssertionError, match="unexpected-broker-grant"):
        assert_prometheus_scrape_ingress(stack)
