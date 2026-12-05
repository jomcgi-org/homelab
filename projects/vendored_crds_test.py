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


# Keep previous identities in the inventory. Allow intentional removals by
# listing their full "API group, kind, namespace, name" identity here.
ALLOWED_REMOVALS = {"cloudnative-pg": set(), "external-secrets": set()}


@pytest.mark.parametrize("name", ALLOWED_REMOVALS)
def test_vendored_object_inventory(name):
    projects = Path(__file__).parent
    output = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            projects / "home-cluster/platform" / name / "resources",
        ]
    )
    if name == "external-secrets":
        chart = projects / "home-cluster/platform" / name / "chart"
        output += b"\n---\n" + subprocess.check_output(
            [
                os.environ.get("HELM_BIN", "helm"),
                "template",
                name,
                chart,
                "--namespace",
                name,
            ]
        )
    current = set()
    for doc in yaml.safe_load_all(output):
        if doc is None:
            continue
        group = doc["apiVersion"].rpartition("/")[0] or "core"
        meta = doc["metadata"]
        current.add(
            f"{group} {doc['kind']} {meta.get('namespace', '-')} {meta['name']}"
        )

    previous = set((projects / f"{name}.inventory").read_text().splitlines())
    assert previous - current == ALLOWED_REMOVALS[name]
    assert not current - previous, (
        f"Record new object identities: {sorted(current - previous)}"
    )
