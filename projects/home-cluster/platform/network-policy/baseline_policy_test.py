"""Check the baseline and each grant in the central policies, as Argo CD builds them."""

import os
from pathlib import Path
import subprocess

import pytest
import yaml


RESOURCES = Path(__file__).parent / "resources"

KEEP = {"argocd.argoproj.io/sync-options": "Prune=false,Delete=false"}

# One row for each grant. A policy change must also change its row here. Argo CD
# never removes a policy that is `kept`.
GRANTS = """\
argocd/argocd (kept), app NotIn sync-healer
  from nothing
  to app NotIn sync-healer on every port
  to kube-apiserver on 6443/TCP
argocd/argocd-internal, app NotIn sync-healer & app.kubernetes.io/name NotIn argocd-redis,argocd-repo-server
  from app NotIn sync-healer on every port
argocd/redis-clients (kept), app.kubernetes.io/name=argocd-redis
  from app.kubernetes.io/name In argocd-application-controller,argocd-repo-server,argocd-server on 6379/TCP
argocd/repo-server-clients (kept), app.kubernetes.io/name=argocd-repo-server
  from app.kubernetes.io/name In argocd-application-controller,argocd-applicationset-controller,argocd-notifications-controller,argocd-server on 8081/TCP
argocd/repo-server-sources (kept), app.kubernetes.io/name=argocd-repo-server
  to k8s:io.kubernetes.pod.namespace=kube-system & k8s:k8s-app=kube-dns on 53/ANY github.com *.githubusercontent.com helm.cilium.io prometheus-community.github.io ghcr.io
  to github.com | *.githubusercontent.com | helm.cilium.io | prometheus-community.github.io | ghcr.io on 443/TCP
argocd/server-edge, app.kubernetes.io/name=argocd-server
  from gateway.envoyproxy.io/owning-gateway-name=edge & gateway.envoyproxy.io/owning-gateway-namespace=edge & k8s:io.kubernetes.pod.namespace=edge on 8080/TCP
  to gateway.envoyproxy.io/owning-gateway-name=edge & gateway.envoyproxy.io/owning-gateway-namespace=edge & k8s:io.kubernetes.pod.namespace=edge on 10443/TCP
kube-system/coredns (kept), k8s-app=kube-dns
  from cluster on 53/ANY
  to world on 53/ANY
  to kube-apiserver on 6443/TCP
kube-system/hubble-generate-certs, k8s-app=hubble-generate-certs
  to kube-apiserver on 6443/TCP
kube-system/hubble-relay, k8s-app=hubble-relay
  to host | remote-node on 4244/TCP
kube-system/k3s-helm-install, helmcharts.helm.cattle.io/chart Exists
  to kube-apiserver on 6443/TCP
kube-system/local-path-provisioner, app=local-path-provisioner
  to kube-apiserver on 6443/TCP
kube-system/metrics-server, k8s-app=metrics-server
  from kube-apiserver | host | remote-node on 10250/TCP
  to kube-apiserver on 6443/TCP
  to host | remote-node on 10250/TCP
onepassword/connect, app=onepassword-connect
  from app.kubernetes.io/component=operator on 8080/TCP
  to k8s:io.kubernetes.pod.namespace=kube-system & k8s:k8s-app=kube-dns on 53/ANY *.1password.com 1password.com
  to *.1password.com | 1password.com on 443/TCP
onepassword/operator, app.kubernetes.io/component=operator
  to kube-apiserver on 6443/TCP
  to app=onepassword-connect on 8080/TCP
"""


def build():
    built = subprocess.check_output(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", str(RESOURCES)],
        text=True,
    )
    return list(yaml.safe_load_all(built))


def test_application_applies_the_whole_build():
    listed = yaml.safe_load((RESOURCES / "kustomization.yaml").read_text())["resources"]
    files = {path.name for path in RESOURCES.iterdir()}
    assert files == {"kustomization.yaml", *listed}
    application = yaml.safe_load((RESOURCES.parent / "application.yaml").read_text())
    spec = application["spec"]
    assert set(spec) == {"project", "source", "destination", "syncPolicy"}
    assert spec["source"] == {
        "repoURL": "https://github.com/jomcgi-org/homelab.git",
        "targetRevision": "HEAD",
        "path": "projects/home-cluster/platform/network-policy/resources",
    }
    assert spec["syncPolicy"]["automated"] == {"prune": True, "selfHeal": True}


def test_baseline():
    (baseline,) = [doc for doc in build() if doc["kind"] != "CiliumNetworkPolicy"]
    baseline["spec"].pop("description", None)
    # Python takes 1 for True, but the API server refuses it.
    assert baseline["spec"]["enableDefaultDeny"]["ingress"] is True
    assert baseline["spec"]["enableDefaultDeny"]["egress"] is True
    assert baseline == {
        "apiVersion": "cilium.io/v2",
        "kind": "CiliumClusterwideNetworkPolicy",
        "metadata": {"name": "default-deny", "annotations": KEEP},
        "spec": {
            "endpointSelector": {},
            "enableDefaultDeny": {"ingress": True, "egress": True},
            # Any entity other than none would override each ingress grant.
            "ingressDeny": [{"fromEntities": ["none"]}],
            "egress": [
                {
                    "toEndpoints": [
                        {
                            "matchLabels": {
                                "k8s:io.kubernetes.pod.namespace": "kube-system",
                                "k8s:k8s-app": "kube-dns",
                            }
                        }
                    ],
                    "toPorts": [
                        {
                            "ports": [{"port": "53", "protocol": "ANY"}],
                            "rules": {"dns": [{"matchPattern": "*"}]},
                        }
                    ],
                }
            ],
        },
    }


def labels(selector):
    terms = [f"{key}={value}" for key, value in selector.pop("matchLabels", {}).items()]
    for expression in selector.pop("matchExpressions", []):
        values = ",".join(expression.pop("values", []))
        terms.append(" ".join([*expression.values(), values]).rstrip())
    assert not selector
    return " & ".join(terms) or "all pods"


def names(entries):
    return [name for entry in entries for name in entry.values()]


def ports(rule):
    for entry in rule.pop("toPorts", []):
        assert entry["ports"]
        for port in entry.pop("ports"):
            yield port.pop("port") + "/" + port.pop("protocol")
            assert not port
        rules = entry.pop("rules", {})
        yield from names(rules.pop("dns", []))
        assert not rules and not entry


def rows(policy):
    """Yield one row for the workload and one for each grant. Refuse unknown fields."""
    assert set(policy) == {"apiVersion", "kind", "metadata", "spec"}
    assert policy["apiVersion"] == "cilium.io/v2"
    meta, spec = policy["metadata"], policy["spec"]
    kept = ""
    if "annotations" in meta:
        # Another annotation can make Argo CD skip a policy and still report Synced.
        assert meta.pop("annotations") == KEEP
        kept = " (kept)"
    assert set(meta) == {"name", "namespace"}
    workload = labels(spec.pop("endpointSelector"))
    yield f"{meta['namespace']}/{meta['name']}{kept}, {workload}"
    for direction, word in [("ingress", "from"), ("egress", "to")]:
        if spec.get(direction) == []:
            yield f"  {word} nothing"
        for rule in spec.pop(direction, []):
            allowed = " ".join(ports(rule)) or "every port"
            ((field, peers),) = rule.items()
            assert field.startswith(word)
            if field in {"fromEndpoints", "toEndpoints"}:
                peers = [labels(peer) for peer in peers]
            elif field == "toFQDNs":
                peers = names(peers)
            else:
                assert field in {"fromEntities", "toEntities"}
            yield f"  {word} {' | '.join(peers)} on {allowed}"
    assert not spec


def test_grants():
    policies = {
        (doc["metadata"]["namespace"], doc["metadata"]["name"]): doc
        for doc in build()
        if doc["kind"] == "CiliumNetworkPolicy"
    }
    built = [row for _, policy in sorted(policies.items()) for row in rows(policy)]
    assert built == GRANTS.splitlines()


def test_unknown_field_is_refused():
    policy = next(doc for doc in build() if doc["kind"] == "CiliumNetworkPolicy")
    policy["spec"]["egressDeny"] = []
    with pytest.raises(AssertionError):
        list(rows(policy))
