"""Argo CD must keep a guard when Git drops it.

The removal of a guard opens what it closed, or it ends a report. The edge,
credential and mirror guards have this check in their own tests.
"""

import os
from pathlib import Path
import subprocess

import pytest
import yaml

PROJECTS = Path(__file__).absolute().parents[4]
PLATFORM = PROJECTS / "home-cluster/platform"


def helm(namespace, chart, values):
    command = [os.environ.get("HELM_BIN", "helm"), "template", namespace, chart]
    return [*command, "-n", namespace, "-f", values]


def kustomize(path):
    return [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", PLATFORM / path]


ARGOCD = PLATFORM / "argocd/chart"
FACTORY = PROJECTS / "factory"


@pytest.mark.parametrize(
    ("render", "guards"),
    [
        (
            helm("argocd", ARGOCD, ARGOCD / "values-factory.yaml"),
            ["argocd-sync-healer"],
        ),
        (
            helm("factory", FACTORY / "chart", FACTORY / "deploy/values.yaml"),
            ["factory-broker-operator-pods", "factory-broker-secrets"],
        ),
        (kustomize("onepassword"), ["namespace-onepassword-items"]),
        (
            kustomize("pod-host-access/resources"),
            ["application-pod-host-access", "pod-image-digest"],
        ),
        (kustomize("substrate/resources"), ["sandboxconfig-assets"]),
    ],
)
def test_argo_cd_keeps_the_guards(render, guards):
    docs = yaml.safe_load_all(subprocess.check_output(render, text=True))
    found = {(doc["kind"], doc["metadata"]["name"]): doc for doc in docs if doc}
    for guard in guards:
        kept = [
            ("ValidatingAdmissionPolicy", guard),
            ("ValidatingAdmissionPolicyBinding", guard),
        ]
        # A guard that loses its parameters refuses every change.
        if parameters := found[kept[1]]["spec"].get("paramRef"):
            kept.append(("ConfigMap", parameters["name"]))
        for key in kept:
            annotations = found[key]["metadata"].get("annotations", {})
            options = annotations.get("argocd.argoproj.io/sync-options")
            assert options == "Prune=false,Delete=false", key
