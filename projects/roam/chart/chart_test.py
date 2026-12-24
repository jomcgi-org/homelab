"""Chart posture tests for the isolated Stage R0 Pi Roam deployment."""

import os
from pathlib import Path
import subprocess

import yaml


def _render(*extra_args: str) -> dict[tuple[str, str], dict]:
    chart_dir = Path(__file__).parent
    cmd = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "roam",
        str(chart_dir),
        "--namespace",
        "roam",
        *extra_args,
    ]
    out = subprocess.check_output(cmd, text=True)
    return {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(out)
        if doc
    }


def test_default_chart_is_staged_off_and_hardened():
    docs = _render()

    deploy = docs["Deployment", "roam"]
    assert deploy["spec"]["replicas"] == 0
    assert deploy["spec"]["strategy"] == {"type": "Recreate"}
    pod = deploy["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["enableServiceLinks"] is False
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["runAsUser"] == 65532

    (container,) = pod["containers"]
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["allowPrivilegeEscalation"] is False
    assert container["securityContext"]["capabilities"] == {"drop": ["ALL"]}

    env = {e["name"]: e["value"] for e in container["env"]}
    assert env["XDG_CONFIG_HOME"] == "/etc/roam"
    assert env["PI_ROAM_DATA_ROOT"] == "/data/roam"
    assert env["PI_ROAM_CACHE_ROOT"] == "/tmp/roam-cache"
    assert env["PI_ROAM_PUBLIC_HOST"] == "roam.jomcgi.dev"
    assert env["PI_ROAM_DISABLE_INVITES"] == "true"
    assert env["PI_ROAM_ADMIN_GROUPS"] == "authentik Admins"
    assert env["PI_ROAM_ALLOWED_GROUPS"] == ""
    assert env["PI_ROAM_WIDGET_LIBS_ORIGIN"] == "https://artifact.jomcgi.dev/_lib/"

    pvc = docs["PersistentVolumeClaim", "roam-data"]["spec"]
    assert pvc["accessModes"] == ["ReadWriteOnce"]
    assert pvc["storageClassName"] == "local-path"

    netpol = docs["CiliumNetworkPolicy", "roam"]["spec"]
    assert netpol["egress"] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "roam-broker",
                        "app.kubernetes.io/name": "roam-broker",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        }
    ]
    assert netpol["ingress"] == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "edge",
                        "gateway.envoyproxy.io/owning-gateway-name": "edge",
                        "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8799", "protocol": "TCP"}]}],
        }
    ]

    grant = docs["ReferenceGrant", "edge-roam"]["spec"]
    assert grant == {
        "from": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "namespace": "edge",
            }
        ],
        "to": [{"group": "", "kind": "Service", "name": "roam"}],
    }

    op_item = docs["OnePasswordItem", "ghcr-imagepull-secret"]
    assert op_item["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "ghcr-read-permissions",
    ]

    sa = docs["ServiceAccount", "roam"]
    assert sa["automountServiceAccountToken"] is False


def test_broker_egress_can_be_disabled():
    docs = _render("--set", "broker.enabled=false")
    assert docs["CiliumNetworkPolicy", "roam"]["spec"]["egress"] == []


def test_application_yaml_enforces_restricted_pod_security():
    app = yaml.safe_load(Path(os.environ["APPLICATION_YAML"]).read_text())
    labels = app["spec"]["syncPolicy"]["managedNamespaceMetadata"]["labels"]
    assert labels["pod-security.kubernetes.io/enforce"] == "restricted"
    assert app["spec"]["destination"]["namespace"] == "roam"
