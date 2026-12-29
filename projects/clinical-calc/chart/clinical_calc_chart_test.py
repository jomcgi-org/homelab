"""Render the deploy and check Jobs, their Secrets and their network boundary."""

import os
from pathlib import Path
import subprocess

import pytest
import yaml

DIGEST = "sha256:" + "0" * 64
CHART = Path(__file__).resolve().parent
HOST = "lacalc.jomcgi.app"
JOBS = ["clinical-calc-deploy", "clinical-calc-check"]


def render(*extra):
    return subprocess.run(
        [
            os.environ.get("HELM_BIN", "helm"),
            "template",
            "clinical-calc",
            str(CHART),
            "--namespace",
            "clinical-calc",
            "--set",
            f"image.digest={DIGEST}",
            *extra,
        ],
        capture_output=True,
        text=True,
    )


def docs(*extra):
    result = render(*extra)
    assert result.returncode == 0, result.stderr
    return {
        f"{doc['kind']}/{doc['metadata']['name']}": doc
        for doc in yaml.safe_load_all(result.stdout)
        if doc
    }


def container(job):
    [only] = job["spec"]["template"]["spec"]["containers"]
    return only


def chart_version():
    return yaml.safe_load((CHART / "Chart.yaml").read_text())["version"]


def test_the_chart_runs_no_pod_between_syncs():
    rendered = docs()
    assert sorted(rendered) == [
        "CiliumNetworkPolicy/clinical-calc-check",
        "CiliumNetworkPolicy/clinical-calc-deploy",
        "ConfigMap/clinical-calc-release",
        "Job/clinical-calc-check",
        "Job/clinical-calc-deploy",
        "LimitRange/clinical-calc",
        "OnePasswordItem/ghcr-imagepull-secret",
        "OnePasswordItem/jomcgi-app-cloudflare",
        "ResourceQuota/clinical-calc",
    ]


def test_deploy_job():
    job = docs()["Job/clinical-calc-deploy"]
    assert job["metadata"]["annotations"]["argocd.argoproj.io/hook"] == "Sync"
    assert job["spec"]["backoffLimit"] == 1
    wrangler = container(job)
    assert wrangler["name"] == "wrangler"
    assert wrangler["command"] == ["/bin/bash", "/app/site/run.sh"]
    assert "args" not in wrangler
    assert wrangler["env"] == [
        {"name": "HOME", "value": "/tmp"},
        *(
            {
                "name": name,
                "valueFrom": {
                    "secretKeyRef": {"name": "jomcgi-app-cloudflare", "key": key}
                },
            }
            for name, key in [
                ("CLOUDFLARE_API_TOKEN", "api-token"),
                ("CLOUDFLARE_ACCOUNT_ID", "account-id"),
            ]
        ),
        {
            "name": "RELEASE",
            "value": f"chart {chart_version()} image {'0' * 12}",
        },
    ]


def test_check_job_runs_after_the_deploy_without_a_credential():
    job = docs()["Job/clinical-calc-check"]
    annotations = job["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/hook"] == "PostSync"
    assert annotations["argocd.argoproj.io/sync-wave"] == "1"
    assert job["spec"]["backoffLimit"] == 1
    check = container(job)
    assert check["command"] == ["/app/projects/clinical-calc/check"]
    assert check["args"] == [f"https://{HOST}"]
    assert all("valueFrom" not in env for env in check["env"])


@pytest.mark.parametrize(
    "name, size", [("clinical-calc-deploy", "256Mi"), ("clinical-calc-check", "64Mi")]
)
def test_pod_security(name, size):
    pod = docs()[f"Job/{name}"]["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert pod["securityContext"] == {
        "runAsNonRoot": True,
        "runAsUser": 65532,
        "runAsGroup": 65532,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    [only] = pod["containers"]
    assert only["image"] == f"ghcr.io/jomcgi/homelab/projects/clinical-calc@{DIGEST}"
    assert only["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    assert only["volumeMounts"] == [{"name": "tmp", "mountPath": "/tmp"}]
    assert pod["volumes"] == [{"name": "tmp", "emptyDir": {"sizeLimit": size}}]


@pytest.mark.parametrize(
    "name, fqdn",
    [("clinical-calc-deploy", "api.cloudflare.com"), ("clinical-calc-check", HOST)],
)
def test_each_job_reaches_one_host(name, fqdn):
    policy = docs()[f"CiliumNetworkPolicy/{name}"]["spec"]
    assert policy["enableDefaultDeny"] == {"ingress": True, "egress": True}
    assert "ingress" not in policy
    assert policy["egress"] == [
        {
            "toFQDNs": [{"matchName": fqdn}],
            "toPorts": [{"ports": [{"port": "443", "protocol": "TCP"}]}],
        },
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "kube-system",
                        "k8s:k8s-app": "kube-dns",
                    }
                }
            ],
            "toPorts": [
                {
                    "ports": [{"port": "53", "protocol": "ANY"}],
                    "rules": {"dns": [{"matchName": fqdn}]},
                }
            ],
        },
    ]


def test_secrets_come_from_1password():
    rendered = docs()
    items = {
        name: (doc["type"], doc["spec"]["itemPath"].split("/"))
        for name, doc in rendered.items()
        if doc["kind"] == "OnePasswordItem"
    }
    assert items == {
        "OnePasswordItem/ghcr-imagepull-secret": (
            "kubernetes.io/dockerconfigjson",
            ["vaults", "k8s-homelab", "items", "ghcr-read-permissions"],
        ),
        "OnePasswordItem/jomcgi-app-cloudflare": (
            "Opaque",
            ["vaults", "k8s-homelab", "items", "jomcgi-app-cloudflare"],
        ),
    }


def test_each_release_changes_the_marker():
    # Argo CD does not diff hooks. This ConfigMap makes a new release a sync.
    marker = docs()["ConfigMap/clinical-calc-release"]
    assert "annotations" not in marker["metadata"]
    assert marker["data"] == {
        "chart": chart_version(),
        "host": HOST,
        "image": f"ghcr.io/jomcgi/homelab/projects/clinical-calc@{DIGEST}",
    }


def test_the_host_is_the_custom_domain_of_the_worker():
    wrangler = (CHART.parent / "wrangler.jsonc").read_text()
    assert f'"routes": [{{ "pattern": "{HOST}", "custom_domain": true }}]' in wrangler


@pytest.mark.parametrize(
    "extra, message",
    [
        (["--set", "image.digest="], "digest"),
        (
            ["--set", "workloads.clinical-calc-deploy.env[0].name=RELEASE"],
            "RELEASE comes from the chart",
        ),
        (
            ["--set", "workloads.clinical-calc-check.args[0]=https://example.com"],
            "come from host",
        ),
    ],
)
def test_refused_values(extra, message):
    result = render(*extra)
    assert result.returncode != 0
    assert message in result.stderr
