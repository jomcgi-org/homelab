"""The drill of temporal-db is the drill of factory-db with other names.

//projects/factory/db tests the shared script and permissions. These tests check
that the overlay replaces every name, and that its two copied manifests change
with those of factory-db.
"""

import os
from pathlib import Path
import subprocess

import pytest
import yaml

HERE = Path(__file__).parent
NAMESPACE = "temporal-db-drill"
SECRET = "temporal-db-recovery-s3"
STORE = "temporal-db-backups"


@pytest.fixture(scope="module")
def objects():
    rendered = subprocess.check_output(
        [os.environ.get("KUSTOMIZE_BIN", "kustomize"), "build", HERE / "drill"],
        text=True,
    )
    assert "factory" not in rendered.replace("priorityClassName: factory-elastic", "")
    docs = list(yaml.safe_load_all(rendered))
    assert {doc["metadata"]["namespace"] for doc in docs} == {NAMESPACE}
    return {(doc["kind"], doc["metadata"]["name"]): doc for doc in docs}


@pytest.fixture(scope="module")
def pod(objects):
    job = objects["CronJob", "temporal-db-restore"]["spec"]["jobTemplate"]["spec"]
    return job["template"]["spec"]


def test_the_drill_restores_the_archive_of_the_database(objects, pod):
    database, *others = yaml.safe_load_all(
        (HERE / "resources/cluster.yaml").read_text()
    )
    (config,) = [v["configMap"]["name"] for v in pod["volumes"] if "configMap" in v]
    files = objects["ConfigMap", config]["data"]
    assert files.keys() == {"drill.sh", "recovery.yaml", "store.yaml"}
    recovery = yaml.safe_load(files["recovery.yaml"])
    assert (
        pod["priorityClassName"]
        == recovery["spec"]["priorityClassName"]
        == "factory-elastic"
    )
    assert recovery["metadata"] == {"name": "scratch", "namespace": NAMESPACE}
    assert recovery["spec"]["imageName"] == database["spec"]["imageName"]
    (archive,) = database["spec"]["plugins"]
    (source,) = recovery["spec"]["externalClusters"]
    assert source["plugin"] == {
        "name": archive["name"],
        "parameters": archive["parameters"],
    }
    assert recovery["spec"]["bootstrap"] == {
        "recovery": {
            "source": source["name"],
            "recoveryTarget": {"targetTime": "@TARGET@"},
        }
    }
    store = yaml.safe_load(files["store.yaml"])
    assert store["metadata"] == {"name": STORE, "namespace": NAMESPACE}
    credentials = store["spec"]["configuration"]["s3Credentials"]
    assert {ref["name"] for ref in credentials.values()} == {SECRET}

    env = {e["name"]: e for e in pod["containers"][0]["env"]}
    tables = [table.split(":")[0] for table in env["TABLES"]["value"].split()]
    assert tables == [
        database["spec"]["bootstrap"]["initdb"]["database"],
        *(doc["spec"]["name"] for doc in others if doc["kind"] == "Database"),
    ]
    assert env["BUCKET"]["valueFrom"]["secretKeyRef"]["name"] == SECRET


@pytest.mark.parametrize("name", ["recovery.yaml", "store.yaml"])
def test_the_copied_manifests_follow_the_base(name):
    """Kustomize cannot patch a file in a ConfigMap, so the overlay holds copies."""
    base = (HERE.parent / "db/drill" / name).read_text()
    copy = (HERE / "drill" / name).read_text()
    lines, expected = (
        [line for line in text.splitlines() if "imageName:" not in line]
        for text in (copy, base.replace("factory-db", "temporal-db"))
    )
    assert lines == expected


def test_each_role_names_the_objects_of_this_drill(objects):
    assert ("Secret", SECRET) in objects
    granted = {
        (name, resource): names
        for (kind, name), role in objects.items()
        if kind == "Role"
        for rule in role["rules"]
        if (names := rule.get("resourceNames"))
        for resource in rule["resources"]
    }
    assert granted["garage-init", "secrets"] == [SECRET]
    assert granted["barman-cloud-reconcile", "secrets"] == [SECRET]
    assert granted["restore", "objectstores"] == [STORE]
    (subject,) = objects["RoleBinding", "restore"]["subjects"]
    assert subject["namespace"] == NAMESPACE


def test_the_application_deploys_the_drill():
    app = yaml.safe_load((HERE / "application-drill.yaml").read_text())
    assert app["metadata"]["name"] == NAMESPACE
    assert app["spec"]["destination"]["namespace"] == NAMESPACE
    assert app["spec"]["source"]["path"] == "projects/factory/temporal-db/drill"
