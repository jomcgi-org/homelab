import os
from pathlib import Path
import subprocess

import pytest
import yaml


@pytest.mark.parametrize(
    "directory,namespace,cluster,secret,writer",
    [
        ("resources", "factory-db", "factory-db", "factory-db-s3", "factory-db-setup"),
        ("drill", "factory-db-drill", "scratch", "factory-db-recovery-s3", "restore"),
    ],
)
def test_rendered_plugin_permissions(directory, namespace, cluster, secret, writer):
    rendered = subprocess.check_output(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            Path(__file__).parent / directory,
        ]
    )
    objects = {
        (d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered)
    }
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
