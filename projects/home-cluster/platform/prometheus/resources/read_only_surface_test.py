"""Prometheus stays read-only, so the API server proxy rule may admit hosts.

network-policy.yaml admits the kube-apiserver entity to Prometheus on 9090.
Cilium cannot tell the API server from other node host processes, so they
can reach 9090 too. That is safe only while Prometheus has no write
endpoint, and while no other policy here admits a host-like peer: in
particular Alertmanager, which accepts writes.
"""

from pathlib import Path

import yaml

HERE = Path(__file__).parent
WRITE_FLAGS = (
    "--web.enable-admin-api",
    "--web.enable-lifecycle",
    "--web.enable-remote-write-receiver",
    "--web.enable-otlp-receiver",
    "--enable-feature",
)
# Entities that include node host processes or wider address ranges.
HOST_PEERS = {
    "kube-apiserver",
    "host",
    "remote-node",
    "ingress",
    "cluster",
    "all",
    "world",
    "world-ipv4",
    "world-ipv6",
}
# Peers that select by address or node, not by pod identity.
ADDRESS_PEERS = {"fromCIDR", "fromCIDRSet", "fromNodes"}
POLICY_KINDS = {"CiliumNetworkPolicy", "CiliumClusterwideNetworkPolicy"}
PROXY_RULE = {
    "fromEntities": ["kube-apiserver"],
    "toPorts": [{"ports": [{"port": "9090", "protocol": "TCP"}]}],
}


def docs(name):
    return [d for d in yaml.safe_load_all((HERE / name).read_text()) if d]


def kustomize_docs():
    names = yaml.safe_load((HERE / "kustomization.yaml").read_text())["resources"]
    return [d for name in names for d in docs(name)]


def test_prometheus_has_no_write_endpoint():
    (statefulset,) = [d for d in docs("prometheus.yaml") if d["kind"] == "StatefulSet"]
    pod = statefulset["spec"]["template"]["spec"]
    # No sidecar or init container shares the pod and its 9090 rule.
    assert [c["name"] for c in pod["containers"]] == ["prometheus"]
    assert "initContainers" not in pod
    (container,) = pod["containers"]
    for arg in container.get("command", []) + container["args"]:
        assert not arg.startswith(WRITE_FLAGS), arg


def test_only_the_prometheus_pod_admits_host_peers():
    policies = [d for d in kustomize_docs() if d["kind"] in POLICY_KINDS]
    admitted = []
    for policy in policies:
        for rule in policy["spec"].get("ingress", []):
            entities = set(rule.get("fromEntities", []))
            if entities & HOST_PEERS or ADDRESS_PEERS & set(rule):
                admitted.append((policy["metadata"]["name"], policy, rule))
    ((name, policy, rule),) = admitted
    assert name == "prometheus"
    assert policy["kind"] == "CiliumNetworkPolicy"
    assert policy["metadata"]["namespace"] == "prometheus"
    assert policy["spec"]["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": "prometheus"}
    }
    assert rule == PROXY_RULE
