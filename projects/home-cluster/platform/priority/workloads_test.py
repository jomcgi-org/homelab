"""Every workload in the home cluster must have a known nonzero priority.

k3s installs its own add-ons outside this tree. Skip Helm test pods, which
Argo CD does not run. Check the inputs of registry-only charts separately.
"""

import os
from pathlib import Path
import subprocess

import pytest
import yaml


HERE = Path(__file__).absolute().parent
PLATFORM = HERE.parent
CLASSES = {
    doc["metadata"]["name"]
    for doc in yaml.safe_load_all((HERE / "priority-class.yaml").read_text())
    if doc["value"] > 0
} | {"system-cluster-critical", "system-node-critical"}

# Argo CD uses these local charts and their factory overrides.
LOCAL = {
    "argocd",
    "authentik",
    "backup-mirror",
    "cert-manager",
    "edge",
    "kargo",
    "onepassword",
    "otel-collector",
    "renovate",
}
RESOURCES = {
    "authentik",
    "barman-cloud",
    "cfgate",
    "cloudnative-pg",
    "external-secrets",
    "factory-edge",
    "garage",
    "grafana",
    "nativelink",
    "prometheus",
    "substrate",
    "t3",
    "../../factory/db",
    "../../factory/temporal-db",
    "../../grimoire/data",
    "../../hindsight",
    "../../hindsight-discord",
    "../../home-assistant",
    "../../home-manager/data",
    "../../session-mesh/deploy",
}
# Charts published by this repository. Render the source before CI packages it.
APPS = {
    "ate-ci-runner-docs",
    "bosun",
    "capacity-forecast",
    "clinical-calc",
    "factory",
    "factory-landing",
    "factory-public",
    "factory-storyboard",
    "grimoire/campaign",
    "grimoire/corpus",
    "hikes",
    "home-manager",
    "inference",
    "jomcgi-site",
    "live-app",
    "personal-mcp",
    "roam",
    "roam/broker",
    "scotland-connector",
    "stars-forecast",
}
PUBLISHED = {
    "argocd/healer",
    "prometheus/resources/alert-relay",
    "substrate/egress-scan",
    "t3-ate",
    "../../session-mesh/homelab/broker-meter",
} | {"../../" + app for app in APPS}


def test_all_platform_entries_accounted_for():
    resources = yaml.safe_load((PLATFORM / "kustomization.yaml").read_text())[
        "resources"
    ]
    entries = {os.path.normpath(entry) for entry in resources}
    # Require an explicit decision when a new Application joins the cluster.
    assert entries == LOCAL | RESOURCES | {f"../../{app}/deploy" for app in APPS} | {
        "t3-ate/deploy",
        "cilium",
        "prometheus-adapter",
        "substrate/scaleset-bridge/deploy",
        # These entries only define policy, routing, configuration or credentials.
        "apps-project.yaml",
        "priority/priority-class.yaml",
        "priority/session-mesh.yaml",
        "edge-admission",
        "edge-tunnel",
        "kube-access",
        "kube-system-defaults",
        "network-policy",
        "pod-host-access",
        "runtimeclasses",
        "../../factory/buckets",
    }


def pod_spec(doc):
    kind = doc["kind"]
    spec = doc.get("spec", {})
    if kind == "CronJob":
        return spec["jobTemplate"]["spec"]["template"]["spec"]
    if kind in {
        "Deployment",
        "DaemonSet",
        "StatefulSet",
        "ReplicaSet",
        "ReplicationController",
        "Job",
    }:
        return spec["template"]["spec"]
    if kind == "WorkerPool":
        return spec["template"]
    if kind == "Pod" or (
        kind == "Cluster" and doc["apiVersion"].startswith("postgresql.cnpg.io/")
    ):
        return spec
    if kind == "EnvoyProxy":
        provider = spec["provider"]["kubernetes"]
        return (provider.get("envoyDeployment") or provider["envoyDaemonSet"])["pod"]
    return None


# The six completed Jobs have immutable templates. The Envoy pre-install hook
# has no priority value in the upstream chart. Test CREATE admission for them
# against an API server in admission_test.go. Do not exempt future Job names.
ADMITTED_JOBS = {
    ("edge", "edge-gateway-helm-certgen"),
    ("ate-system", "code-runner-provision-1"),
    ("ate-system", "code-runner-provision-13"),
    ("ate-system", "code-runner-provision-14"),
    ("ate-system", "factory-v2-fork-provision-49"),
    ("ate-system", "gvisor-fork-conformance-9"),
    ("ate-system", "gvisor-fork-x5-6"),
}


def check_priorities(rendered, source):
    seen = []
    missing = []
    for doc in yaml.safe_load_all(rendered):
        if not doc:
            continue
        if doc["kind"] == "CloudflareTunnel":
            assert (
                doc["spec"]["cloudflared"]["podAnnotations"][
                    "factory.jomcgi.dev/priority-tier"
                ]
                == "factory-platform"
            )
            seen.append("factory-cloudflared")
            continue
        pod = pod_spec(doc)
        if pod is None:
            continue
        meta = doc["metadata"]
        name = meta["name"]
        seen.append(name)
        if (
            doc["kind"] == "Job"
            and (meta.get("namespace"), name) in ADMITTED_JOBS
            and "priorityClassName" not in pod
        ):
            continue
        if pod.get("priorityClassName") not in CLASSES:
            missing.append((doc["kind"], name, pod.get("priorityClassName")))
    assert seen or source == "kargo", source  # Kargo installs only CRDs.
    assert not missing, (source, missing)


@pytest.mark.parametrize(
    "source",
    sorted(
        {f"{entry}/resources" for entry in RESOURCES}
        | {"../../factory/db/drill", "../../factory/temporal-db/drill"}
    ),
)
def test_kustomize_workloads(source):
    rendered = subprocess.check_output(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", PLATFORM / source]
    )
    check_priorities(rendered, source)


@pytest.mark.parametrize(
    "source", ["factory/db/drill", "factory/temporal-db/drill", "grimoire/deploy"]
)
def test_recovery_clusters(source):
    # Restore scripts and one-shot changes install these Clusters on demand.
    recovery = PLATFORM.parents[1] / source / "recovery.yaml"
    assert (
        yaml.safe_load(recovery.read_text())["spec"]["priorityClassName"]
        == "factory-elastic"
    )


def with_digests(values):
    if not isinstance(values, dict):
        return values
    return {
        key: "sha256:" + "a" * 64
        if key == "digest" and not value
        else with_digests(value)
        for key, value in values.items()
    }


@pytest.mark.parametrize("source", sorted(LOCAL | PUBLISHED))
def test_helm_workloads(source):
    chart = PLATFORM / source / "chart"
    name = chart.parent.name
    namespace = name
    args = []
    if source in LOCAL:
        spec = yaml.safe_load((chart.parent / "application.yaml").read_text())["spec"]
        namespace = spec["destination"]["namespace"]
        sources = spec.get("sources") or [spec["source"]]
        helm = next(s for s in sources if s["path"].endswith("/chart"))["helm"]
        name = helm["releaseName"]
        for path in helm.get("valueFiles", []):
            args.extend(["-f", chart / path])
    elif name == "factory":
        args.extend(["-f", chart.parent / "deploy/values.yaml"])
    elif name == "scotland-connector":
        args.extend(["--set", "config.r2Endpoint=https://example.test"])
    elif name == "t3-ate":
        args.extend(["--set", "operatorPool.enabled=true"])
    elif name == "corpus":
        args.extend(["--set", "enabled=true"])
    values = with_digests(yaml.safe_load((chart / "values.yaml").read_text()))
    rendered = subprocess.check_output(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            name,
            chart,
            "-n",
            namespace,
            "--skip-tests",
            "-f",
            "-",
            *args,
        ],
        text=True,
        input=yaml.safe_dump(values),
    )
    check_priorities(rendered, source)


def test_registry_chart_priorities():
    # The Cilium agent, Envoy and operator keep their built-in system classes.
    spec = yaml.safe_load((PLATFORM / "cilium/application.yaml").read_text())["spec"]
    values = spec["sources"][0]["helm"]["valuesObject"]
    assert values["hubble"]["relay"]["priorityClassName"] == "factory-platform"
    assert values["certgen"]["priorityClassName"] == "factory-platform"
    adapter = yaml.safe_load((PLATFORM / "prometheus-adapter/values.yaml").read_text())
    assert adapter["priorityClassName"] == "system-cluster-critical"
    for name in ("values", "attest-remote-values", "factory-remote-values"):
        values = yaml.safe_load(
            (PLATFORM / f"substrate/scaleset-bridge/deploy/{name}.yaml").read_text()
        )
        assert values["priorityClassName"] == "factory-control"
        for job in ("seedRefresh", "tagRefresh"):
            if values[job]["enabled"]:
                assert values[job]["priorityClassName"] == "factory-control"
