"""Exercise PodList checks and the checked-in CloudNativePG operator deployment."""
# invariant: PLAT-11
# gazelle:ignore check_image_digests,check_image_digests.violations

import hashlib
import json
import os
import subprocess
from pathlib import Path

import pytest
import yaml

from check_image_digests import violations


@pytest.mark.parametrize(
    "field", ["containers", "initContainers", "ephemeralContainers"]
)
def test_pod_image_digest(field):
    image = "example/controller:v1"
    pinned = image + "@sha256:" + "a" * 64

    def pod(namespace, name, reference):
        return {
            "kind": "Pod",
            "metadata": {"namespace": namespace, "name": name},
            "spec": {field: [{"name": "controller", "image": reference}]},
        }

    pods = {
        "kind": "PodList",
        "items": [
            pod("kube-system", "coredns-abc", image),
            pod("factory", "controller", pinned),
            pod("factory", "coredns-abc", image),
            pod("kube-system", "factory-controller", image),
        ],
    }
    assert list(violations(pods)) == [
        f"factory/coredns-abc: {image}",
        f"kube-system/factory-controller: {image}",
    ]


def test_cnpg_operator_digest():
    manifest = (
        Path(__file__).absolute().parents[1]
        / "cloudnative-pg/resources/upstream/operator.yaml"
    )
    (deployment,) = (
        doc
        for doc in yaml.safe_load_all(manifest.read_text())
        if doc and doc["kind"] == "Deployment"
    )
    assert not list(violations(deployment))

    container = deployment["spec"]["template"]["spec"]["containers"][0]
    container["image"] = container["image"].split("@")[0]
    assert list(violations(deployment)) == [
        f"{deployment['metadata'].get('namespace', '')}/{deployment['metadata']['name']}: {container['image']}"
    ]


def test_cilium_rendered_images():
    root = Path(__file__).absolute().parents[4]
    cilium = root / "projects/home-cluster/platform/cilium"
    spec = yaml.safe_load((cilium / "application.yaml").read_text())["spec"]
    (source,) = (item for item in spec["sources"] if "chart" in item)
    chart = Path(os.environ["CILIUM_CHART"])
    lock = json.loads((cilium / "chart-mirror.json").read_text())
    assert hashlib.sha256(chart.read_bytes()).hexdigest() == lock["sha256"]
    helm = source["helm"]
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        helm["releaseName"],
        str(chart),
        "--namespace",
        spec["destination"]["namespace"],
    ]
    for values in helm["valueFiles"]:
        command.extend(["--values", str(root / values.removeprefix("$values/"))])
    docs = list(yaml.safe_load_all(subprocess.check_output(command, text=True)))
    assert any(doc and doc["kind"] == "DaemonSet" for doc in docs)
    assert not (missing := [msg for doc in docs if doc for msg in violations(doc)]), (
        missing
    )


def test_external_secrets_rendered_images():
    root = Path(__file__).absolute().parents[1] / "external-secrets"
    # The upstream Helm render supplies the controllers. The local chart
    # supplies the namespace and policies alongside those deployments.
    operator = (root / "resources/upstream/operator.yaml").read_text()
    local = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "external-secrets",
            str(root / "chart"),
            "--namespace",
            "external-secrets",
        ],
        text=True,
    )
    docs = [
        doc for stream in (operator, local) for doc in yaml.safe_load_all(stream) if doc
    ]
    assert {
        "external-secrets",
        "external-secrets-cert-controller",
        "external-secrets-webhook",
    } <= {doc["metadata"]["name"] for doc in docs if doc["kind"] == "Deployment"}
    assert not (missing := [msg for doc in docs for msg in violations(doc)]), missing
