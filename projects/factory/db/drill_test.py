from contextlib import suppress
from datetime import datetime, timedelta, timezone
import os
from pathlib import Path
import signal
import subprocess
import time

import pytest
import yaml

DRILL = Path(__file__).parent / "drill"
CRONJOB = yaml.safe_load((DRILL / "cronjob.yaml").read_text())
JOB = CRONJOB["spec"]["jobTemplate"]["spec"]
(CONTAINER,) = JOB["template"]["spec"]["containers"]
DELETE = (
    "delete cluster.postgresql.cnpg.io/scratch"
    " --ignore-not-found --cascade=foreground --timeout=5m"
)
# The table that must hold a row in each database.
ROWS = {
    "itsaplan": "user",
    "factory_hindsight": "memory_units",
    "factory_discord_hindsight": "memory_units",
}
# CNPG 1.31 phases, from api/v1/cluster_types.go.
STARTING = "Setting up primary"
HEALTHY = "Cluster in healthy state"
UNRECOVERABLE = "Cluster is unrecoverable and needs manual intervention"

KUBECTL = r"""#!/bin/sh
echo "$*" >> "$LOG"
case "$*" in *"$BROKEN"*) exit 1 ;; esac
case "$1" in
delete) [ ! -e "$CLUSTER" ] || exit "$CLEANUP" ;;
apply) cat > "$STORE" ;;
create) cat > "$CLUSTER" ;;
get)
	# One line for each poll. The last line repeats.
	phase=$(sed -n 1p "$PHASES")
	sed -i '1{$!d}' "$PHASES"
	[ "$phase" != error ] || exit 1
	echo "$phase"
	;;
exec)
	case "$*" in
	*pg_database*) printf 'itsaplan\nfactory_v2\n' ;;
	*" -d $EMPTY "*) echo f ;;
	*pg_dump*) exec sleep "$DUMP" ;;
	*) echo t ;;
	esac
	;;
logs) exit 1 ;;
esac
"""


def test_archive_recovery():
    spec = yaml.safe_load((DRILL / "recovery.yaml").read_text())["spec"]
    assert spec["instances"] == 1
    assert "backup" not in spec
    (source,) = spec["externalClusters"]
    assert spec["bootstrap"] == {
        "recovery": {
            "source": "factory-db-v1",
            "recoveryTarget": {"targetTime": "@TARGET@"},
        }
    }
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
    for rule in role["rules"]:
        # RBAC cannot limit a create by name.
        assert rule["verbs"] == ["create"] or rule["resourceNames"]
    granted = {
        (resource, name, verb)
        for rule in role["rules"]
        for resource in rule["resources"]
        for name in rule.get("resourceNames", [""])
        for verb in rule["verbs"]
    }
    assert granted >= {
        ("clusters", "", "create"),
        *(("clusters", "scratch", verb) for verb in ("get", "list", "watch", "delete")),
        ("pods", "scratch-1", "get"),
        ("pods/exec", "scratch-1", "create"),
        ("pods/log", "scratch-1", "get"),
    }
    assert binding["roleRef"]["name"] == role["metadata"]["name"]
    assert binding["subjects"] == [{"kind": "ServiceAccount", "name": "restore"}]


def drill_env(tmp_path, phases, empty="", cleanup=0, broken="nothing", dump=0):
    cli = tmp_path / "kubectl"
    cli.write_text(KUBECTL)
    cli.chmod(0o755)
    (tmp_path / "phases").write_text("\n".join(phases) + "\n")
    (tables,) = [e["value"] for e in CONTAINER["env"] if e["name"] == "TABLES"]
    return dict(
        os.environ,
        PATH=f"{tmp_path}:{os.environ['PATH']}",
        LOG=str(tmp_path / "calls"),
        BUCKET="example-bucket",
        ARCHIVE_SCHEME="scheme",
        TABLES=tables,
        STORE=str(tmp_path / "store"),
        CLUSTER=str(tmp_path / "cluster"),
        PHASES=str(tmp_path / "phases"),
        EMPTY=empty,
        CLEANUP=str(cleanup),
        BROKEN=broken,
        DUMP=str(dump),
    )


@pytest.mark.parametrize(
    "phases,empty,cleanup,success",
    [
        ([STARTING, "error", HEALTHY], "", 0, True),
        *(([HEALTHY], database, 0, False) for database in ROWS),
        ([HEALTHY], "", 1, False),
        ([STARTING, UNRECOVERABLE], "", 0, False),
        ([STARTING], "", 0, False),
    ],
    ids=["restored", *ROWS, "cleanup-failed", "restore-failed", "stuck"],
)
def test_drill(tmp_path, phases, empty, cleanup, success):
    started = datetime.now(timezone.utc).replace(microsecond=0)
    env = drill_env(tmp_path, phases, empty, cleanup)
    sleep = tmp_path / "sleep"
    sleep.write_text('#!/bin/sh\necho "$1" >> "$LOG.sleep"\n')
    sleep.chmod(0o755)
    proc = subprocess.run(
        ["sh", DRILL / "drill.sh"],
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert (proc.returncode == 0) == success
    assert (
        yaml.safe_load((tmp_path / "store").read_text())["spec"]["configuration"][
            "destinationPath"
        ]
        == "scheme://example-bucket/"
    )
    cluster = yaml.safe_load((tmp_path / "cluster").read_text())
    recovery = cluster["spec"]["bootstrap"]["recovery"]
    target = datetime.fromisoformat(recovery["recoveryTarget"]["targetTime"])
    age = started - target
    assert timedelta(hours=23, minutes=59) < age <= timedelta(hours=24)

    calls = (tmp_path / "calls").read_text().splitlines()
    verbs = [call.split()[0] for call in calls]
    polls = verbs.count("get")
    if phases == [STARTING]:
        # The seventh try can start 19 minutes into the Job, and it must give up
        # before the Job deadline deletes its log.
        waited = sum(map(int, (tmp_path / "calls.sleep").read_text().split()))
        assert 1500 <= waited <= JOB["activeDeadlineSeconds"] - 1500
    else:
        assert polls == len(phases)
    assert verbs[: 3 + polls] == ["delete", "apply", "create", *["get"] * polls]
    assert calls[0] == calls[-1] == DELETE
    checks = calls[3 + polls : -1]
    if empty:
        assert f" {empty} is empty" in proc.stderr
        assert len(checks) == 1 + list(ROWS).index(empty)
    elif phases[-1] == HEALTHY:
        exec_ = "exec scratch-1 -c postgres -- "
        for call, (database, table) in zip(checks, ROWS.items()):
            assert call.startswith(exec_ + "psql ")
            assert f" -d {database} " in call and f'FROM public."{table}"' in call
        assert checks[len(ROWS) + 1 :] == [
            f"{exec_}pg_dump -U postgres -d {database} -f /dev/null"
            for database in ("itsaplan", "factory_v2")
        ]
    else:
        assert f"phase '{phases[-1]}'" in proc.stderr
        assert checks == [
            "logs scratch-1 -c bootstrap-instance --previous --tail=50",
            "logs scratch-1 -c plugin-barman-cloud --tail=50",
        ]


@pytest.mark.parametrize(
    "step",
    ["delete", "apply", "create", " -d factory_hindsight ", "pg_database", "pg_dump"],
)
def test_drill_stops_at_a_failed_step(tmp_path, step):
    env = drill_env(tmp_path, [HEALTHY], broken=step)
    proc = subprocess.run(["sh", DRILL / "drill.sh"], env=env, timeout=60)
    assert proc.returncode
    # Only the cleanup may follow the failed step.
    calls = (tmp_path / "calls").read_text().splitlines()
    assert step in calls[-2:][0]


def test_retries_outlast_a_restart():
    """On 2026-12-20 CNPG started 5 minutes after the catch-up run did."""
    # Kubernetes waits 10 s before the first retry and doubles each later wait.
    backoff = sum(10 * 2**retry for retry in range(JOB["backoffLimit"]))
    assert 600 <= backoff <= JOB["activeDeadlineSeconds"] / 2


@pytest.mark.parametrize("phase,step", [(STARTING, "get"), (HEALTHY, "pg_dump")])
def test_deadline_cleans_up(tmp_path, phase, step):
    """The Job deadline sends TERM and allows 30 seconds before KILL."""
    # Only PID 1 gets TERM, so the drill must replace the container's shell.
    assert CONTAINER["command"][-1].endswith("\nexec sh /config/drill.sh\n")
    env = drill_env(tmp_path, [phase], dump=60)
    proc = subprocess.Popen(["sh", DRILL / "drill.sh"], env=env, start_new_session=True)
    calls = tmp_path / "calls"
    try:
        deadline = time.monotonic() + 20
        while not (calls.exists() and f"{step} " in calls.read_text()):
            assert time.monotonic() < deadline, f"the drill never reached {step}"
            time.sleep(0.05)
        proc.terminate()
        assert proc.wait(timeout=15) == 1
    finally:
        with suppress(ProcessLookupError):
            os.killpg(proc.pid, signal.SIGKILL)
    assert calls.read_text().splitlines()[-1] == DELETE
