from pathlib import Path

import pytest
import yaml


RESOURCES = Path(__file__).parent / "resources"


def check_egress(policy):
    assert policy["apiVersion"] == "cilium.io/v2"
    assert policy["kind"] == "CiliumClusterwideNetworkPolicy"
    assert "specs" not in policy
    spec = policy["spec"]
    assert spec["endpointSelector"] == {}
    assert spec["enableDefaultDeny"]["egress"] is True
    for rule in spec["egress"]:
        assert set(rule) <= {"toEndpoints", "toPorts"}
        assert rule.get("toPorts")
        for port_rule in rule["toPorts"]:
            assert port_rule.get("ports")
            for port in port_rule["ports"]:
                assert port["port"] == "53"
                assert port.get("endPort", 0) in (0, 53)
        assert rule.get("toEndpoints") == [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "kube-system",
                    "k8s:k8s-app": "kube-dns",
                }
            }
        ]
    assert spec["egress"]


def test_baseline_egress():
    resources = yaml.safe_load((RESOURCES / "kustomization.yaml").read_text())
    assert "baseline.yaml" in resources["resources"]
    check_egress(yaml.safe_load((RESOURCES / "baseline.yaml").read_text()))


@pytest.mark.parametrize("field", ["toEndpoints", "toPorts"])
def test_egress_without_restriction_is_rejected(field):
    policy = yaml.safe_load((RESOURCES / "baseline.yaml").read_text())
    del policy["spec"]["egress"][0][field]
    with pytest.raises(AssertionError):
        check_egress(policy)


class MissingIngressRule(AssertionError):
    pass


def check_ingress(spec):
    assert spec["enableDefaultDeny"]["ingress"] is True
    if not (spec.get("ingress") or spec.get("ingressDeny")):
        raise MissingIngressRule("Cilium has no ingress entry for this policy")
    for rule in spec.get("ingress", []):
        assert set(rule) <= {"fromEndpoints", "toPorts"}
        assert rule.get("fromEndpoints")
        for peer in rule["fromEndpoints"]:
            assert peer.get("matchLabels")


@pytest.mark.xfail(
    strict=True,
    raises=MissingIngressRule,
    reason="The baseline lacks an ingress entry in Cilium default enforcement mode",
)
def test_baseline_bidirectional_isolation():
    policy = yaml.safe_load((RESOURCES / "baseline.yaml").read_text())
    check_egress(policy)
    check_ingress(policy["spec"])


def test_ingress_without_peer_is_rejected():
    spec = {"enableDefaultDeny": {"ingress": True}, "ingress": [{}]}
    with pytest.raises(AssertionError):
        check_ingress(spec)


def test_baseline_selecting_only_some_pods_is_rejected():
    policy = yaml.safe_load((RESOURCES / "baseline.yaml").read_text())
    policy["spec"]["endpointSelector"] = {"matchLabels": {"app": "example"}}
    with pytest.raises(AssertionError):
        check_egress(policy)
