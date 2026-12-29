import os
from pathlib import Path
import shutil
import subprocess

import yaml


def test_operator_survives_the_loss_of_a_node(tmp_path):
    # Resolve Bazel runfile symlinks inside Kustomize's load root.
    resources = Path(__file__).absolute().parents[1] / "resources"
    root = shutil.copytree(resources, tmp_path / "resources")
    rendered = subprocess.check_output(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", root]
    )
    spec = next(
        doc["spec"]
        for doc in yaml.safe_load_all(rendered)
        if doc["kind"] == "Deployment"
        and doc["metadata"]["name"] == "cnpg-cloudnative-pg"
    )
    assert spec["replicas"] == 2
    pod = spec["template"]["spec"]
    required = pod["affinity"]["podAntiAffinity"][
        "requiredDuringSchedulingIgnoredDuringExecution"
    ]
    assert {
        "labelSelector": spec["selector"],
        "topologyKey": "kubernetes.io/hostname",
    } in required
    manager = next(c for c in pod["containers"] if c["name"] == "manager")
    assert "--leader-elect" in manager["args"]
