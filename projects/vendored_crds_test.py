import os
from pathlib import Path
import subprocess

import pytest
import yaml


@pytest.mark.parametrize("name", ["cloudnative-pg", "external-secrets"])
def test_vendored_crds_retain_prune_and_delete_protection(name):
    root = Path(__file__).parent / "home-cluster/platform" / name

    output = subprocess.check_output(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", root / "resources"]
    )
    crds = [
        doc["metadata"]
        for doc in yaml.safe_load_all(output)
        if doc["kind"] == "CustomResourceDefinition"
    ]
    assert crds
    for crd in crds:
        assert (
            crd.get("annotations", {}).get("argocd.argoproj.io/sync-options")
            == "Prune=false,Delete=false"
        ), crd["name"]
