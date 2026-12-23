"""Check the volume backups: scoped Garage key, both policy ends, the mounts."""

import importlib.util
import json
import os
import random
import re
import subprocess
import tarfile
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]
HERE = Path(__file__).resolve().parent
NS = "k8s:io.kubernetes.pod.namespace"
SECRET = "home-assistant-backups-s3"
BUCKET = "home-assistant-backups"
BACKUP = {NS: "home-assistant", "app.kubernetes.io/name": "home-assistant-backup"}
GARAGE = {NS: "garage", "app.kubernetes.io/name": "garage"}


def read(path):
    return [doc for doc in yaml.safe_load_all(path.read_text()) if doc]


BACKUP_DOCS = read(HERE / "backup.yaml")
CRONJOBS = {
    doc["metadata"]["name"]: doc for doc in BACKUP_DOCS if doc["kind"] == "CronJob"
}
# Policies in this namespace have no metadata.namespace; kustomize sets it.
POLICIES = [
    {**doc, "metadata": {"namespace": "home-assistant", **doc["metadata"]}}
    for path in ("backup.yaml", "home-assistant.yaml", "zigbee2mqtt.yaml")
    for doc in read(HERE / path)
    if doc["kind"] == "CiliumNetworkPolicy"
] + read(ROOT / "home-cluster/platform/garage/resources/network-policy.yaml")


def selects(selector, labels, namespace):
    expected = {NS: namespace, **selector["matchLabels"]}
    return expected.items() <= labels.items()


def allows(source, destination, port, direction):
    local, peer = (
        (source, destination) if direction == "egress" else (destination, source)
    )
    key = "toEndpoints" if direction == "egress" else "fromEndpoints"
    for policy in POLICIES:
        namespace = policy["metadata"]["namespace"]
        spec = policy["spec"]
        if not selects(spec["endpointSelector"], local, namespace):
            continue
        for rule in spec.get(direction, []):
            if any(selects(s, peer, namespace) for s in rule.get(key, [])) and any(
                entry == {"port": str(port), "protocol": "TCP"}
                for group in rule.get("toPorts", [])
                for entry in group["ports"]
            ):
                return True
    return False


def test_backup_pods_reach_only_the_garage_s3_api():
    assert allows(BACKUP, GARAGE, 3900, "egress")
    assert allows(BACKUP, GARAGE, 3900, "ingress")
    assert not allows(BACKUP, GARAGE, 3903, "egress")
    (policy,) = [doc for doc in BACKUP_DOCS if doc["kind"] == "CiliumNetworkPolicy"]
    assert policy["spec"]["enableDefaultDeny"] == {"ingress": True, "egress": True}
    assert "ingress" not in policy["spec"]
    assert len(policy["spec"]["egress"]) == 1


@pytest.mark.parametrize("app", ["home-assistant", "zigbee2mqtt"])
def test_apps_get_no_garage_access(app):
    labels = {NS: "home-assistant", "app.kubernetes.io/name": app}
    assert not allows(labels, GARAGE, 3900, "egress")
    assert not allows(labels, GARAGE, 3900, "ingress")


def test_backup_key_is_scoped_and_kept():
    spec = importlib.util.spec_from_file_location(
        "garage_init", ROOT / "home-cluster/platform/garage/resources/garage_init.py"
    )
    garage = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(garage)
    assert BUCKET in garage.BUCKETS
    assert [g for g in garage.GRANTS if g[0] == BUCKET] == [
        (BUCKET, "home-assistant", SECRET),
        (BUCKET, "backup-mirror", "backup-mirror-home-assistant-s3", "read"),
    ]
    docs = {doc["kind"]: doc for doc in BACKUP_DOCS}
    secret = docs["Secret"]
    assert secret["metadata"]["name"] == SECRET
    assert secret["metadata"]["annotations"]["argocd.argoproj.io/sync-options"] == (
        "Prune=false,Delete=false"
    )
    assert "data" not in secret and "stringData" not in secret
    assert docs["Role"]["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [SECRET],
            "verbs": ["get", "update"],
        }
    ]
    assert docs["RoleBinding"]["roleRef"]["name"] == docs["Role"]["metadata"]["name"]
    assert docs["RoleBinding"]["subjects"] == [
        {"kind": "ServiceAccount", "name": "garage-init", "namespace": "garage"}
    ]


def test_application_keeps_the_minted_key():
    app = read(ROOT / "home-assistant/application.yaml")[0]["spec"]
    assert {
        "kind": "Secret",
        "namespace": "home-assistant",
        "name": SECRET,
        "jsonPointers": ["/data"],
    } in app["ignoreDifferences"]
    assert "RespectIgnoreDifferences=true" in app["syncPolicy"]["syncOptions"]


def app_claims():
    """PVC name of each app Deployment, from its own manifest."""
    claims = {}
    for path in ("home-assistant.yaml", "zigbee2mqtt.yaml"):
        for doc in read(HERE / path):
            if doc["kind"] == "Deployment":
                for volume in doc["spec"]["template"]["spec"]["volumes"]:
                    if "persistentVolumeClaim" in volume:
                        claims[doc["metadata"]["name"]] = volume[
                            "persistentVolumeClaim"
                        ]["claimName"]
    return claims


def pod_of(job):
    return job["spec"]["jobTemplate"]["spec"]["template"]["spec"]


def check_pod(job, app, claim, read_only):
    pod = pod_of(job)
    # The local-path volume's node affinity places the pod.
    assert "nodeSelector" not in pod and "affinity" not in pod
    assert pod["automountServiceAccountToken"] is False
    assert pod["serviceAccountName"] == "home-assistant-backup"
    (data,) = [v for v in pod["volumes"] if "persistentVolumeClaim" in v]
    want = {"claimName": claim, **({"readOnly": True} if read_only else {})}
    assert data["persistentVolumeClaim"] == want
    (container,) = pod["containers"]
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    mount = {m["name"]: m for m in container["volumeMounts"]}[data["name"]]
    assert mount.get("readOnly", False) is read_only
    env = {e["name"]: e for e in container["env"]}
    assert env["NAME"]["value"] == app
    assert int(env["KEEP_DAYS"]["value"]) >= 14
    refs = {
        e["valueFrom"]["secretKeyRef"]["name"]
        for e in container["env"]
        if "valueFrom" in e
    }
    assert refs == {SECRET}
    return container


def test_each_app_volume_has_a_backup_and_a_restore():
    claims = app_claims()
    assert set(CRONJOBS) == {
        f"{mode}-{app}" for app in claims for mode in ("backup", "restore")
    }
    for app, claim in claims.items():
        backup = CRONJOBS[f"backup-{app}"]
        assert backup["spec"]["concurrencyPolicy"] == "Forbid"
        assert not backup["spec"].get("suspend", False)
        container = check_pod(backup, app, claim, read_only=True)
        assert container["command"][-1] == "backup"

        restore = CRONJOBS[f"restore-{app}"]
        assert restore["spec"]["suspend"] is True
        assert restore["spec"]["schedule"] == "0 0 31 2 *"
        assert restore["spec"]["jobTemplate"]["spec"]["backoffLimit"] == 0
        container = check_pod(restore, app, claim, read_only=False)
        assert container["command"][-1] == "restore"


def paths_of(job, name):
    (container,) = pod_of(CRONJOBS[job])["containers"]
    (value,) = [e["value"] for e in container["env"] if e["name"] == name]
    return set(value.split())


def test_zigbee_archive_must_hold_the_network():
    assert paths_of("backup-zigbee2mqtt", "REQUIRED") >= {
        "configuration.yaml",
        "database.db",
        "coordinator_backup.json",
    }


@pytest.mark.parametrize("mode", ["backup", "restore"])
def test_state_files_must_be_whole(mode):
    assert paths_of(f"{mode}-zigbee2mqtt", "JSON") == {"coordinator_backup.json"}
    registries = {".storage/core.config_entries", ".storage/core.device_registry"}
    assert paths_of(f"{mode}-home-assistant", "JSON") == registries
    for app in ("zigbee2mqtt", "home-assistant"):
        job = f"{mode}-{app}"
        assert paths_of(job, "JSON") <= paths_of(job, "REQUIRED")


# On 2026-12-22 both backups of the day gave up within 30 minutes. One node was
# down for six hours.
@pytest.mark.parametrize("app", ["zigbee2mqtt", "home-assistant"])
def test_backup_outlasts_a_night_without_a_node(app):
    spec = CRONJOBS[f"backup-{app}"]["spec"]
    deadline = spec["jobTemplate"]["spec"]["activeDeadlineSeconds"]
    script = (HERE / "backup.sh").read_text()
    ((tries, minutes),) = re.findall(r"--retries (\d+) --retries-sleep (\d+)m ", script)
    waits = (int(tries) - 1) * int(minutes) * 60
    # The tries themselves need up to an hour.
    assert 8 * 3600 <= waits <= deadline - 3600
    # A late run ends before the next one is due.
    assert spec["startingDeadlineSeconds"] + deadline <= 24 * 3600
    # A pod that its node takes down gets a replacement.
    assert spec["jobTemplate"]["spec"]["backoffLimit"] >= 1


def test_kustomization_ships_the_backup():
    kustomization = read(HERE / "kustomization.yaml")[0]
    assert "backup.yaml" in kustomization["resources"]
    generators = {g["name"]: g for g in kustomization["configMapGenerator"]}
    assert generators["home-assistant-backup"]["files"] == ["backup.sh"]
    # A sync prunes a ConfigMap under an old hash. A pod can wait for hours.
    assert generators["home-assistant-backup"]["options"] == {
        "disableNameSuffixHash": True
    }


@pytest.mark.parametrize(
    ("manifest", "name"),
    [
        ("home-assistant.yaml", "home-assistant-config"),
        ("zigbee2mqtt.yaml", "zigbee2mqtt-data"),
    ],
)
def test_volume_survives_argocd_prune_and_delete(manifest, name):
    (claim,) = [
        doc for doc in read(HERE / manifest) if doc["kind"] == "PersistentVolumeClaim"
    ]
    assert claim["metadata"]["name"] == name
    assert (
        claim["metadata"]["annotations"]["argocd.argoproj.io/sync-options"]
        == "Prune=false,Delete=false"
    )


@pytest.fixture
def volume(tmp_path):
    data = tmp_path / "data"
    remote = tmp_path / "store/bucket/ha"
    data.mkdir()
    remote.mkdir(parents=True)
    (data / "config").write_text("test config")
    fake = tmp_path / "rclone"
    fake.write_bytes((HERE / "fake_rclone.sh").read_bytes())
    fake.chmod(0o755)
    calls = tmp_path / "calls"
    calls.touch()

    def run(mode, fail="", **env):
        return subprocess.run(
            ["sh", HERE / "backup.sh", mode],
            env={
                **os.environ,
                "PATH": f"{tmp_path}:{os.environ['PATH']}",
                "TMPDIR": str(tmp_path),
                "DATA_DIR": str(data),
                "STORE": str(tmp_path / "store"),
                "CALLS": str(calls),
                "FAIL": fail,
                "BUCKET": "bucket",
                "NAME": "ha",
                "REQUIRED": "config",
                "JSON": "",
                "EXCLUDES": "",
                "KEEP_DAYS": "17",
                **env,
            },
            capture_output=True,
            text=True,
        )

    return data, remote, calls, run


def test_upload_then_prune(volume):
    _, remote, calls, run = volume
    old = remote / "old.tar.gz"
    old.touch()
    os.utime(old, (1, 1))
    result = run("backup")
    assert result.returncode == 0, result.stderr
    (archive,) = remote.iterdir()
    with tarfile.open(archive) as uploaded:
        assert uploaded.extractfile("./config").read() == b"test config"
    writes = [
        s
        for s in calls.read_text().splitlines()
        if s.startswith(("copyto ", "delete "))
    ]
    assert len(writes) == 2
    assert writes[0].endswith(f" garage:bucket/ha/{archive.name}")
    assert writes[1] == "delete --min-age 17d garage:bucket/ha/"


def test_missing_required_path(volume):
    data, _, calls, run = volume
    (data / "config").unlink()
    result = run("backup")
    assert result.returncode != 0
    assert "has no config" in result.stderr
    assert calls.read_text() == ""


def test_failed_upload_preserves_archives(volume):
    _, remote, calls, run = volume
    old = remote / "old.tar.gz"
    old.write_bytes(b"old")
    os.utime(old, (1, 1))
    assert run("backup", "upload").returncode != 0
    commands = [line.split()[0] for line in calls.read_text().splitlines()]
    assert commands == ["lsf", "copyto"]
    assert old.read_bytes() == b"old"


# The upload tries again for 10 hours, also for an error that stays.
def test_a_wrong_key_stops_the_backup_before_the_upload(volume):
    _, _, calls, run = volume
    assert run("backup", "listing").returncode != 0
    assert calls.read_text().splitlines() == ["lsf --files-only garage:bucket/ha/"]


def archive_of(remote, name, text, member="config"):
    source = remote.parent / "member"
    source.write_text(text)
    with tarfile.open(remote / name, "w:gz") as archive:
        archive.add(source, arcname=f"./{member}")
    source.unlink()


@pytest.mark.parametrize("valid", [True, False])
def test_restore_checks_newest_before_extraction(volume, valid):
    data, remote, _, run = volume
    (data / "config").unlink()
    archive_of(remote, "ha-20260101T033000Z.tar.gz", "older")
    archive_of(
        remote,
        "ha-20260102T033000Z.tar.gz",
        "newest",
        "config" if valid else "unexpected",
    )
    result = run("restore")
    if valid:
        assert result.returncode == 0, result.stderr
        assert (data / "config").read_text() == "newest"
    else:
        assert result.returncode != 0
        assert "has no config" in result.stderr
        assert list(data.iterdir()) == []


# After a lost volume the app starts once with an empty state, and the nightly
# backup copies that. The state of the household is then in an older archive.
def test_restore_takes_the_chosen_archive(volume):
    data, remote, _, run = volume
    archive_of(remote, "ha-20260101T033000Z.tar.gz", "household")
    archive_of(remote, "ha-20260102T033000Z.tar.gz", "empty")
    result = run("restore", ARCHIVE="ha-20260101T033000Z.tar.gz")
    assert result.returncode == 0, result.stderr
    assert (data / "config").read_text() == "household"
    assert "restored ha-20260101T033000Z.tar.gz" in result.stdout
    (data / "config").write_text("live")
    (remote.parents[2] / "restore.tar.gz").unlink()
    result = run("restore", ARCHIVE="ha-20250101T033000Z.tar.gz")
    assert result.returncode != 0
    assert "no archive ha-20250101T033000Z.tar.gz in garage:" in result.stderr
    assert (data / "config").read_text() == "live"


def test_a_copy_by_hand_is_not_the_newest_backup(volume):
    data, remote, _, run = volume
    archive_of(remote, "ha-20260102T033000Z.tar.gz", "newest")
    for name in (
        "ha-before-upgrade.tar.gz",
        "ha-20260103.tar.gz",
        "ha-20260103T033000Z.tar.gz.part",
        "old-ha-20260103T033000Z.tar.gz",
        "zz.txt",
    ):
        archive_of(remote, name, "copy")
    result = run("restore")
    assert result.returncode == 0, result.stderr
    assert (data / "config").read_text() == "newest"


def random_json(r, depth=0):
    """A JSON value with brackets, quotes and backslashes in its strings."""
    text = "".join(r.choices('ab {}[]",:\\/\n\té€', k=r.randrange(12)))
    if depth == 4 or (depth and r.random() < 0.3):
        return r.choice([text, r.random(), r.randrange(-9, 9), True, None])
    items = [random_json(r, depth + 1) for _ in range(r.randrange(5))]
    if r.random() < 0.5:
        return items
    return {f"{text}{i}": item for i, item in enumerate(items)}


def is_json(text):
    try:
        json.loads(text)
    except ValueError:
        return False
    return True


# The oracle is the Python parser. The apps write indented JSON, one line of
# JSON, or both.
def test_whole_json_passes_and_cut_json_does_not(volume):
    data, remote, calls, run = volume
    r = random.Random(1)
    texts = [
        json.dumps(random_json(r), indent=indent, ensure_ascii=ascii_only)
        for indent in (None, 2)
        for ascii_only in (True, False)
        for _ in range(25)
    ]
    for i, text in enumerate(texts):
        (data / f"state{i}").write_text(text)
    names = " ".join(f"state{i}" for i in range(len(texts)))
    result = run("backup", JSON=names)
    assert result.returncode == 0, result.stderr
    for text in r.sample(texts, 40):
        # A crash can also leave a block of zeros inside a file.
        first, last = sorted(r.choices(range(len(text)), k=2))
        hole = text[:first] + "\0" * (last - first + 1) + text[last + 1 :]
        for damaged in (text[: r.randrange(len(text))], hole):
            assert not is_json(damaged)
            calls.write_text("")
            (data / "state1").write_text(damaged)
            # state0 is whole.
            result = run("backup", JSON="state0 state1")
            assert result.returncode != 0, damaged
            assert "has a damaged state1" in result.stderr
            assert calls.read_text() == ""


@pytest.mark.parametrize(
    "damaged", ["", "\0" * 4096, '{"data": {"entries": [', '{"data": "\0\0"}']
)
def test_restore_refuses_a_damaged_archive(volume, damaged):
    data, remote, _, run = volume
    archive_of(remote, "ha-20260102T033000Z.tar.gz", damaged)
    result = run("restore", JSON="config")
    assert result.returncode != 0
    assert "has a damaged config" in result.stderr
    assert (data / "config").read_text() == "test config"


@pytest.mark.parametrize("fail", ["", "listing"])
def test_restore_listing_failure(volume, fail):
    _, remote, calls, run = volume
    if fail:
        (remote / "partial-result.tar.gz").touch()
    assert run("restore", fail).returncode != 0
    assert calls.read_text().splitlines() == ["lsf --files-only garage:bucket/ha/"]
