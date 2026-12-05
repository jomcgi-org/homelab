"""Exercise PodList checks and the checked-in CloudNativePG operator deployment."""
# invariant: PLAT-11
# gazelle:ignore check_image_digests,check_image_digests.violations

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
