import os
from pathlib import Path
import subprocess

import pytest
import yaml


def render(directory):
    rendered = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            Path(__file__).parent / directory,
        ]
    )
    return {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered)}


@pytest.mark.parametrize(
    "directory,namespace,cluster,secret,writer",
    [
        ("resources", "factory-db", "factory-db", "factory-db-s3", "factory-db-setup"),
        ("drill", "factory-db-drill", "scratch", "factory-db-recovery-s3", "restore"),
    ],
)
def test_rendered_plugin_permissions(directory, namespace, cluster, secret, writer):
    objects = render(directory)
    binding = objects["RoleBinding", "barman-cloud-reconcile"]
    role = objects["Role", "barman-cloud-reconcile"]
    assert (
        role["metadata"]["namespace"] == binding["metadata"]["namespace"] == namespace
    )
    assert binding["subjects"] == [
        {
            "kind": "ServiceAccount",
            "name": "plugin-barman-cloud",
            "namespace": "cnpg-system",
        }
    ]
    assert binding["roleRef"] == {
        "apiGroup": "rbac.authorization.k8s.io",
        "kind": "Role",
        "name": role["metadata"]["name"],
    }
    assert role["rules"] == [
        {
            "apiGroups": ["rbac.authorization.k8s.io"],
            "resources": ["roles", "rolebindings"],
            "verbs": ["create"],
        },
        {
            "apiGroups": ["rbac.authorization.k8s.io"],
            "resources": ["roles", "rolebindings"],
            "resourceNames": [cluster + "-barman-cloud"],
            "verbs": ["patch"],
        },
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [secret],
            "verbs": ["get", "list", "watch"],
        },
    ]
    # The apiserver checks create on the named apply request when no store exists.
    rules = objects["Role", writer]["rules"]
    assert [r for r in rules if "objectstores" in r["resources"]] == [
        {
            "apiGroups": ["barmancloud.cnpg.io"],
            "resources": ["objectstores"],
            "resourceNames": ["factory-db-backups"],
            "verbs": ["create", "patch"],
        }
    ]


def test_first_drill_store_is_authorized():
    objects = render("drill")
    job = objects["CronJob", "factory-db-restore"]
    pod = job["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    volume = next(v for v in pod["volumes"] if v["name"] == "config")
    files = objects["ConfigMap", volume["configMap"]["name"]]["data"]
    store = yaml.safe_load(files["store.yaml"])
    recovery = yaml.safe_load(files["recovery.yaml"])
    (source,) = recovery["spec"]["externalClusters"]
    assert recovery["spec"]["bootstrap"]["recovery"]["source"] == source["name"]
    assert (
        source["plugin"]["parameters"]["barmanObjectName"] == store["metadata"]["name"]
    )
    ns = job["metadata"]["namespace"]
    assert store["metadata"]["namespace"] == recovery["metadata"]["namespace"] == ns
    binding = objects["RoleBinding", "restore"]
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": pod["serviceAccountName"], "namespace": ns}
    ]
    role = objects[binding["roleRef"]["kind"], binding["roleRef"]["name"]]
    (rule,) = [
        rule
        for rule in role["rules"]
        if rule["apiGroups"] == ["barmancloud.cnpg.io"]
        and rule["resources"] == ["objectstores"]
    ]
    assert rule["resourceNames"] == [store["metadata"]["name"]]
    assert set(rule["verbs"]) == {"create", "patch"}


def test_argo_cd_compares_no_job():
    """A Job with a new pod template would stop its comparison, and every sync."""
    jobs = {
        name: job["metadata"]["annotations"]
        for (kind, name), job in render("resources").items()
        if kind == "Job"
    }
    # The init Job runs after its Role and script (wave -2), before the Cluster (0).
    assert jobs == {
        "factory-db-init": {
            "argocd.argoproj.io/hook": "Sync",
            "argocd.argoproj.io/hook-delete-policy": "BeforeHookCreation",
            "argocd.argoproj.io/sync-wave": "-1",
        },
        "factory-db-setup": {
            "argocd.argoproj.io/hook": "PostSync",
            "argocd.argoproj.io/hook-delete-policy": "BeforeHookCreation",
        },
    }


def test_a_job_that_cannot_start_ends_the_sync():
    """A sync waits for its hook Jobs, and Argo CD applies no later commit."""
    deadlines = {
        name: job["spec"].get("activeDeadlineSeconds")
        for (kind, name), job in render("resources").items()
        if kind == "Job"
    }
    # The script waits up to 15 minutes, so that it can name what is missing.
    assert deadlines == {"factory-db-init": 1800, "factory-db-setup": 1800}
