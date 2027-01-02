# invariant: PLAT-16
"""API server egress in the factory platform manifests and Helm releases."""

import fnmatch
import os
from pathlib import Path
import subprocess

import pytest
import yaml

from consumer_dns_inventory import (
    check_api_ports,
    check_outside_names,
    check_static_policies,
)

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
    "home-manager/data/resources/policy.yaml",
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
    ("rule", "app", "port", "covered"),
    [
        ({"matchName": "api.example.org"}, "client", {}, True),
        ({"matchPattern": "**.org"}, "client", {"protocol": "UDP"}, True),
        ({"matchName": "www.example.org"}, "client", {}, False),
        ({"matchPattern": "*"}, "client", {}, False),
        ({"matchName": "api.example.org"}, "other", {}, False),
        ({"matchName": "api.example.org"}, "client", {"protocol": "TCP"}, False),
    ],
)
def test_outside_name_needs_its_own_dns_rule(tmp_path, rule, app, port, covered):
    def spec(app, egress):
        return {"endpointSelector": {"matchLabels": {"app": app}}, "egress": [egress]}

    dns = [{"ports": [{"port": "53"} | port], "rules": {"dns": [rule]}}]
    policy = {
        "kind": "CiliumNetworkPolicy",
        "metadata": {"name": "client", "namespace": "new"},
        "specs": [
            spec("client", {"toFQDNs": [{"matchName": "api.example.org"}]}),
            spec(app, {"toPorts": dns}),
        ],
    }
    (tmp_path / "policy.yaml").write_text(yaml.safe_dump(policy))
    if covered:
        check_static_policies(tmp_path)
    else:
        with pytest.raises(ValueError, match="policy.yaml.*client.*api.example.org"):
            check_static_policies(tmp_path)


COREDNS = {"k8s:io.kubernetes.pod.namespace": "kube-system", "k8s:k8s-app": "kube-dns"}


@pytest.mark.parametrize(
    "peer",
    [
        {"toEndpoints": [{"matchLabels": COREDNS}]},
        {"toEntities": ["all"]},
        {"toEntities": ["cluster"]},
    ],
)
@pytest.mark.parametrize(
    ("protocol", "rules"),
    [
        ("ANY", {}),
        ("TCP", {}),
        ("UDP", {"rules": {"dns": []}}),
        ("ANY", {"rules": {"dns": [{"matchName": "a.org"}, {"matchPattern": "*"}]}}),
    ],
)
def test_rule_for_every_name_is_refused(tmp_path, peer, protocol, rules):
    port = {"ports": [{"port": "53", "protocol": protocol}]} | rules
    policy = {
        "kind": "CiliumNetworkPolicy",
        "metadata": {"name": "client", "namespace": "new"},
        "spec": {"endpointSelector": {}, "egress": [peer | {"toPorts": [port]}]},
    }
    (tmp_path / "policy.yaml").write_text(yaml.safe_dump(policy))
    with pytest.raises(ValueError, match=r"policy.yaml.*client', '\*'"):
        check_static_policies(tmp_path)


@pytest.mark.parametrize(
    ("release", "chart", "namespace"),
    [
        ("bosun", PROJECTS / "bosun/chart", "factory-discord"),
        (
            "capacity-forecast",
            PROJECTS / "capacity-forecast/chart",
            "capacity-forecast",
        ),
        ("edge", PLATFORM / "edge/chart", "edge"),
        ("external-secrets", PLATFORM / "external-secrets/chart", "external-secrets"),
        ("factory", PROJECTS / "factory/chart", "factory"),
    ],
)
def test_rendered_policies(release, chart, namespace):
    command = [os.environ.get("HELM_BIN", "helm"), "template", release, str(chart)]
    command += ["-n", namespace]
    if release in ("bosun", "factory"):
        command += ["-f", str(chart.parent / "deploy/values.yaml")]
    if release == "capacity-forecast":
        command += ["--set", "image.digest=test"]
    rendered = subprocess.check_output(command, text=True)
    # Only the forecast does not call the API server.
    assert check_api_ports(rendered, release) or release == "capacity-forecast"
    check_outside_names(rendered, release)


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
