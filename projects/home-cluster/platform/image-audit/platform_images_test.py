# invariant: PLAT-11
# check_image_digests is a sibling source of this test target.
# gazelle:ignore check_image_digests,check_image_digests.violations
"""Audit workloads rendered with the factory Applications' Helm values."""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

from check_image_digests import images, violations

HERE = Path(__file__).absolute().parents[1]
ROOT = HERE.parents[2]


@pytest.mark.parametrize(
    "component",
    [
        "argocd",
        "authentik",
        "backup-mirror",
        "cert-manager",
        "edge",
        "kargo",
        "onepassword",
        "otel-collector",
        "renovate",
    ],
)
def test_factory_platform_images(component):
    spec = yaml.safe_load((HERE / component / "application.yaml").read_text())["spec"]
    sources = spec.get("sources") or [spec["source"]]
    chart = next(
        source for source in sources if (ROOT / source["path"] / "Chart.yaml").exists()
    )
    helm = chart.get("helm", {})
    command = [
        str(Path(os.environ["HELM_BIN"]).absolute())
        if "HELM_BIN" in os.environ
        else "helm",
        "template",
        helm.get("releaseName", component),
        ".",
        "-n",
        spec["destination"]["namespace"],
    ]
    for values in helm.get("valueFiles", []):
        command.extend(["-f", values])
    rendered = subprocess.check_output(command, cwd=ROOT / chart["path"], text=True)
    missing = [
        msg for doc in yaml.safe_load_all(rendered) if doc for msg in violations(doc)
    ]
    assert not missing, missing


# Kustomize Applications whose manifests hold workloads. The remote charts
# (CloudNativePG, External Secrets, Cilium) cannot render without network;
# HOME-582 and HOME-583 move their render coverage to their vendoring.
KUSTOMIZE_APPLICATIONS = [
    "authentik",
    "cfgate",
    "../../factory/db",
    "garage",
    "grafana",
    "../../grimoire/data",
    "../../hindsight",
    "../../hindsight-discord",
    "../../home-assistant",
    "nativelink",
    "prometheus",
    "substrate",
    "t3",
]


@pytest.mark.parametrize("application", KUSTOMIZE_APPLICATIONS)
def test_factory_kustomize_images(application):
    path = HERE / application / "resources"
    rendered = subprocess.check_output(
        [
            str(Path(os.environ["KUSTOMIZE_BIN"]).absolute())
            if "KUSTOMIZE_BIN" in os.environ
            else "kustomize",
            "build",
            str(path),
        ],
        text=True,
    )
    docs = [doc for doc in yaml.safe_load_all(rendered) if doc]
    assert any(list(images(doc.get("spec", {}))) for doc in docs), "no workload"
    missing = [msg for doc in docs for msg in violations(doc)]
    assert not missing, missing


@pytest.mark.parametrize(
    "manifest",
    [
        "../../factory/db/resources/cluster.yaml",
        "../../grimoire/data/resources/database.yaml",
        "../../grimoire/deploy/recovery.yaml",
    ],
)
def test_postgres_operand_image(manifest):
    docs = list(yaml.safe_load_all((HERE / manifest).read_text()))
    assert any(doc and doc["kind"] == "Cluster" for doc in docs)
    assert not (missing := [msg for doc in docs if doc for msg in violations(doc)]), (
        missing
    )


def addon_pod(owner, *images, kind="ReplicaSet", namespace="kube-system"):
    return {
        "kind": "Pod",
        "metadata": {
            "name": owner + "-x7k2p",
            "namespace": namespace,
            "ownerReferences": [{"kind": kind, "name": owner}],
        },
        "spec": {"containers": [{"image": image} for image in images]},
    }


COREDNS = "rancher/mirrored-coredns-coredns:1.14.7"


@pytest.mark.parametrize(
    ("owner", "image"),
    [
        ("coredns-577d995dff", COREDNS),
        ("local-path-provisioner-686bc6dd9c", "rancher/local-path-provisioner:v0.0.37"),
        ("metrics-server-778c4649b4", "rancher/mirrored-metrics-server:v0.9.0"),
    ],
)
def test_k3s_addon_image_is_exempt(owner, image):
    pod = addon_pod(owner, image)
    assert not list(violations(pod))
    # The API server leaves the kind out of the items of a PodList.
    del pod["kind"]
    assert not list(violations({"kind": "PodList", "items": [pod]}))


@pytest.mark.parametrize(
    ("pod", "reported"),
    [
        (addon_pod("coredns-exporter-577d995dff", COREDNS), COREDNS),
        (addon_pod("coredns", COREDNS, kind="DaemonSet"), COREDNS),
        (addon_pod("coredns-577d995dff", COREDNS, namespace="default"), COREDNS),
        (addon_pod("coredns-577d995dff", COREDNS, "sidecar:v1"), "sidecar:v1"),
        (addon_pod("coredns-577d995dff", "other/coredns:v1"), "other/coredns:v1"),
        # k3s-config.yaml disables this add-on.
        (addon_pod("traefik-577d995dff", "traefik:v3"), "traefik:v3"),
    ],
    ids=["similar name", "kind", "namespace", "sidecar", "repository", "disabled"],
)
def test_other_images_in_kube_system_need_a_digest(pod, reported):
    meta = pod["metadata"]
    assert list(violations(pod)) == [f"{meta['namespace']}/{meta['name']}: {reported}"]


@pytest.mark.parametrize("kind", ["Pod", "Cluster"])
def test_tag_only_image_reference(kind):
    image = {"reference": "example:v1"}
    if kind == "Pod":
        doc = {"kind": kind, "spec": {"volumes": [{"name": "data", "image": image}]}}
    else:
        doc = {
            "apiVersion": "postgresql.cnpg.io/v1",
            "kind": kind,
            "spec": {
                "imageName": "postgres@sha256:" + "a" * 64,
                "postgresql": {"extensions": [{"name": "vector", "image": image}]},
            },
        }
    assert list(violations(doc)) == ["/: example:v1"]
