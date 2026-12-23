"""Check that Argo CD cannot delete the Namespace of the tunnel."""

import os
import subprocess
from pathlib import Path

import yaml


def test_argocd_keeps_the_namespace():
    render = subprocess.check_output(
        [os.environ["KUSTOMIZE_BIN"], "build", str(Path(__file__).resolve().parent)]
    )
    (namespace,) = [
        doc for doc in yaml.safe_load_all(render) if doc["kind"] == "Namespace"
    ]
    assert namespace["metadata"]["name"] == "cfgate-system"
    assert namespace["metadata"]["annotations"] == {
        "argocd.argoproj.io/sync-options": "Prune=false,Delete=false"
    }
