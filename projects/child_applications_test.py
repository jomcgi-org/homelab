"""Check the Applications as the factory parent renders them."""

import os
from pathlib import Path
import subprocess

import pytest
import yaml


@pytest.fixture(scope="module")
def rendered():
    output = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            Path(__file__).parent / "home-cluster",
        ],
        text=True,
    )
    return list(yaml.safe_load_all(output))


def test_inference_receives_approved_pull_item(rendered):
    resources = {(doc["kind"], doc["metadata"]["name"]): doc for doc in rendered}
    item = resources["ConfigMap", "onepassword-allowed-items"]["data"]["inference"]
    assert item.strip()
    helm = resources["Application", "inference"]["spec"]["source"]["helm"]
    assert helm["valuesObject"]["pullCredentialItem"] == item


def test_nativelink_hpa_owns_worker_replicas(rendered):
    resources = {(doc["kind"], doc["metadata"]["name"]): doc for doc in rendered}
    app = resources["Application", "nativelink"]["spec"]
    assert "RespectIgnoreDifferences=true" in app["syncPolicy"]["syncOptions"]
    assert [d for d in app["ignoreDifferences"] if d["kind"] == "Deployment"] == [
        {
            "group": "apps",
            "kind": "Deployment",
            "name": "nativelink-worker",
            "namespace": "nativelink",
            "jsonPointers": ["/spec/replicas"],
        }
    ]


def test_rendered_children_survive_parent_prune_and_delete(rendered):
    children = [doc["metadata"] for doc in rendered if doc["kind"] == "Application"]
    assert children
    for child in children:
        assert (
            child.get("annotations", {}).get("argocd.argoproj.io/sync-options")
            == "Prune=false,Delete=false"
        ), child["name"]


def test_rendered_priority_class_survives_parent_prune_and_delete(rendered):
    # Admission refuses a new pod whose PriorityClass is missing.
    classes = [d["metadata"] for d in rendered if d["kind"] == "PriorityClass"]
    assert len(classes) == 5
    assert {metadata["name"] for metadata in classes} == {
        "factory-platform",
        "factory-control",
        "workload-standard",
        "factory-delivery",
        "factory-elastic",
    }
    for metadata in classes:
        assert (
            metadata["annotations"]["argocd.argoproj.io/sync-options"]
            == "Prune=false,Delete=false"
        )
        assert metadata["annotations"]["argocd.argoproj.io/sync-wave"] == "-10"


def test_only_the_factory_chart_writes_the_factory_namespace(rendered):
    # The factory chart renders this Namespace with the label that admits its
    # pods to the ATE API. A sync of a second writer removes the label.
    assert [
        doc["metadata"]["name"]
        for doc in rendered
        if doc["kind"] == "Application"
        and doc["spec"]["destination"].get("namespace") == "factory"
        and "managedNamespaceMetadata" in doc["spec"].get("syncPolicy", {})
    ] == []


def test_healer_application_is_unenrolled_before_activation():
    argocd = Path(__file__).parent / "home-cluster/platform/argocd"
    resources = yaml.safe_load((argocd / "kustomization.yaml").read_text())["resources"]
    assert Path("healer/deploy/application.yaml") not in map(Path, resources)
