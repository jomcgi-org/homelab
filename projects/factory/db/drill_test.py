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
    assert "barmanObjectStore" not in source
    plugin = source["plugin"]
    assert plugin["name"] == "barman-cloud.cloudnative-pg.io"
    obj = yaml.safe_load((DRILL / "store.yaml").read_text())
    assert plugin["parameters"]["barmanObjectName"] == obj["metadata"]["name"]
    store = obj["spec"]["configuration"]
    assert source["name"] == plugin["parameters"]["serverName"] == "factory-db-v1"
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
        'case "$1" in apply) cat > "$STORE";; wait) exit "$WAIT";;'
        ' exec) echo "$RESULT";; esac\n'
    )
    cli.chmod(0o755)
    log = tmp_path / "calls"
    env = dict(
        os.environ,
        PATH=f"{tmp_path}:{os.environ['PATH']}",
        RESULT=result,
        WAIT=wait,
        LOG=str(log),
        BUCKET="example-bucket",
        ARCHIVE_SCHEME="scheme",
        STORE=str(tmp_path / "store"),
    )
    proc = subprocess.run(["sh", DRILL / "drill.sh"], env=env)
    assert (proc.returncode == 0) == success
    calls = log.read_text().splitlines()
    assert (
        yaml.safe_load((tmp_path / "store").read_text())["spec"]["configuration"][
            "destinationPath"
        ]
        == "scheme://example-bucket/"
    )
    assert calls[2] == f"create -f {DRILL / 'recovery.yaml'}"
    assert calls[-1].startswith("delete cluster.postgresql.cnpg.io/scratch ")
    if wait == "0":
        assert 'FROM public."user"' in calls[-2]
        assert "pg_last_xact_replay_timestamp()" in calls[-2]
        assert "interval '30 hours'" in calls[-2]
