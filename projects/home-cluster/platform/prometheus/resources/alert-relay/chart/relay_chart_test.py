import os
from pathlib import Path
import subprocess

import yaml


def pod_spec(digest="sha256:" + "a" * 64):
    chart = Path(__file__).resolve().parent
    rendered = subprocess.check_output(
        [
            os.environ["HELM_BIN"],
            "template",
            "alert-relay",
            str(chart),
            "--set",
            f"image.digest={digest}",
        ],
        text=True,
    )
    deployment = next(
        doc for doc in yaml.safe_load_all(rendered) if doc["kind"] == "Deployment"
    )
    return deployment["spec"]["template"]["spec"]


def test_deployment_pins_built_digest():
    digest = "sha256:" + "b" * 64
    pod = pod_spec(digest)
    assert (
        pod["containers"][0]["image"]
        == f"ghcr.io/jomcgi/homelab/projects/factory/alert-relay@{digest}"
    )
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]


def test_outage_survives_a_container_restart():
    pod = pod_spec()
    (container,) = pod["containers"]
    # The relay writes its outage file here by default.
    (mount,) = [m for m in container["volumeMounts"] if not m.get("readOnly")]
    assert mount["mountPath"] == "/var/lib/alert-relay" and "args" not in container
    volume = next(v for v in pod["volumes"] if v["name"] == mount["name"])
    assert volume["emptyDir"] == {"sizeLimit": "1Mi"}
