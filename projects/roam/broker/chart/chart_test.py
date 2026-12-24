"""Chart posture tests for the isolated cluster-internal roam-broker."""

import os
from pathlib import Path
import subprocess

import yaml


def _render(*extra_args: str) -> dict[tuple[str, str], dict]:
    chart_dir = Path(__file__).parent
    cmd = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "roam-broker",
        str(chart_dir),
        "--namespace",
        "roam-broker",
        *extra_args,
    ]
    out = subprocess.check_output(cmd, text=True)
    return {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(out)
        if doc
    }


def test_default_chart_is_staged_off_and_isolated():
    docs = _render()

    # Zero external ingress resources in the broker chart.
    forbidden = {"HTTPRoute", "Gateway", "SecurityPolicy", "ReferenceGrant", "Ingress"}
    assert not ({kind for kind, _ in docs} & forbidden)

    svc = docs["Service", "roam-broker"]["spec"]
    assert svc["type"] == "ClusterIP"
    assert [p["port"] for p in svc["ports"]] == [8080]

    deploy = docs["Deployment", "roam-broker"]
    assert deploy["spec"]["replicas"] == 0
    pod = deploy["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["enableServiceLinks"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["runAsUser"] == 65532
    assert pod["securityContext"]["fsGroup"] == 65532
    assert pod["volumes"][0]["secret"]["defaultMode"] == 0o440
    assert pod["volumes"][1]["name"] == "session-mesh-token"
    assert pod["volumes"][1]["projected"]["defaultMode"] == 0o440
    assert (
        pod["volumes"][1]["projected"]["sources"][0]["serviceAccountToken"]["audience"]
        == "session-mesh-service"
    )

    (container,) = pod["containers"]
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["allowPrivilegeEscalation"] is False
    assert container["securityContext"]["capabilities"] == {"drop": ["ALL"]}

    env = {e["name"]: e["value"] for e in container["env"]}
    assert env["OPENROUTER_UPSTREAM"] == "https://openrouter.ai/api"
    assert (
        env["SESSION_MESH_MCP_URL"]
        == "http://session-mesh-session-mesh.session-mesh.svc:4000/mcp"
    )
    assert env["SESSION_MESH_TOKEN_FILE"] == "/var/run/secrets/session-mesh/token"
    assert "anthropic/claude-sonnet-5.5" in env["ALLOWED_MODELS"].split(",")

    netpol = docs["CiliumNetworkPolicy", "roam-broker"]["spec"]
    assert netpol["ingress"] == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "roam",
                        "app.kubernetes.io/name": "roam",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        }
    ]
    assert netpol["egress"] == [
        {
            "toFQDNs": [{"matchName": "openrouter.ai"}],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "session-mesh",
                        "app.kubernetes.io/name": "session-mesh",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "4000", "protocol": "TCP"}]}],
        },
    ]

    op_pull = docs["OnePasswordItem", "ghcr-pull-secret"]
    assert op_pull["type"] == "kubernetes.io/dockerconfigjson"
    assert op_pull["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "ghcr-read-permissions",
    ]
    op_key = docs["OnePasswordItem", "roam-openrouter"]
    assert op_key["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "factory-discord-llm",
    ]


def test_application_yaml_enforces_restricted_pod_security():
    app = yaml.safe_load(Path(os.environ["APPLICATION_YAML"]).read_text())
    labels = app["spec"]["syncPolicy"]["managedNamespaceMetadata"]["labels"]
    assert labels["pod-security.kubernetes.io/enforce"] == "restricted"
    assert app["spec"]["destination"]["namespace"] == "roam-broker"
