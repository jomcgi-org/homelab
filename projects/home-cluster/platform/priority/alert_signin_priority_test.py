import os
from pathlib import Path
import shutil
import subprocess

import pytest
import yaml


PLATFORM = Path(__file__).absolute().parents[1]


@pytest.mark.parametrize(
    "directory,release,kind,name",
    [
        ("prometheus/resources", None, "StatefulSet", "prometheus"),
        ("prometheus/resources", None, "Deployment", "alertmanager"),
        ("prometheus/resources", None, "Deployment", "kube-state-metrics"),
        ("cloudnative-pg/resources", None, "Deployment", "cnpg-cloudnative-pg"),
        ("authentik/chart", "authentik", "Deployment", "authentik-server"),
        ("authentik/chart", "authentik", "Deployment", "authentik-worker"),
        ("onepassword/chart", "connect", "Deployment", "onepassword-connect"),
        (
            "prometheus/resources/alert-relay/chart",
            "alert-relay",
            "Deployment",
            "alert-relay",
        ),
    ],
)
def test_pod_priority(directory, release, kind, name, tmp_path):
    source = PLATFORM / directory
    if release:
        command = [os.environ.get("HELM_BIN", "helm"), "template", release, source]
        if release == "alert-relay":
            command.extend(["--set", "image.digest=sha256:" + "a" * 64])
        else:
            command.extend(["-f", source / "values-factory.yaml"])
    else:
        # Resolve runfile symlinks inside the kustomization's load root.
        root = shutil.copytree(source, tmp_path / "resources")
        command = [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", root]
    manifests = subprocess.check_output(command, text=True)
    pods = {
        doc["metadata"]["name"]: doc["spec"]["template"]["spec"]
        for doc in yaml.safe_load_all(manifests)
        if doc and doc["kind"] == kind
    }
    assert pods[name].get("priorityClassName") == "factory-platform", name
