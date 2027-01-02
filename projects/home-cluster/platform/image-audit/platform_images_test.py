# invariant: PLAT-11
# check_image_digests is a sibling source of this test target.
# gazelle:ignore check_image_digests,check_image_digests.violations
"""Audit the images of each Application in the platform kustomization."""

import os
import subprocess
from pathlib import Path

import pytest
import yaml

from check_image_digests import images, violations

HERE = Path(__file__).absolute().parents[1]
ROOT = HERE.parents[2]
PIN = "@sha256:" + "a" * 64

# Applications that render a chart from this repository.
CHARTS = [
    "argocd",
    "authentik",
    "backup-mirror",
    "cert-manager",
    "edge",
    "kargo",
    "onepassword",
    "otel-collector",
    "renovate",
]

# Applications whose Kustomize manifests hold workloads.
KUSTOMIZE_APPLICATIONS = [
    "authentik",
    "cfgate",
    "cloudnative-pg",
    "external-secrets",
    "factory-edge",
    "../../factory/db",
    "../../factory/temporal-db",
    "garage",
    "grafana",
    "../../grimoire/data",
    "../../hindsight",
    "../../hindsight-discord",
    "../../home-assistant",
    "../../home-manager/data",
    "nativelink",
    "prometheus",
    "substrate",
    "t3",
]

# Charts that this repository publishes, by the entry that deploys them.
PUBLISHED_CHARTS = {
    "../../bosun/deploy": "../../bosun/chart",
    "../../live-app/deploy": "../../live-app/chart",
    "prometheus": "prometheus/resources/alert-relay/chart",
    "substrate": "substrate/egress-scan/chart",
    "t3-ate/deploy": "t3-ate/chart",
}

# Another check reads these images.
CHECKED_ELSEWHERE = {
    "../../factory/deploy": "//projects/factory/chart:package_test",
    "barman-cloud": "//projects/home-cluster/platform/barman-cloud:render_test",
    "cilium": "check-images.sh, when CI mirrors the chart",
    "prometheus-adapter": "//projects/home-cluster/platform/prometheus-adapter:adapter_test",
    "substrate/scaleset-bridge/deploy": "the publisher of the registry chart",
}

# Entries that run nothing themselves.
NO_WORKLOADS = {
    "../../factory/buckets",
    "edge-admission",
    "edge-tunnel",
    "kube-access",
    "kube-system-defaults",
    "network-policy",
    "pod-host-access",
    "runtimeclasses",
}


def helm_template(*arguments, **options):
    helm = os.environ.get("HELM_BIN")
    command = [str(Path(helm).absolute()) if helm else "helm", "template", *arguments]
    rendered = subprocess.check_output(command, text=True, **options)
    return [doc for doc in yaml.safe_load_all(rendered) if doc]


def workload_images(docs):
    return [image for doc in docs for image in images(doc.get("spec", {}))]


def all_violations(docs):
    return [msg for doc in docs for msg in violations(doc)]


def test_every_platform_application_is_audited():
    kustomization = yaml.safe_load((HERE / "kustomization.yaml").read_text())
    entries = {
        os.path.normpath(entry)
        for entry in kustomization["resources"]
        if not entry.endswith(".yaml")
    }
    listed = {*CHARTS, *KUSTOMIZE_APPLICATIONS, *PUBLISHED_CHARTS}
    listed |= {*CHECKED_ELSEWHERE, *NO_WORKLOADS}
    # The content rules check the application charts (PLAT-13).
    applications = {
        entry
        for entry in entries - listed
        if entry.startswith("../../") and entry.endswith("/deploy")
    }
    assert entries - applications == listed


@pytest.mark.parametrize("component", CHARTS)
def test_factory_platform_images(component):
    spec = yaml.safe_load((HERE / component / "application.yaml").read_text())["spec"]
    sources = spec.get("sources") or [spec["source"]]
    chart = next(
        source for source in sources if (ROOT / source["path"] / "Chart.yaml").exists()
    )
    helm = chart.get("helm", {})
    # Argo CD must not skip a values file that this render needs.
    assert not helm.get("ignoreMissingValueFiles")
    arguments = [helm.get("releaseName", component), "."]
    arguments += ["-n", spec["destination"]["namespace"]]
    for values in helm.get("valueFiles", []):
        arguments += ["-f", values]
    docs = helm_template(*arguments, cwd=ROOT / chart["path"])
    # Kargo installs only its CRDs until HOME-116 needs a controller.
    assert workload_images(docs) or component == "kargo", "no workload"
    assert not (missing := all_violations(docs)), missing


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
    assert workload_images(docs), "no workload"
    assert not (missing := all_violations(docs)), missing


def with_digests(values):
    """Fill the empty digests, as CI does for each image that it builds."""
    if not isinstance(values, dict):
        return values
    return {
        key: "sha256:" + "0" * 64
        if key == "digest" and not value
        else with_digests(value)
        for key, value in values.items()
    }


@pytest.mark.parametrize("path", PUBLISHED_CHARTS.values())
def test_published_chart_images(path):
    chart = HERE / path
    values = with_digests(yaml.safe_load((chart / "values.yaml").read_text()))
    docs = helm_template(
        "audit", ".", "-f", "-", cwd=chart, input=yaml.safe_dump(values)
    )
    assert workload_images(docs), "no workload"
    assert not (missing := all_violations(docs)), missing


@pytest.mark.parametrize(
    "manifest",
    [
        "../../factory/db/resources/cluster.yaml",
        "../../grimoire/data/resources/database.yaml",
        "../../home-manager/data/resources/database.yaml",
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
                "imageName": "postgres" + PIN,
                "postgresql": {"extensions": [{"name": "vector", "image": image}]},
            },
        }
    assert list(violations(doc)) == ["/: example:v1"]


PINNED = {"image": "envoy" + PIN}


@pytest.mark.parametrize("role", ["shutdownManager", "rateLimitDeployment"])
@pytest.mark.parametrize(
    ("container", "reported"),
    [(PINNED, None), ({"image": "envoy:v1"}, "envoy:v1"), ({}, "missing image")],
)
def test_envoy_gateway_role_needs_a_digest(role, container, reported):
    containers = {"shutdownManager": PINNED, "rateLimitDeployment": PINNED}
    containers[role] = container
    kubernetes = {
        "shutdownManager": containers["shutdownManager"],
        "rateLimitDeployment": {"container": containers["rateLimitDeployment"]},
    }
    config = {"kind": "EnvoyGateway", "provider": {"kubernetes": kubernetes}}
    doc = {
        "kind": "ConfigMap",
        "metadata": {"name": "config"},
        "data": {"envoy-gateway.yaml": yaml.safe_dump(config)},
    }
    expected = [f"/config: {role}: {reported}"] if reported else []
    assert list(violations(doc)) == expected


@pytest.mark.parametrize("workload", ["envoyDaemonSet", "envoyDeployment"])
@pytest.mark.parametrize(
    ("container", "expected"),
    [
        (PINNED, []),
        ({"image": "envoy:v1"}, ["/proxy: envoy:v1"]),
        ({}, ["/proxy: EnvoyProxy container: missing image"]),
    ],
)
def test_envoy_proxy_needs_a_digest(workload, container, expected):
    kubernetes = {workload: {"container": container}}
    doc = {
        "apiVersion": "gateway.envoyproxy.io/v1alpha1",
        "kind": "EnvoyProxy",
        "metadata": {"name": "proxy"},
        "spec": {"provider": {"type": "Kubernetes", "kubernetes": kubernetes}},
    }
    assert list(violations(doc)) == expected


@pytest.mark.parametrize(
    ("spec", "expected"),
    [
        ({"imageName": "postgres" + PIN}, []),
        ({"imageName": "postgres:16"}, ["/db: postgres:16"]),
        ({}, ["/db: missing spec.imageName"]),
    ],
)
def test_postgres_operand_needs_a_digest(spec, expected):
    doc = {
        "apiVersion": "postgresql.cnpg.io/v1",
        "kind": "Cluster",
        "metadata": {"name": "db"},
        "spec": spec,
    }
    assert list(violations(doc)) == expected


def test_postgres_bootstrap_image_needs_a_digest():
    # CloudNativePG runs this image as an init container of each instance.
    env = [{"name": "OPERATOR_IMAGE_NAME", "value": "cloudnative-pg:1.31.0"}]
    doc = {
        "kind": "Deployment",
        "metadata": {"name": "operator"},
        "spec": {"containers": [{"image": "cloudnative-pg" + PIN, "env": env}]},
    }
    assert list(violations(doc)) == ["/operator: cloudnative-pg:1.31.0"]


def test_image_field_of_a_custom_resource_needs_a_digest():
    # cfgate runs this image for the edge tunnel.
    doc = {
        "kind": "CloudflareTunnel",
        "metadata": {"name": "factory"},
        "spec": {"cloudflared": {"image": "cloudflared:v1"}},
    }
    assert list(violations(doc)) == ["/factory: cloudflared:v1"]
