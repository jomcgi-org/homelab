"""Pin the staged release, the application identity and its two destinations."""

import os
from pathlib import Path
import subprocess

import pytest
import yaml


@pytest.fixture(scope="module")
def docs():
    chart = Path(__file__).parent
    digest = "sha256:" + "a" * 64
    rendered = subprocess.check_output(
        [
            os.getenv("HELM_BIN", "helm"),
            "template",
            "home-manager",
            chart,
            "-n",
            "home-manager",
            "--set-string",
            f"image.digest={digest}",
        ],
        text=True,
    )
    return {d["kind"]: d for d in yaml.safe_load_all(rendered) if d}


def test_staged_application(docs):
    app = yaml.safe_load(Path(os.environ["APPLICATION_YAML"]).read_text())
    spec = app["spec"]
    assert spec["project"] == "apps"
    assert "CreateNamespace=true" not in spec["syncPolicy"]["syncOptions"]
    assert spec["destination"]["namespace"] == "home-manager"
    assert spec["source"]["chart"] == "home-manager"
    assert spec["source"]["helm"]["valuesObject"]["replicas"] == 0
    assert (
        spec["syncPolicy"]["managedNamespaceMetadata"]["labels"][
            "pod-security.kubernetes.io/enforce"
        ]
        == "restricted"
    )
    assert docs["Deployment"]["spec"]["replicas"] == 0


def test_pod_contract(docs):
    pod = docs["Deployment"]["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert (
        pod["serviceAccountName"]
        == docs["ServiceAccount"]["metadata"]["name"]
        == "home-manager-app"
    )
    assert docs["ServiceAccount"]["automountServiceAccountToken"] is False
    assert pod["imagePullSecrets"] == [{"name": "ghcr-pull-secret"}]
    assert docs["OnePasswordItem"]["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "ghcr-read-permissions",
    ]
    assert pod["securityContext"] == {
        "runAsNonRoot": True,
        "runAsUser": 65532,
        "runAsGroup": 65532,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    (container,) = pod["containers"]
    assert (
        container["image"]
        == "ghcr.io/jomcgi/homelab/projects/home-manager@sha256:" + "a" * 64
    )
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    assert {port["name"]: port["containerPort"] for port in container["ports"]} == {
        "http": 8080,
        "probe": 9090,
    }
    assert container["livenessProbe"]["httpGet"] == {
        "path": "/healthz",
        "port": "probe",
    }
    assert container["readinessProbe"]["httpGet"] == {
        "path": "/readyz",
        "port": "probe",
    }
    env = {e["name"]: e.get("value", e.get("valueFrom")) for e in container["env"]}
    assert env == {
        "DATABASE_URL": {"secretKeyRef": {"name": "home-manager-app", "key": "uri"}},
        "LISTEN_ADDR": ":8080",
        "PROBE_ADDR": ":9090",
        "WEB_DIR": "/app/web",
        "HOME_ASSISTANT_URL": "https://ha.jomcgi.dev",
        "PUBLIC_BASE_URL": "https://home.jomcgi.dev",
        "LLM_BROKER_URL": "http://roam-broker.roam-broker.svc:8082/api/v1",
        "LLM_MODEL": "anthropic/claude-sonnet-5.6",
    }


def test_only_edge_can_reach_http_and_only_internal_egress(docs):
    labels = {"app.kubernetes.io/name": "home-manager"}
    assert docs["Service"]["spec"] == {
        "type": "ClusterIP",
        "selector": labels,
        "ports": [{"name": "http", "port": 8080, "targetPort": "http"}],
    }
    assert docs["Deployment"]["spec"]["template"]["metadata"]["labels"] == labels
    assert docs["ReferenceGrant"]["spec"] == {
        "from": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "namespace": "edge",
            }
        ],
        "to": [{"group": "", "kind": "Service", "name": "home-manager"}],
    }

    def rule(direction, namespace, labels, port):
        return {
            direction: [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": namespace,
                        **labels,
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": str(port), "protocol": "TCP"}]}],
        }

    assert docs["CiliumNetworkPolicy"]["spec"] == {
        "endpointSelector": {"matchLabels": labels},
        "ingress": [
            rule(
                "fromEndpoints",
                "edge",
                {
                    "gateway.envoyproxy.io/owning-gateway-name": "edge",
                    "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
                },
                8080,
            )
        ],
        "egress": [
            rule(
                "toEndpoints", "home-manager", {"cnpg.io/cluster": "home-manager"}, 5432
            ),
            rule(
                "toEndpoints",
                "roam-broker",
                {"app.kubernetes.io/name": "roam-broker"},
                8082,
            ),
        ],
    }
