import os
from pathlib import Path
import shlex
import subprocess

import pytest
import yaml


@pytest.fixture
def resources():
    result = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "--set-string",
            "pullCredentialItem=test-item",
            "inference",
            str(Path(__file__).parent),
            "-n",
            "inference",
        ],
        text=True,
    )
    return [doc for doc in yaml.safe_load_all(result) if doc]


def test_model_server(resources):
    (deployment,) = [doc for doc in resources if doc["kind"] == "Deployment"]
    pod = deployment["spec"]["template"]["spec"]
    (server,) = pod["containers"]
    script = server["args"][0].split("exec /app/llama-server", 1)[1]
    args = shlex.split(script.replace("\\\n", " "))
    assert "--embedding" in args
    for flag, value in [
        ("--alias", "voyage-4-nano"),
        ("--ubatch-size", "8192"),
        ("--batch-size", "8192"),
        ("--n-gpu-layers", "0"),
    ]:
        assert args[args.index(flag) + 1] == value
    (model,) = [v for v in pod["volumes"] if v["name"] == "model"]
    assert model["image"]["reference"] == (
        "ghcr.io/jomcgi/models/voyageai/voyage-4-nano:jsonmartin-gguf-q8-0"
    )
    assert {"name": "model", "mountPath": "/model-image", "readOnly": True} in server[
        "volumeMounts"
    ]
    for probe in ("startupProbe", "readinessProbe", "livenessProbe"):
        assert server[probe]["httpGet"] == {"path": "/health", "port": "http"}


def test_internal_access(resources):
    assert {doc["kind"] for doc in resources} == {
        "Deployment",
        "Service",
        "NetworkPolicy",
        "OnePasswordItem",
        "LimitRange",
        "ResourceQuota",
    }
    (item,) = [doc for doc in resources if doc["kind"] == "OnePasswordItem"]
    assert item["spec"]["itemPath"] == "test-item"
    (service,) = [doc for doc in resources if doc["kind"] == "Service"]
    assert service["spec"]["type"] == "ClusterIP"
    (policy,) = [doc for doc in resources if doc["kind"] == "NetworkPolicy"]
    assert policy["spec"] == {
        "podSelector": {},
        "policyTypes": ["Ingress", "Egress"],
        "ingress": [
            {
                "from": [
                    {
                        "namespaceSelector": {
                            "matchLabels": {"kubernetes.io/metadata.name": "grimoire"}
                        }
                    }
                ],
                "ports": [{"protocol": "TCP", "port": 8080}],
            }
        ],
    }
