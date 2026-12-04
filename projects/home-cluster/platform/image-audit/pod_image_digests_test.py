"""Exercise the live PodList input to the platform image audit."""
# invariant: PLAT-11
# gazelle:ignore check_image_digests,check_image_digests.violations

import pytest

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
