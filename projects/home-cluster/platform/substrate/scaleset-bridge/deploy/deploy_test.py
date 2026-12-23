# invariant: PLAT-1
# invariant: PLAT-11
"""Validate the ate-ci-runner ArgoCD Application, values, and 1Password binding."""

from __future__ import annotations

import os
import re
import subprocess
from pathlib import Path

import yaml

_HERE = Path(__file__).resolve().parent


def _one(docs: list[dict], kind: str, name: str) -> dict:
    (found,) = [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == name]
    return found


def test_application_pins_public_ate_ci_runner_oci_chart() -> None:
    app = yaml.safe_load((_HERE / "application.yaml").read_text())
    assert app["kind"] == "Application"
    assert app["metadata"]["name"] == "bazel-scaleset"
    assert (
        app["metadata"]["annotations"]["argocd.argoproj.io/compare-options"]
        == "ServerSideDiff=true"
    )
    assert app["spec"]["destination"]["namespace"] == "ate-system"

    chart_src = app["spec"]["sources"][0]
    assert chart_src["repoURL"] == "ghcr.io/jomcgi-org/charts"
    assert chart_src["chart"] == "ate-ci-runner"
    assert re.fullmatch(r"\d+\.\d+\.\d+", chart_src["targetRevision"]), (
        f"chart targetRevision must be exact semver, got {chart_src['targetRevision']!r}"
    )
    assert chart_src["helm"]["releaseName"] == "bazel-scaleset"
    assert chart_src["helm"]["ignoreMissingValueFiles"] is False

    paths = [s["path"] for s in app["spec"]["sources"] if "path" in s]
    assert paths == [
        "projects/home-cluster/platform/substrate/scaleset-bridge/deploy/onepassword"
    ]


def test_values_preserve_spiffe_identity_egress_and_seed_refresh() -> None:
    values = yaml.safe_load((_HERE / "values.yaml").read_text())

    # Preserve SPIFFE ID admitted by atenet-router and bazel-rbe AccessPolicy.
    assert values["serviceAccount"] == {
        "create": True,
        "name": "bazel-scaleset-bridge",
    }

    assert values["provider"]["type"] == "github"
    assert values["provider"]["existingSecret"] == "bazel-runners-github-app"
    assert values["provider"]["github"]["registrationUrl"] == (
        "https://github.com/jomcgi-org/homelab"
    )
    assert values["provider"]["github"]["scaleSetName"] == "homelab-bazel-fork"

    assert values["runners"]["cpu"] == "4"
    assert values["runners"]["memory"] == "8Gi"
    assert values["runners"]["max"] == 2
    assert values["runners"]["perWorker"] == 1

    assert values["substrate"]["atespace"] == "bazel-rbe"
    assert values["substrate"]["tagPrefix"] == "bazel-rbe-t-"
    assert values["substrate"]["dispatchMode"] == "dispatch"
    assert values["substrate"]["clusterDomain"] == "cluster.local"
    assert values["workerPool"]["enabled"] is False
    assert values["workerPool"]["protectBusyPods"] is True
    assert values["workerPool"]["namespace"] == "substrate-bazel-rbe"
    assert values["workerPool"]["name"] == "bazel-rbe"
    assert values["hpa"]["enabled"] is False

    assert values["seedRefresh"]["enabled"] is True
    assert values["seedRefresh"]["serviceAccountName"] == "ate-client"
    assert values["seedRefresh"]["imageRepo"] == "jomcgi-org/homelab/bazel-seed"
    assert values["seedRefresh"]["goldenTemplatePrefix"] == "bazel-rbe-gs-"
    assert values["seedRefresh"]["registryPullSecret"] == "ghcr-imagepull-secret"

    assert values["tagRefresh"]["enabled"] is True
    assert values["tagRefresh"]["schedule"] == "*/30 * * * *"
    assert values["tagRefresh"]["serviceAccountName"] == "ate-client"
    assert values["tagRefresh"]["tagPrefix"] == "bazel-rbe-t-"
    assert values["tagRefresh"]["rbe"]["endpoint"] == (
        "grpc://nativelink-trusted.nativelink.svc:50052"
    )
    preflight = values["tagRefresh"]["preflight"]
    assert preflight["prometheusUrl"] == "http://prometheus.prometheus.svc:9090"
    checks = {c["name"]: c for c in preflight["checks"]}
    assert set(checks) == {
        "ate-free-bytes",
        "node-root-free-ratio",
        "node-io-headroom",
        "idle-runner-pool",
    }
    assert checks["ate-free-bytes"]["minValue"] >= 32 * 1024**3
    assert checks["node-root-free-ratio"]["minValue"] >= 0.25
    assert "/dev/nvme0n1p2" in checks["node-root-free-ratio"]["query"]
    assert checks["node-io-headroom"]["minValue"] >= 0.70
    assert checks["idle-runner-pool"]["minValue"] >= 1
    assert "kube_pod_status_phase" in checks["idle-runner-pool"]["query"]
    assert values["rbe"]["endpoint"] == "grpc://nativelink.nativelink.svc:50051"

    assert values["networkPolicy"]["mode"] == "cilium"
    assert values["networkPolicy"]["allowSubstrateApiIngress"] is True
    assert (
        "prometheus.prometheus.svc*"
        in (values["networkPolicy"]["cilium"]["tagRefreshDnsPatterns"])
    )


def test_onepassword_item_is_admitted_for_ate_system() -> None:
    out = subprocess.check_output(
        [
            os.environ["HELM_BIN"],
            "template",
            "bazel-scaleset-onepassword",
            str(_HERE / "onepassword"),
            "--namespace",
            "ate-system",
        ],
        text=True,
    )
    docs = [d for d in yaml.safe_load_all(out) if d]
    item = _one(docs, "OnePasswordItem", "bazel-runners-github-app")
    assert item["metadata"]["namespace"] == "ate-system"

    admission_docs = [
        d
        for d in yaml.safe_load_all(
            Path(os.environ["ONEPASSWORD_ADMISSION"]).read_text()
        )
        if d
    ]
    allow_cm = _one(admission_docs, "ConfigMap", "onepassword-allowed-items")
    allowed = [
        line.strip()
        for line in allow_cm["data"]["ate-system"].splitlines()
        if line.strip()
    ]
    assert item["spec"]["itemPath"] in allowed
