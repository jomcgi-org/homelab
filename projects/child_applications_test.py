"""Check the Applications as the factory parent renders them."""

import os
from pathlib import Path
import subprocess

import yaml


def test_rendered_children_survive_parent_prune_and_delete():
    output = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            Path(__file__).parent / "home-cluster",
        ],
        text=True,
    )
    children = [
        doc["metadata"]
        for doc in yaml.safe_load_all(output)
        if doc["kind"] == "Application"
    ]
    assert children
    for child in children:
        assert (
            child.get("annotations", {}).get("argocd.argoproj.io/sync-options")
            == "Prune=false,Delete=false"
        ), child["name"]
