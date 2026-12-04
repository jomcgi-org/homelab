"""PLAT-6: the additive worker policies allow only the gateway and cluster DNS."""

from pathlib import Path

import pytest
import yaml

HERE = Path(__file__).parent
POOL = {"key": "ate.dev/worker-pool", "operator": "Exists"}
NS_LABEL = "factory.jomcgi.dev/substrate-workers"
NS_KEY = "k8s:io.kubernetes.pod.namespace"


def documents(path):
    return list(yaml.safe_load_all((HERE / path).read_text()))


def check_gateway(policy, expressions):
    spec = policy["spec"]
    assert "specs" not in policy
    assert spec["endpointSelector"] == {"matchExpressions": expressions}
    assert spec["egress"] == [
        {
            "toEndpoints": [
                {"matchLabels": {NS_KEY: "ate-system", "app": "atenet-egress"}}
            ],
            "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
        }
    ]


@pytest.mark.parametrize("path", ["microvm-spike.yaml", "../gvisor-fork/kvm-pool.yaml"])
def test_pool_egress(path):
    docs = documents(path)
    (namespace,) = [d["metadata"] for d in docs if d["kind"] == "Namespace"]
    (pool,) = [d for d in docs if d["kind"] == "WorkerPool"]
    assert namespace["labels"][NS_LABEL] == "true"
    assert pool["metadata"]["namespace"] == namespace["name"]
    (policy,) = [d for d in docs if d["kind"] == "CiliumNetworkPolicy"]
    assert policy["metadata"]["namespace"] == namespace["name"]
    check_gateway(policy, [POOL])


def cluster_policy():
    (policy,) = [
        d
        for d in documents("network-policy.yaml")
        if d["kind"] == "CiliumClusterwideNetworkPolicy"
    ]
    return policy


CLUSTER_SELECTOR = [
    POOL,
    {
        "key": "k8s:io.cilium.k8s.namespace.labels." + NS_LABEL,
        "operator": "In",
        "values": ["true"],
    },
]


def test_cluster_worker_egress():
    check_gateway(cluster_policy(), CLUSTER_SELECTOR)


def test_extra_destination_breaks_worker_boundary():
    policy = cluster_policy()
    policy["spec"]["egress"].append({"toEntities": ["world"]})
    with pytest.raises(AssertionError):
        check_gateway(policy, CLUSTER_SELECTOR)


def test_shared_dns_allowance():
    (policy,) = documents("../../network-policy/resources/baseline.yaml")
    spec = policy["spec"]
    assert policy["kind"] == "CiliumClusterwideNetworkPolicy"
    assert "specs" not in policy
    assert spec["endpointSelector"] == {}
    assert spec["enableDefaultDeny"]["egress"] is True
    assert spec["egress"] == [
        {
            "toEndpoints": [
                {"matchLabels": {NS_KEY: "kube-system", "k8s:k8s-app": "kube-dns"}}
            ],
            "toPorts": [
                {
                    "ports": [{"port": "53", "protocol": "ANY"}],
                    "rules": {"dns": [{"matchPattern": "*"}]},
                }
            ],
        }
    ]
