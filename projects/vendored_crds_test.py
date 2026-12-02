import os
from pathlib import Path
import subprocess

import pytest
import yaml


@pytest.mark.parametrize("name", ["cloudnative-pg", "external-secrets"])
def test_application_prunes_but_retains_crds(name):
    root = Path(__file__).parent / "home-cluster/platform" / name
    application = yaml.safe_load((root / "application.yaml").read_text())
    assert application["spec"]["syncPolicy"]["automated"]["prune"] is True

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
