"""Render the healer chart with a built digest, as release CI publishes it."""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

CHART = Path(__file__).resolve().parent


def render(*args):
    return subprocess.run(
        [os.environ["HELM_BIN"], "template", "argocd-healer", str(CHART), *args],
        capture_output=True,
        text=True,
        check=False,
    )


def test_workload_pins_built_digest():
    digest = "sha256:" + "a" * 64
    result = render("--namespace", "argocd", "--set", f"image.digest={digest}")
    assert result.returncode == 0, result.stderr
    docs = {
        (d["kind"], d["metadata"]["name"]): d
        for d in yaml.safe_load_all(result.stdout)
        if d
    }
    pod = docs["StatefulSet", "sync-healer"]["spec"]["template"]["spec"]
    assert (
        pod["containers"][0]["image"]
        == f"ghcr.io/jomcgi/homelab/projects/home-cluster/platform/argocd/healer@{digest}"
    )
    assert pod["imagePullSecrets"] == [{"name": "sync-healer-imagepull"}]
    item = docs["OnePasswordItem", "sync-healer-imagepull"]
    assert item["type"] == "kubernetes.io/dockerconfigjson"
    # The onepassword admission list must allow this item in namespace argocd.
    admission = next(
        doc
        for doc in yaml.safe_load_all(
            (CHART.parents[2] / "onepassword" / "admission.yaml").read_text()
        )
        if doc["kind"] == "ConfigMap"
    )
    assert item["spec"]["itemPath"] in admission["data"]["argocd"].splitlines()
    healer = {"matchLabels": {"app": "sync-healer"}}
    server = {"matchLabels": {"app.kubernetes.io/name": "argocd-server"}}
    api_ports = [{"ports": [{"port": "8080", "protocol": "TCP"}]}]
    outbound = docs["CiliumNetworkPolicy", "sync-healer"]["spec"]
    assert outbound["endpointSelector"] == healer
    assert {"toEndpoints": [server], "toPorts": api_ports} in outbound["egress"]
    inbound = docs["CiliumNetworkPolicy", "sync-healer-server-ingress"]["spec"]
    assert inbound["endpointSelector"] == server
    assert inbound["ingress"] == [{"fromEndpoints": [healer], "toPorts": api_ports}]


@pytest.mark.parametrize("args", [(), ("--set", "image.digest=")])
def test_render_refuses_without_digest(args):
    # A values file cannot hand-pin the image: without the build-time digest
    # the chart does not render.
    result = render(*args)
    assert result.returncode != 0
    assert "image.digest is required" in result.stderr
