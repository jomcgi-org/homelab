"""Check what the tunnel publishes, and that Argo CD cannot remove it."""

from pathlib import Path

import yaml

HERE = Path(__file__).parent
KUSTOMIZATION = yaml.safe_load((HERE / "kustomization.yaml").read_text())
OBJECTS = [
    doc
    for name in KUSTOMIZATION["resources"]
    for doc in yaml.safe_load_all((HERE / name).read_text())
]
DOCS = {doc["kind"]: doc for doc in OBJECTS}
KEPT = {
    "CloudflareTunnel": ("cfgate-system", "factory"),
    "CloudflareDNS": ("cfgate-system", "factory"),
    "Gateway": ("cfgate-system", "cloudflare-tunnel"),
    "GatewayClass": (None, "cfgate"),
}


def test_argocd_applies_the_files_as_they_are():
    # A patch or a name prefix would change the objects after this test read
    # them, and a second object of a kind would escape the checks below.
    assert set(KUSTOMIZATION) == {"apiVersion", "kind", "resources"}
    kinds = sorted(doc["kind"] for doc in OBJECTS)
    assert kinds == sorted([*KEPT, "PodDisruptionBudget"])


def test_argocd_keeps_what_the_published_hostnames_need():
    for kind, name in KEPT.items():
        metadata = DOCS[kind]["metadata"]
        # Argo CD would apply a renamed object as a new one.
        assert (metadata.get("namespace"), metadata["name"]) == name
        options = metadata["annotations"]["argocd.argoproj.io/sync-options"]
        assert options == "Prune=false,Delete=false", kind


def test_cfgate_finds_the_routes_and_their_tunnel():
    # cfgate follows these names from a route to the tunnel. If one is wrong,
    # it finds no published hostname and deletes all its DNS records.
    gateway = DOCS["Gateway"]
    tunnel = gateway["metadata"]["annotations"]["cfgate.io/tunnel-ref"]
    assert tunnel == "cfgate-system/factory"
    assert gateway["spec"]["gatewayClassName"] == "cfgate"
    controller = DOCS["GatewayClass"]["spec"]["controllerName"]
    assert controller == "cfgate.io/cloudflare-tunnel-controller"
    assert DOCS["CloudflareDNS"]["spec"] == {
        "tunnelRef": {"name": "factory"},
        "zones": [{"name": "jomcgi.dev"}, {"name": "jomcgi.app"}],
        "policy": "sync",
        "source": {
            "gatewayRoutes": {
                "enabled": True,
                # Only an annotated route gets a record.
                "annotationFilter": "factory.jomcgi.dev/publish=true",
            }
        },
        # A tunnel answers only through Cloudflare's proxy.
        "defaults": {"proxied": True, "ttl": 1},
    }


def test_the_tunnel_stays_the_same_and_answers_404_without_a_route():
    spec = DOCS["CloudflareTunnel"]["spec"]
    assert spec["tunnel"] == {"name": "factory-home"}
    assert spec["fallbackTarget"] == "http_status:404"
    # One connector can stop with its node.
    assert spec["cloudflared"]["replicas"] >= 2


def test_only_the_edge_namespace_attaches_routes():
    (listener,) = DOCS["Gateway"]["spec"]["listeners"]
    assert listener["allowedRoutes"] == {
        "kinds": [{"group": "gateway.networking.k8s.io", "kind": "HTTPRoute"}],
        "namespaces": {
            "from": "Selector",
            "selector": {
                "matchLabels": {
                    "factory.jomcgi.dev/edge": "true",
                    "kubernetes.io/metadata.name": "edge",
                }
            },
        },
    }
