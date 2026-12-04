import os
from pathlib import Path
import subprocess

import pytest
import yaml

DRILL = Path(__file__).parent / "drill"


def test_archive_recovery():
    spec = yaml.safe_load((DRILL / "recovery.yaml").read_text())["spec"]
    assert spec["instances"] == 1
    assert "backup" not in spec
    (source,) = spec["externalClusters"]
    assert spec["bootstrap"] == {"recovery": {"source": "factory-db-v1"}}
    store = source["barmanObjectStore"]
    assert source["name"] == store["serverName"] == "factory-db-v1"
    assert store["destinationPath"] == "@DESTINATION@"
    assert {s["name"] for s in store["s3Credentials"].values()} == {
        "factory-db-recovery-s3"
    }


def test_restore_role_scope():
    namespace = yaml.safe_load((DRILL / "kustomization.yaml").read_text())["namespace"]
    assert namespace == "factory-db-drill"
    docs = list(yaml.safe_load_all((DRILL / "access.yaml").read_text()))
    assert all(doc["kind"] not in {"ClusterRole", "ClusterRoleBinding"} for doc in docs)
    role, binding = [
        d
        for d in docs
        if d["metadata"]["name"] == "restore" and d["kind"] in {"Role", "RoleBinding"}
    ]
    for doc in (role, binding):
        assert doc["metadata"].get("namespace", namespace) == namespace
    assert binding["roleRef"]["name"] == role["metadata"]["name"]
    assert binding["subjects"] == [
        {"kind": "ServiceAccount", "name": "restore", "namespace": namespace}
    ]


@pytest.mark.parametrize(
    "result,wait,success", [("t", "0", True), ("f", "0", False), ("t", "1", False)]
)
def test_cleanup(tmp_path, result, wait, success):
    cli = tmp_path / "kubectl"
    cli.write_text(
        '#!/bin/sh\necho "$*" >> "$LOG"\n'
        'case "$1" in create) cat > "$MANIFEST";; wait) exit "$WAIT";;'
        ' exec) echo "$RESULT";; esac\n'
    )
    cli.chmod(0o755)
    log = tmp_path / "calls"
    manifest = tmp_path / "manifest"
    env = dict(
        os.environ,
        PATH=f"{tmp_path}:{os.environ['PATH']}",
        RESULT=result,
        WAIT=wait,
        LOG=str(log),
        MANIFEST=str(manifest),
        ARCHIVE_SCHEME="scheme",
        BUCKET="example-bucket",
    )
    proc = subprocess.run(["sh", DRILL / "drill.sh"], env=env)
    assert (proc.returncode == 0) == success
    calls = log.read_text().splitlines()
    assert calls[1] == "create -f -"
    store = yaml.safe_load(manifest.read_text())["spec"]["externalClusters"][0]
    assert store["barmanObjectStore"]["destinationPath"] == "scheme://example-bucket/"
    assert calls[-1].startswith("delete cluster.postgresql.cnpg.io/scratch ")
    if wait == "0":
        assert 'FROM public."user"' in calls[-2]
