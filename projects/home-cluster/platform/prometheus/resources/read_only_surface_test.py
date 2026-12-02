"""Prometheus stays read-only, so the API server proxy rule may admit hosts.

network-policy.yaml admits the kube-apiserver entity to Prometheus on 9090.
Cilium cannot tell the API server from other node host processes, so they
can reach 9090 too. That is safe only while Prometheus has no write
endpoint, and while Alertmanager, which accepts writes, admits no such peer.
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
HOST_PEERS = {"kube-apiserver", "host", "remote-node", "cluster", "all", "world"}


def docs(name):
    return [d for d in yaml.safe_load_all((HERE / name).read_text()) if d]


def test_prometheus_has_no_write_endpoint():
    (statefulset,) = [
        d for d in docs("prometheus.yaml") if d["kind"] == "StatefulSet"
    ]
    (container,) = [
        c
        for c in statefulset["spec"]["template"]["spec"]["containers"]
        if c["name"] == "prometheus"
    ]
    for arg in container["args"]:
        assert not arg.startswith(WRITE_FLAGS), arg


def test_only_prometheus_admits_the_api_server_proxy():
    policies = {
        d["metadata"]["name"]: d
        for d in docs("network-policy.yaml")
        if d["metadata"].get("namespace") == "prometheus"
    }
    for name, policy in policies.items():
        entities = {
            entity
            for rule in policy["spec"].get("ingress", [])
            for entity in rule.get("fromEntities", [])
        }
        if name == "prometheus":
            (rule,) = [r for r in policy["spec"]["ingress"] if "fromEntities" in r]
            assert rule == {
                "fromEntities": ["kube-apiserver"],
                "toPorts": [{"ports": [{"port": "9090", "protocol": "TCP"}]}],
            }
        else:
            assert not entities & HOST_PEERS, name
