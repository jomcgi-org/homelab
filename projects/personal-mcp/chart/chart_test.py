"""Helm template tests asserting personal-mcp has zero external ingress and strict cluster-internal isolation."""

import os
from pathlib import Path
import subprocess

import yaml

CHART_DIR = Path(__file__).parent
FORBIDDEN_INGRESS_KINDS = {
    "HTTPRoute",
    "GRPCRoute",
    "TCPRoute",
    "TLSRoute",
    "Gateway",
    "GatewayClass",
    "SecurityPolicy",
    "ReferenceGrant",
    "Ingress",
    "CloudflareTunnel",
    "CloudflareDNS",
    "Tunnel",
    "ClusterTunnel",
}


def render(*extra_args):
    cmd = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "personal-mcp",
        str(CHART_DIR),
        "-n",
        "personal-mcp",
        "--set-string",
        "image.digest=sha256:" + "0" * 64,
        *extra_args,
    ]
    out = subprocess.check_output(cmd, text=True)
    return [doc for doc in yaml.safe_load_all(out) if doc]


def test_zero_external_ingress_and_clusterip_only():
    docs = render()
    kinds = {doc["kind"] for doc in docs}

    forbidden = kinds & FORBIDDEN_INGRESS_KINDS
    assert not forbidden, (
        f"forbidden external ingress resource(s) rendered: {sorted(forbidden)}"
    )

    services = [doc for doc in docs if doc["kind"] == "Service"]
    assert len(services) == 1
    svc = services[0]
    assert svc["spec"]["type"] == "ClusterIP"
    assert not svc["spec"].get("externalIPs")
    ports = svc["spec"]["ports"]
    assert len(ports) == 1
    assert ports[0]["port"] == 8080
    assert ports[0]["targetPort"] == "http"


def test_cilium_network_policy_boundaries():
    docs = render()
    policies = [doc for doc in docs if doc["kind"] == "CiliumNetworkPolicy"]
    assert len(policies) == 1
    spec = policies[0]["spec"]
    assert spec["endpointSelector"] == {
        "matchLabels": {"app.kubernetes.io/name": "personal-mcp"}
    }

    ingress = spec["ingress"]
    assert len(ingress) == 1
    assert ingress[0]["fromEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "ate-system",
                "app": "atenet-egress",
            }
        }
    ]
    assert ingress[0]["toPorts"] == [{"ports": [{"port": "8080", "protocol": "TCP"}]}]

    egress = spec["egress"]
    assert len(egress) == 2
    assert egress[0] == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "home-assistant",
                    "app.kubernetes.io/name": "home-assistant",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8123", "protocol": "TCP"}]}],
    }
    assert egress[1] == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "ate-system",
                    "app": "ate-idp-server",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}],
    }


def test_staged_off_defaults_and_pod_security():
    docs = render()
    deployments = [doc for doc in docs if doc["kind"] == "Deployment"]
    assert len(deployments) == 1
    dep = deployments[0]
    assert dep["spec"]["replicas"] == 0

    pod = dep["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["runAsUser"] == 65532
    assert pod["securityContext"]["seccompProfile"]["type"] == "RuntimeDefault"
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]

    c = pod["containers"][0]
    assert c["securityContext"]["readOnlyRootFilesystem"] is True
    assert c["securityContext"]["allowPrivilegeEscalation"] is False
    assert c["securityContext"]["capabilities"]["drop"] == ["ALL"]
    assert c["readinessProbe"]["httpGet"]["port"] == "admin"
    assert c["livenessProbe"]["httpGet"]["port"] == "admin"

    env = {e["name"]: e for e in c["env"]}
    assert (
        env["HOME_ASSISTANT_URL"]["value"]
        == "http://home-assistant.home-assistant.svc:8123"
    )
    assert env["HOME_ASSISTANT_TOKEN"]["valueFrom"]["secretKeyRef"] == {
        "name": "personal-mcp-home-assistant",
        "key": "token",
    }
    assert env["ACTOR_JWT_AUDIENCE"]["value"] == "personal-mcp"

    # By default only the existing GHCR pull secret OnePasswordItem renders;
    # the new Home Assistant token item stays disabled until created in 1Password.
    items = [doc for doc in docs if doc["kind"] == "OnePasswordItem"]
    assert [i["metadata"]["name"] for i in items] == ["ghcr-imagepull-secret"]
    assert items[0]["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "ghcr-read-permissions",
    ]


def test_onepassword_item_renders_when_enabled():
    docs = render(
        "--set",
        "homeAssistant.onepassword.enabled=true",
        "--set",
        "replicas=1",
    )
    items = {i["metadata"]["name"]: i for i in docs if i["kind"] == "OnePasswordItem"}
    assert set(items) == {
        "ghcr-imagepull-secret",
        "personal-mcp-home-assistant",
    }
    assert items["personal-mcp-home-assistant"]["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "personal-mcp-home-assistant",
    ]
    kinds = {doc["kind"] for doc in docs}
    assert not (kinds & FORBIDDEN_INGRESS_KINDS)
