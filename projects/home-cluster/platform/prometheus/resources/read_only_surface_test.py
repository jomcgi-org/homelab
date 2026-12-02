"""Prometheus stays read-only, so its 9090 rule may admit node hosts.

network-policy.yaml admits the kube-apiserver, host and remote-node entities
to Prometheus on 9090, so the API server's proxied reads arrive from any
node. Every node host process can therefore reach 9090 directly. That is
safe only while Prometheus has no write endpoint, its sample limit bounds
one query's memory, and no other policy here admits a host-like peer: in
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
# About 320 MB of samples for one query, against about 600 MiB of headroom.
MAX_SAMPLES = 20_000_000
POLICY_KINDS = {"CiliumNetworkPolicy", "CiliumClusterwideNetworkPolicy"}
PROXY_RULE = {
    "fromEntities": ["kube-apiserver", "host", "remote-node"],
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
    limits = [a for a in container["args"] if a.startswith("--query.max-samples=")]
    assert limits, "a host-reachable Prometheus needs a sample limit"
    (limit,) = limits
    assert 0 < int(limit.split("=", 1)[1]) <= MAX_SAMPLES, limit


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
