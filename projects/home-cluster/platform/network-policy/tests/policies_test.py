# invariant: PLAT-16
"""API server egress in the factory platform manifests and Helm releases."""

import fnmatch
import os
from pathlib import Path
import subprocess

import pytest
import yaml

from consumer_dns_inventory import check_api_ports, check_static_policies

PROJECTS = (
    Path(os.environ["TEST_SRCDIR"]) / os.environ["TEST_WORKSPACE"] / "projects"
    if "TEST_SRCDIR" in os.environ
    else Path(__file__).resolve().parents[4]
)
PLATFORM = PROJECTS / "home-cluster/platform"

# Each file must hold an API server rule, so a file that moves fails the test.
API_POLICIES = {
    "factory/db/resources/network-policy.yaml",
    "factory/temporal-db/resources/network-policy.yaml",
    "grimoire/data/resources/policy.yaml",
    "hindsight-discord/resources/network-policy.yaml",
    "hindsight/resources/network-policy.yaml",
    "home-cluster/platform/authentik/resources/network-policy.yaml",
    "home-cluster/platform/cert-manager/resources/network-policy.yaml",
    "home-cluster/platform/cfgate/resources/network-policy.yaml",
    "home-cluster/platform/cloudnative-pg/resources/network-policy.yaml",
    "home-cluster/platform/garage/resources/network-policy.yaml",
    "home-cluster/platform/grafana/resources/network-policy.yaml",
    "home-cluster/platform/kargo/resources/network-policy.yaml",
    "home-cluster/platform/network-policy/resources/argocd.yaml",
    "home-cluster/platform/network-policy/resources/kube-system.yaml",
    "home-cluster/platform/network-policy/resources/onepassword.yaml",
    "home-cluster/platform/otel-collector/resources/network-policy.yaml",
    "home-cluster/platform/prometheus-adapter/resources/network-policy.yaml",
    "home-cluster/platform/prometheus/resources/network-policy.yaml",
    "home-cluster/platform/substrate/resources/network-policy.yaml",
}


def test_static_manifest_api_ports():
    # CI runs the same check on the full checkout, also on undeclared files.
    assert API_POLICIES <= check_static_policies(PROJECTS)


@pytest.mark.parametrize(
    "ports",
    [
        None,
        [],
        [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        [{"ports": [{"port": "6443", "protocol": "ANY"}]}],
        [
            {"ports": [{"port": "6443", "protocol": "TCP"}]},
            {"ports": [{"port": "443", "protocol": "TCP"}]},
        ],
    ],
)
@pytest.mark.parametrize("field", ["spec", "specs"])
def test_other_api_ports_are_refused(tmp_path, ports, field):
    rule = {"toEntities": ["world", "kube-apiserver"]}
    if ports is not None:
        rule["toPorts"] = ports
    spec = {"endpointSelector": {}, "egress": [{"toEntities": ["host"]}, rule]}
    policy = {
        "kind": "CiliumClusterwideNetworkPolicy",
        "metadata": {"name": "wide"},
        field: spec if field == "spec" else [spec],
    }
    path = tmp_path / "new-project/deploy/policy.yaml"
    path.parent.mkdir(parents=True)
    path.write_text(yaml.safe_dump_all([[], {"kind": "Service"}, policy]))
    with pytest.raises(ValueError, match="new-project/deploy/policy.yaml: wide"):
        check_static_policies(tmp_path)


@pytest.mark.parametrize(
    "release,chart",
    [
        ("edge", PLATFORM / "edge/chart"),
        ("external-secrets", PLATFORM / "external-secrets/chart"),
        ("factory", PROJECTS / "factory/chart"),
    ],
)
def test_rendered_api_ports(release, chart):
    args = []
    namespace = release
    if release == "factory":
        args = [
            "-f",
            str(chart.parent / "deploy/values.yaml"),
        ]
        namespace = "factory"
    rendered = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            release,
            str(chart),
            "-n",
            namespace,
            *args,
        ],
        text=True,
    )
    assert check_api_ports(rendered, release)


def test_argocd_dns_matches_only_declared_destinations():
    policies = PLATFORM / "network-policy/resources/argocd.yaml"
    for policy in yaml.safe_load_all(policies.read_text()):
        egress = policy["spec"].get("egress", [])
        declared = [fqdn for rule in egress for fqdn in rule.get("toFQDNs", [])]
        entries = [
            entry
            for rule in egress
            for port in rule.get("toPorts", [])
            for entry in port.get("rules", {}).get("dns", [])
        ]
        assert entries == declared
        for entry in entries:
            pattern = next(iter(entry.values()))
            assert not fnmatch.fnmatchcase("unrelated.example.org", pattern)


@pytest.mark.parametrize(
    ("policy_path", "policy_name"),
    [
        (PLATFORM / "network-policy/resources/argocd.yaml", "server-edge"),
        (PLATFORM / "grafana/resources/network-policy.yaml", "grafana"),
    ],
)
def test_oidc_clients_reach_edge_in_cluster(policy_path, policy_name):
    policy = next(
        doc
        for doc in yaml.safe_load_all(policy_path.read_text())
        if doc["metadata"]["name"] == policy_name
    )
    egress = policy["spec"]["egress"]
    assert not [fqdn for rule in egress for fqdn in rule.get("toFQDNs", [])]
    assert not [
        entry
        for rule in egress
        for port in rule.get("toPorts", [])
        for entry in port.get("rules", {}).get("dns", [])
    ]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "edge",
                    "gateway.envoyproxy.io/owning-gateway-name": "edge",
                    "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "10443", "protocol": "TCP"}]}],
    } in egress


def test_cloudflared_dns_covers_only_api_and_tunnel_discovery():
    policies = PLATFORM / "cfgate/resources/network-policy.yaml"
    cloudflared = next(
        doc
        for doc in yaml.safe_load_all(policies.read_text())
        if doc["metadata"]["name"] == "cloudflared"
    )
    names = {
        entry["matchName"]
        for rule in cloudflared["spec"]["egress"]
        for port in rule.get("toPorts", [])
        for entry in port.get("rules", {}).get("dns", [])
    }
    assert names == {
        "api.cloudflare.com",
        "_v2-origintunneld._tcp.argotunnel.com",
        "region1.v2.argotunnel.com",
        "region2.v2.argotunnel.com",
    }


def test_namespace_wide_argocd_policy_excludes_healer():
    policies = {
        doc["metadata"]["name"]: doc["spec"]
        for doc in yaml.safe_load_all(
            (PLATFORM / "network-policy/resources/argocd.yaml").read_text()
        )
    }
    excluded = {"key": "app", "operator": "NotIn", "values": ["sync-healer"]}
    for name, direction, peers in [
        ("argocd", "egress", "toEndpoints"),
        ("argocd-internal", "ingress", "fromEndpoints"),
    ]:
        policy = policies[name]
        assert excluded in policy["endpointSelector"]["matchExpressions"]
        assert policy[direction][0][peers] == [{"matchExpressions": [excluded]}]
