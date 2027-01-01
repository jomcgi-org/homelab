"""Prometheus stays read-only, so its 9090 rule may admit node hosts.

network-policy.yaml admits the kube-apiserver, host and remote-node entities
to Prometheus on 9090, so the API server's proxied reads arrive from any
node. Every node host process can therefore reach 9090 directly. That is
safe only while Prometheus has no write endpoint, its sample limits bound
one request's memory, and no other policy here admits a host-like peer: in
particular Alertmanager and the Pushgateway, which accept writes.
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
# Upper bounds for what one request may load, against about 600 MiB of
# headroom. 0 means no limit, so each value must be positive.
LIMITS = {
    "--query.max-samples": 20_000_000,
    "--storage.remote.read-sample-limit": 1_000_000,
    "--storage.remote.read-concurrent-limit": 1,
}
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
    words = container.get("command", []) + container["args"]
    for flag, bound in LIMITS.items():
        values = [a for a in words if a.startswith(flag + "=")]
        assert len(values) == 1, f"a host-reachable Prometheus needs one {flag}"
        assert 0 < int(values[0].split("=", 1)[1]) <= bound, values[0]


def test_only_the_prometheus_pod_admits_host_peers():
    policies = [d for d in kustomize_docs() if d["kind"] in POLICY_KINDS]
    admitted = []
    for policy in policies:
        for rule in policy["spec"].get("ingress", []):
            entities = set(rule.get("fromEntities", []))
            # reserved:host in an endpoint selector is the host entity.
            reserved = any(
                key.startswith("reserved:")
                for selector in rule.get("fromEndpoints", [])
                for key in [
                    *selector.get("matchLabels", {}),
                    *(e["key"] for e in selector.get("matchExpressions", [])),
                ]
            )
            if entities & HOST_PEERS or ADDRESS_PEERS & set(rule) or reserved:
                admitted.append((policy["metadata"]["name"], policy, rule))
    ((name, policy, rule),) = admitted
    assert name == "prometheus"
    assert policy["kind"] == "CiliumNetworkPolicy"
    assert policy["metadata"]["namespace"] == "prometheus"
    assert policy["spec"]["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": "prometheus"}
    }
    assert rule == PROXY_RULE


def test_pushgateway_admits_only_its_pushers_and_prometheus():
    # The Pushgateway accepts writes: the factory TLA+ check pushes to it
    # (HOME-1382). Its wipe and shutdown endpoints stay off.
    (deployment,) = [d for d in docs("pushgateway.yaml") if d["kind"] == "Deployment"]
    (container,) = deployment["spec"]["template"]["spec"]["containers"]
    for arg in container.get("command", []) + container.get("args", []):
        assert not arg.startswith(WRITE_FLAGS), arg
    (policy,) = [
        d
        for d in docs("network-policy.yaml")
        if d["metadata"]["name"] == "prometheus-pushgateway"
    ]
    assert policy["spec"]["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": "prometheus-pushgateway"}
    }
    assert "egress" not in policy["spec"]
    assert policy["spec"]["ingress"] == [
        {
            "fromEndpoints": [
                {"matchLabels": {"app.kubernetes.io/name": "prometheus"}},
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-tla",
                    }
                },
            ],
            "toPorts": [{"ports": [{"port": "9091", "protocol": "TCP"}]}],
        },
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "garage",
                        "app.kubernetes.io/name": "garage-init",
                    }
                }
            ],
            "toPorts": [
                {
                    "ports": [{"port": "9091", "protocol": "TCP"}],
                    "rules": {
                        "http": [
                            {"method": "PUT", "path": "^/metrics/job/garage-bootstrap$"}
                        ]
                    },
                }
            ],
        },
    ]


def test_factory_readers_are_only_the_apply_roles():
    policy = next(
        d for d in docs("network-policy.yaml") if d["metadata"]["name"] == "prometheus"
    )
    readers = [
        ep["matchLabels"]
        for rule in policy["spec"]["ingress"]
        for ep in rule.get("fromEndpoints", [])
        if ep["matchLabels"].get("k8s:io.kubernetes.pod.namespace") == "factory"
    ]
    assert readers == [
        {
            "k8s:io.kubernetes.pod.namespace": "factory",
            "app.kubernetes.io/name": "factory-v2-worker",
            "factory.jomcgi.dev/v2-role": role,
        }
        for role in ("author-apply", "review-apply")
    ]
