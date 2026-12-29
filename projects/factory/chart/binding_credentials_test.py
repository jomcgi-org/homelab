"""Credential boundaries in Factory v2 workers and factory-run (FACT-1, FACT-2)."""

import os
from pathlib import Path

import pytest

from projects.factory.chart.render_helper import render


@pytest.fixture(scope="module")
def rendered():
    chart = Path(__file__).resolve().parent
    return render(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "factory",
            str(chart),
            "-n",
            "factory",
            "-f",
            os.environ.get("DEPLOY_VALUES", chart.parent / "deploy/values.yaml"),
            "--set",
            "clusterDomain=example.test",
            "--set",
            "factoryRun.enabled=true",
            "--set",
            "factoryRun.callers.coders={homelab}",
            "--set",
            "factoryRun.callers.reviewers={homelab}",
            "--set",
            "factoryRun.callers.planner=true",
        ]
    )


# invariant: FACT-1
def test_v2_runners_never_mount_provider_or_github_secrets(rendered):
    runners = [
        d
        for d in rendered
        if d["kind"] == "Deployment"
        and d["metadata"]
        .get("labels", {})
        .get("factory.jomcgi.dev/v2-role", "")
        .endswith("-runner")
    ]
    assert {d["metadata"]["name"] for d in runners} == {
        "author-runner",
        "reviewer-runner",
        "intsec-runner",
    }
    for dep in runners:
        spec = dep["spec"]["template"]["spec"]
        assert spec["automountServiceAccountToken"] is False
        for c in spec["containers"]:
            assert "envFrom" not in c
            assert all(
                "secretKeyRef" not in e.get("valueFrom", {}) for e in c.get("env", [])
            )
        assert not [v for v in spec.get("volumes", []) if "secret" in v]


# invariant: FACT-2
def test_v2_workers_disable_default_service_account_token_automount(rendered):
    accounts = {
        (d["metadata"]["namespace"], d["metadata"]["name"]): d
        for d in rendered
        if d["kind"] == "ServiceAccount"
    }
    workers = [
        d
        for d in rendered
        if d["kind"] == "Deployment"
        and d["metadata"].get("labels", {}).get("app.kubernetes.io/name")
        == "factory-v2-worker"
    ]
    assert len(workers) == 6
    for dep in workers:
        ns = dep["metadata"]["namespace"]
        pod = dep["spec"]["template"]["spec"]
        sa = accounts[(ns, pod["serviceAccountName"])]
        assert sa.get("automountServiceAccountToken") is False
        assert pod.get("automountServiceAccountToken") is False


def test_factory_run_uses_actor_jwt_p384_cert_and_no_secret_env(rendered):
    (dep,) = [
        d
        for d in rendered
        if d["kind"] == "Deployment" and d["metadata"]["name"] == "factory-run"
    ]
    spec = dep["spec"]["template"]["spec"]
    # The API token is for the TokenReview of /eval callers, and grants nothing else.
    assert spec["automountServiceAccountToken"] is True
    subject = {
        "kind": "ServiceAccount",
        "name": "factory-run",
        "namespace": dep["metadata"]["namespace"],
    }
    assert [
        (d["kind"], d["roleRef"]["kind"], d["roleRef"]["name"])
        for d in rendered
        if d["kind"] in ("RoleBinding", "ClusterRoleBinding")
        and subject in d.get("subjects", [])
    ] == [("ClusterRoleBinding", "ClusterRole", "factory-run-tokenreview")]
    (container,) = spec["containers"]
    assert "envFrom" not in container
    assert all("secretKeyRef" not in e.get("valueFrom", {}) for e in container["env"])
    vols = {v["name"]: v for v in spec["volumes"]}
    assert (
        vols["router-cert"]["projected"]["sources"][0]["podCertificate"]["keyType"]
        == "ECDSAP384"
    )
    # Zero kagent CRs remain anywhere in the rendered chart.
    assert not [d for d in rendered if "kagent.dev" in d.get("apiVersion", "")]
