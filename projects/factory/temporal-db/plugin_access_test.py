import os
from pathlib import Path
import subprocess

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


def test_rendered_plugin_permissions():
    objects = render("resources")
    binding = objects["RoleBinding", "barman-cloud-reconcile"]
    role = objects["Role", "barman-cloud-reconcile"]
    assert (
        role["metadata"]["namespace"]
        == binding["metadata"]["namespace"]
        == "temporal-db"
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
            "resourceNames": ["temporal-db-barman-cloud"],
            "verbs": ["patch"],
        },
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["temporal-db-s3"],
            "verbs": ["get", "list", "watch"],
        },
    ]
    rules = objects["Role", "temporal-db-setup"]["rules"]
    assert [r for r in rules if "objectstores" in r["resources"]] == [
        {
            "apiGroups": ["barmancloud.cnpg.io"],
            "resources": ["objectstores"],
            "resourceNames": ["temporal-db-backups"],
            "verbs": ["create", "patch"],
        }
    ]


def test_argo_cd_compares_no_job():
    """A Job with a new pod template would stop its comparison, and every sync."""
    jobs = {
        name: job["metadata"]["annotations"]
        for (kind, name), job in render("resources").items()
        if kind == "Job"
    }
    # The init Job runs after its Role and script (wave -2), before the Cluster (0).
    assert jobs == {
        "temporal-db-init": {
            "argocd.argoproj.io/hook": "Sync",
            "argocd.argoproj.io/hook-delete-policy": "BeforeHookCreation",
            "argocd.argoproj.io/sync-wave": "-1",
        },
        "temporal-db-setup": {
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
    assert deadlines == {"temporal-db-init": 1800, "temporal-db-setup": 1800}
