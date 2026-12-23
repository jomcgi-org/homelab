"""Guard the staged homelab Application and its activation manifests."""

from pathlib import Path

import yaml

DEPLOY = Path(__file__).parent
NAMESPACE = "session-mesh"
POD_NAMESPACE = "k8s:io.kubernetes.pod.namespace"


def test_only_the_staged_application_syncs():
    assert yaml.safe_load((DEPLOY / "kustomization.yaml").read_text()) == {
        "apiVersion": "kustomize.config.k8s.io/v1beta1",
        "kind": "Kustomization",
        "resources": ["application.yaml"],
    }
    source = (DEPLOY / "application.yaml").read_text()
    assert (".svc." + "cluster.local") not in source
    assert "@sha256:" not in source
    app = yaml.safe_load(source)
    assert app["kind"] == "Application"
    spec = app["spec"]
    assert spec["destination"]["namespace"] == NAMESPACE
    assert "sources" not in spec
    assert spec["source"]["chart"] == "session-mesh"
    helm = spec["source"]["helm"]
    # Exclude alternate values and parameters that can override the staged flags.
    assert set(helm) == {"releaseName", "valuesObject"}
    values = helm["valuesObject"]
    assert set(values) == {
        "replicaCount",
        "podDisruptionBudget",
        "cluster",
        "wedges",
        "policy",
    }
    assert type(values["replicaCount"]) is int and values["replicaCount"] == 0
    assert values["podDisruptionBudget"]["enabled"] is False
    assert values["wedges"]["ingress"]["enabled"] is False
    assert values["cluster"]["distributionTls"]["enabled"] is False
    assert values["cluster"]["dataRegion"] == "homelab-node1"
    assert values["cluster"]["distributionTls"]["trustDomain"] == "mesh.local"


def test_homelab_grants_only_direct_coordination_edges():
    app = yaml.safe_load((DEPLOY / "application.yaml").read_text())
    policy = app["spec"]["source"]["helm"]["valuesObject"]["policy"]
    assert policy["version"] == 1
    assert set(policy["tenants"]) == {"homelab"}
    tenant = policy["tenants"]["homelab"]
    assert set(tenant) == {"admin_zones", "reserved_topic_kinds", "rules"}
    assert tenant["admin_zones"] == ["human_operator"]
    assert tenant["reserved_topic_kinds"] == ["role", "service", "atespace"]

    targets = {"coder", "reviewer", "agent_operator", "discord_guild"}
    expected = {
        "coder": {"reviewer"},
        "reviewer": {"coder"},
        "agent_operator": {"coder", "reviewer"},
        "human_operator": targets,
        "intsec": targets,
    }
    grants = {}
    for rule in tenant["rules"]:
        sender, target = rule["from_zone"], rule["to_zone"]
        assert target != "intsec"
        destinations = grants.setdefault(sender, set())
        assert target not in destinations, (sender, target)
        destinations.add(target)
        assert sorted(rule["capabilities"]) == ["ask", "discover", "notify"]
        if sender == "intsec":
            assert rule["hidden_sender_alias"] == "security-audit"
        else:
            assert "hidden_sender_alias" not in rule
    assert grants == expected


def test_distribution_certificate_chain():
    documents = yaml.safe_load_all((DEPLOY / "resources/tls.yaml").read_text())
    specs = {}
    for doc in documents:
        assert doc["apiVersion"] == "cert-manager.io/v1"
        assert doc["metadata"]["namespace"] == NAMESPACE
        key = doc["kind"], doc["metadata"]["name"]
        assert key not in specs
        specs[key] = doc["spec"]

    bootstrap = "session-mesh-bootstrap"
    ca = "session-mesh-dist-ca"
    assert len(specs) == 4
    assert specs["Issuer", bootstrap] == {"selfSigned": {}}
    root = specs["Certificate", ca]
    assert root["isCA"] is True
    assert root["secretName"] == ca
    assert specs["Issuer", ca] == {"ca": {"secretName": ca}}
    leaf = specs["Certificate", "session-mesh-dist-tls"]
    for cert, issuer in [(root, bootstrap), (leaf, ca)]:
        assert cert["issuerRef"] == {
            "group": "cert-manager.io",
            "kind": "Issuer",
            "name": issuer,
        }
    assert leaf.get("isCA", False) is False
    assert leaf["secretName"] == "mesh-dist-tls"
    assert leaf["uris"] == ["spiffe://mesh.local/region/homelab-node1/node"]
    assert sorted(leaf["usages"]) == ["client auth", "server auth"]
    assert leaf["privateKey"]["algorithm"] == "Ed25519"


def _peers(rules, direction):
    """Accept only one endpoint selector per rule and explicit port lists."""
    peers = {}
    for rule in rules:
        assert set(rule) == {direction, "toPorts"}
        (selector,) = rule[direction]
        assert set(selector) == {"matchLabels"}
        labels = selector["matchLabels"].copy()
        namespace = labels.pop(POD_NAMESPACE)
        (label,) = labels.items()
        key = (namespace, *label)
        assert key not in peers
        (group,) = rule["toPorts"]
        assert set(group) == {"ports"}
        ports = set()
        for port in group["ports"]:
            assert set(port) == {"port", "protocol"}
            ports.add((port["port"], port["protocol"]))
        peers[key] = ports
    return peers


def test_cilium_allows_only_internal_peers():
    policies = yaml.safe_load_all(
        (DEPLOY / "resources/network-policy.yaml").read_text()
    )
    name = "app.kubernetes.io/name"
    mesh = (NAMESPACE, name, NAMESPACE)
    ate = (NAMESPACE, name, "ate-bridge")
    meter = (NAMESPACE, name, "broker-meter")
    dns = ("kube-system", "k8s:k8s-app", "kube-dns")
    cluster = {("4000", "TCP"), ("4369", "TCP"), ("9100", "TCP")}
    ingress, egress = {}, {}
    for policy in policies:
        assert policy["apiVersion"] == "cilium.io/v2"
        assert policy["kind"] == "CiliumNetworkPolicy"
        assert policy["metadata"]["namespace"] == NAMESPACE
        role = policy["metadata"]["name"]
        assert role not in ingress
        assert "specs" not in policy
        spec = policy["spec"]
        assert set(spec) == {
            "endpointSelector",
            "enableDefaultDeny",
            "ingress",
            "egress",
        }
        assert spec["endpointSelector"] == {"matchLabels": {name: role}}
        assert spec["enableDefaultDeny"] == {"ingress": True, "egress": True}
        ingress[role] = _peers(spec["ingress"], "fromEndpoints")
        egress[role] = _peers(spec["egress"], "toEndpoints")
        assert egress[role].pop(dns) == {("53", "TCP"), ("53", "UDP")}
    assert ingress == {
        NAMESPACE: {
            mesh: cluster,
            ("ate-system", "app", "atenet-egress"): {("4000", "TCP")},
        },
        "ate-bridge": {mesh: {("50051", "TCP")}},
        "broker-meter": {mesh: {("50052", "TCP")}},
    }
    assert egress == {
        NAMESPACE: {mesh: cluster, ate: {("50051", "TCP")}, meter: {("50052", "TCP")}},
        "ate-bridge": {("ate-system", "app", "ate-api-server"): {("443", "TCP")}},
        "broker-meter": {
            ("factory", name, "factory-broker"): {("8080", "TCP")},
            ("factory-db", "cnpg.io/cluster", "factory-db"): {("5432", "TCP")},
        },
    }
