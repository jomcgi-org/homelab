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
        "projects/home-cluster/platform/substrate/scaleset-bridge/deploy/onepassword",
        "projects/home-cluster/platform/substrate/scaleset-bridge/deploy/trigger",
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
    assert values["runners"]["memory"] == "10Gi"
    assert values["runners"]["max"] == 7
    assert values["runners"]["min"] == 4
    assert values["runners"]["perWorker"] == 1
    assert values["runners"]["warmWorkers"] == 4
    assert values["runners"]["extraEnv"] == {
        "NATIVELINK_ENDPOINT": "grpc://nativelink.nativelink.svc:50051",
    }

    assert values["substrate"]["atespace"] == "bazel-rbe"
    assert values["substrate"]["tagPrefix"] == "bazel-rbe-t-"
    assert "dispatchMode" not in values["substrate"]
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
    assert values["seedRefresh"]["warmEnv"] == {
        "BAZEL_WARM_WORKSPACE": "/ws",
        "BAZEL_INSTALL_BASE": "/bazel-install",
        "BAZEL_OUTPUT_USER_ROOT": "/bazel-out",
        "LANG": "C.UTF-8",
        "USER": "root",
    }

    assert values["tagRefresh"]["enabled"] is True
    assert values["tagRefresh"]["schedule"] == "*/15 * * * *"
    assert values["tagRefresh"]["serviceAccountName"] == "ate-client"
    assert values["tagRefresh"]["tagPrefix"] == "bazel-rbe-t-"
    assert values["tagRefresh"]["keepTags"] == 1
    assert values["tagRefresh"]["extraEnv"] == {
        "NATIVELINK_ENDPOINT": "grpc://nativelink-trusted.nativelink.svc:50052",
    }
    assert "rbe" not in values["tagRefresh"]
    assert values["tagRefresh"]["coldQueue"] == {
        "enabled": True,
        "maxIdleRunners": 5,
        "maxTagAge": "45m",
    }
    preflight = values["tagRefresh"]["preflight"]
    assert preflight["prometheusUrl"] == "http://prometheus.prometheus.svc:9090"
    checks = {c["name"]: c for c in preflight["checks"]}
    assert set(checks) == {
        "ate-free-bytes",
        "node-root-free-ratio",
        "node-io-headroom",
    }
    assert checks["ate-free-bytes"]["minValue"] >= 32 * 1024**3
    assert checks["node-root-free-ratio"]["minValue"] >= 0.25
    assert "/dev/nvme0n1p2" in checks["node-root-free-ratio"]["query"]
    assert checks["node-io-headroom"]["minValue"] >= 0.15
    assert "rbe" not in values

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


def test_refresh_trigger_renders_restricted_loopback_manifests() -> None:
    out = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            str(_HERE / "trigger"),
        ],
        text=True,
    )
    docs = [d for d in yaml.safe_load_all(out) if d]
    sts = _one(docs, "StatefulSet", "bazel-refresh-trigger")
    assert sts["metadata"]["namespace"] == "ate-system"
    assert sts["metadata"]["annotations"]["argocd.argoproj.io/sync-options"] == (
        "Replace=true,Force=true"
    )
    assert sts["spec"]["replicas"] == 1
    pod_spec = sts["spec"]["template"]["spec"]
    assert pod_spec["automountServiceAccountToken"] is False
    assert pod_spec["securityContext"]["runAsNonRoot"] is True
    assert pod_spec["securityContext"]["seccompProfile"]["type"] == "RuntimeDefault"
    (container,) = pod_spec["containers"]
    assert "@sha256:" in container["image"]
    for probe_name in ("readinessProbe", "livenessProbe"):
        cmd = container[probe_name]["exec"]["command"]
        assert cmd[0] == "wget", f"{probe_name} should use lightweight wget, got {cmd}"
    assert container["securityContext"]["allowPrivilegeEscalation"] is False
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["capabilities"]["drop"] == ["ALL"]

    role = _one(docs, "Role", "bazel-refresh-trigger")
    assert role["rules"] == [
        {
            "apiGroups": ["batch"],
            "resources": ["cronjobs"],
            "resourceNames": [
                "bazel-scaleset-ate-ci-runner-tag-refresh",
                "bazel-scaleset-ate-ci-runner-refresh",
            ],
            "verbs": ["get"],
        },
        {
            "apiGroups": ["batch"],
            "resources": ["jobs"],
            "verbs": ["list", "create"],
        },
    ]

    np = _one(docs, "CiliumNetworkPolicy", "bazel-refresh-trigger")
    assert np["spec"]["ingress"] == []
    assert np["spec"]["egress"] == [
        {
            "toEntities": ["kube-apiserver"],
            "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
        }
    ]


def test_refresh_trigger_logic_enforces_allowlist_and_single_flight() -> None:
    import importlib.util

    spec = importlib.util.spec_from_file_location(
        "bazel_refresh_trigger", _HERE / "trigger/trigger.py"
    )
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)

    class FakeKube:
        def __init__(self, active: int = 0) -> None:
            self.active = active
            self.created: list[dict] = []

        def list_jobs(self, component: str) -> dict:
            if self.active:
                return {
                    "items": [
                        {
                            "metadata": {"name": f"{component}-existing"},
                            "status": {"active": self.active},
                        }
                    ]
                }
            return {"items": []}

        def get_cronjob(self, name: str) -> dict:
            return {
                "metadata": {"name": name, "uid": "cj-uid-123"},
                "spec": {
                    "jobTemplate": {
                        "metadata": {
                            "labels": {"app.kubernetes.io/component": "tag-refresh"}
                        },
                        "spec": {
                            "backoffLimit": 0,
                            "template": {"spec": {"containers": []}},
                        },
                    }
                },
            }

        def create_job(self, job: dict) -> dict:
            self.created.append(job)
            return {"metadata": {"name": job["metadata"]["generateName"] + "abc"}}

    # Unknown path is rejected.
    code, body = mod.trigger_cronjob(FakeKube(), "/trigger/other")
    assert code == 404
    assert "unknown" in body["error"]

    # Active job returns 409 Conflict without creating a duplicate.
    busy = FakeKube(active=1)
    code, body = mod.trigger_cronjob(busy, "/trigger/tag-refresh")
    assert code == 409
    assert body["active_job"] == "tag-refresh-existing"
    assert busy.created == []

    # Idle CronJob creates a manual Job copying jobTemplate verbatim.
    idle = FakeKube(active=0)
    code, body = mod.trigger_cronjob(idle, "/trigger/tag-refresh")
    assert code == 201
    assert body["cronjob"] == "bazel-scaleset-ate-ci-runner-tag-refresh"
    assert body["job"] == "bazel-scaleset-ate-ci-runner-tag-refresh-manual-abc"
    assert len(idle.created) == 1
    meta = idle.created[0]["metadata"]
    assert meta["annotations"]["cronjob.kubernetes.io/instantiate"] == "manual"
    assert meta["ownerReferences"][0]["uid"] == "cj-uid-123"
