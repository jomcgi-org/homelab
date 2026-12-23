import os
from pathlib import Path
import subprocess

import pytest
import yaml

# The highest memory.peak of this container in a test, in bytes: the longest
# input, and then 12 requests at once.
MEASURED_PEAK = 1474 * 2**20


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


@pytest.fixture
def pod(resources):
    (deployment,) = [doc for doc in resources if doc["kind"] == "Deployment"]
    return deployment["spec"]["template"]["spec"]


def quantity(value):
    """Return a Kubernetes quantity as a number of bytes or cores."""
    text = str(value)
    for suffix, factor in {"Gi": 2**30, "Mi": 2**20, "m": 0.001}.items():
        if text.endswith(suffix):
            return float(text.removesuffix(suffix)) * factor
    return float(text)


def test_model_server(pod):
    (server,) = pod["containers"]
    args = server["args"]
    assert server["command"] == ["/app/llama-server"]
    for flag, value in [
        ("--alias", "voyage-4-nano"),
        ("--host", "0.0.0.0"),
        ("--port", "8080"),
        ("--n-gpu-layers", "0"),
        ("--flash-attn", "on"),
        ("--cache-ram", "0"),
        ("--override-kv", "qwen3.attention.causal=bool:false"),
    ]:
        assert args[args.index(flag) + 1] == value
    assert "--embedding" in args
    assert [(port["name"], port["containerPort"]) for port in server["ports"]] == [
        ("http", 8080)
    ]
    # The CUDA build is 2.2 GiB, and this service has no GPU.
    image, digest = server["image"].split("@")
    assert "cuda" not in image
    assert digest.startswith("sha256:")

    (model,) = [v for v in pod["volumes"] if v["name"] == "model"]
    tag, digest = model["image"]["reference"].split("@")
    assert tag == "ghcr.io/jomcgi/models/voyageai/voyage-4-nano:jsonmartin-gguf-q8-0"
    assert digest.startswith("sha256:")
    (mount,) = server["volumeMounts"]
    assert mount == {"name": "model", "mountPath": "/model-image", "readOnly": True}
    assert args[args.index("--model") + 1] == "/model-image/voyage-4-nano-q8_0.gguf"


def test_only_a_pod_with_the_golden_vectors_gets_requests(resources, pod):
    chart = Path(__file__).parent
    # golden_check_test.py tests the script, and serving_check.py runs this command
    # in the container.
    assert pod["containers"][0]["startupProbe"]["exec"]["command"] == [
        "python3",
        "-I",
        "-c",
        (chart / "golden_check.py").read_text(),
        "http://127.0.0.1:8080",
        (chart / "golden.json").read_text(),
    ]
    (service,) = [doc for doc in resources if doc["kind"] == "Service"]
    assert "publishNotReadyAddresses" not in service["spec"]


def test_one_slot_holds_the_longest_input(pod):
    """serving_check.py proved the vectors and the memory limit for these sizes."""
    args = pod["containers"][0]["args"]
    sizes = {
        "--parallel": "1",
        "--ctx-size": "8192",
        "--batch-size": "8192",
        "--ubatch-size": "8192",
    }
    assert {flag: args[args.index(flag) + 1] for flag in sizes} == sizes


def test_the_limit_covers_the_measured_peak(pod):
    resources = pod["containers"][0]["resources"]
    limit = quantity(resources["limits"]["memory"])
    assert limit >= 1.25 * MEASURED_PEAK
    # Usage without callers is far below the peak, so the request covers it too.
    assert quantity(resources["requests"]["memory"]) == limit


def test_an_upgrade_starts_the_new_pod_first(resources):
    (deployment,) = [doc for doc in resources if doc["kind"] == "Deployment"]
    assert deployment["spec"]["strategy"] == {
        "type": "RollingUpdate",
        "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 0},
    }


def test_the_quota_admits_a_replacement_during_an_upgrade(resources, pod):
    """An upgrade runs two pods. The pod on a lost node still counts when its
    replacement starts."""
    (quota,) = [doc for doc in resources if doc["kind"] == "ResourceQuota"]
    hard = quota["spec"]["hard"]
    server = pod["containers"][0]["resources"]
    for name, value in {
        "requests.cpu": server["requests"]["cpu"],
        "requests.memory": server["requests"]["memory"],
        "limits.memory": server["limits"]["memory"],
    }.items():
        assert quantity(hard[name]) >= 3 * quantity(value), name


def test_probes(pod):
    server = pod["containers"][0]
    startup, readiness, liveness = (
        server[f"{name}Probe"] for name in ("startup", "readiness", "liveness")
    )
    for probe in (readiness, liveness):
        assert probe["httpGet"] == {"path": "/health", "port": "http"}
        # The default of one second is too short for a busy node.
        assert probe["timeoutSeconds"] >= 2
    # On a full node, the golden texts took up to seven seconds.
    assert startup["timeoutSeconds"] >= 20
    assert startup["periodSeconds"] <= 10

    def patience(probe):
        return probe["periodSeconds"] * probe["failureThreshold"]

    assert patience(startup) >= 300
    # The Service drops a slow pod before the kubelet restarts it.
    assert patience(liveness) >= 2 * patience(readiness)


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
