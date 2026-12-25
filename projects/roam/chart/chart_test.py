"""Chart posture tests for the isolated Stage R0 Pi Roam deployment."""

import importlib.util
import os
from pathlib import Path
import subprocess
import tarfile

import pytest
import yaml

PROJECTS = Path(__file__).resolve().parents[2]
GARAGE = PROJECTS / "home-cluster/platform/garage/resources"
HOME_ASSISTANT = PROJECTS / "home-assistant/resources"
NS = "k8s:io.kubernetes.pod.namespace"
WRITE_KEY = "roam-backups-s3"
READ_KEY = "roam-backups-read-s3"


def _render(*extra_args: str) -> dict[tuple[str, str], dict]:
    chart_dir = Path(__file__).parent
    cmd = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "roam",
        str(chart_dir),
        "--namespace",
        "roam",
        *extra_args,
    ]
    out = subprocess.check_output(cmd, text=True)
    return {
        (doc["kind"], doc["metadata"]["name"]): doc
        for doc in yaml.safe_load_all(out)
        if doc
    }


def test_default_chart_is_staged_off_and_hardened():
    docs = _render()

    deploy = docs["Deployment", "roam"]
    assert deploy["spec"]["replicas"] == 0
    assert deploy["spec"]["strategy"] == {"type": "Recreate"}
    pod = deploy["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["enableServiceLinks"] is False
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["runAsUser"] == 65532

    (container,) = pod["containers"]
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["allowPrivilegeEscalation"] is False
    assert container["securityContext"]["capabilities"] == {"drop": ["ALL"]}

    env = {e["name"]: e["value"] for e in container["env"]}
    assert env["XDG_CONFIG_HOME"] == "/etc/roam"
    assert env["PI_ROAM_DATA_ROOT"] == "/data/roam"
    assert env["PI_ROAM_CACHE_ROOT"] == "/tmp/roam-cache"
    assert env["PI_ROAM_PUBLIC_HOST"] == "roam.jomcgi.dev"
    assert env["PI_ROAM_DISABLE_INVITES"] == "true"
    assert env["PI_ROAM_ADMIN_GROUPS"] == "authentik Admins"
    assert env["PI_ROAM_ALLOWED_GROUPS"] == ""
    assert env["PI_ROAM_WIDGET_LIBS_ORIGIN"] == "https://artifact.jomcgi.dev/_lib/"

    pvc = docs["PersistentVolumeClaim", "roam-data"]["spec"]
    assert pvc["accessModes"] == ["ReadWriteOnce"]
    assert pvc["storageClassName"] == "local-path"

    netpol = docs["CiliumNetworkPolicy", "roam"]["spec"]
    assert netpol["egress"] == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "roam-broker",
                        "app.kubernetes.io/name": "roam-broker",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
        }
    ]
    assert netpol["ingress"] == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "edge",
                        "gateway.envoyproxy.io/owning-gateway-name": "edge",
                        "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "8799", "protocol": "TCP"}]}],
        }
    ]

    grant = docs["ReferenceGrant", "edge-roam"]["spec"]
    assert grant == {
        "from": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "namespace": "edge",
            }
        ],
        "to": [{"group": "", "kind": "Service", "name": "roam"}],
    }

    op_item = docs["OnePasswordItem", "ghcr-imagepull-secret"]
    assert op_item["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "ghcr-read-permissions",
    ]

    sa = docs["ServiceAccount", "roam"]
    assert sa["automountServiceAccountToken"] is False


def test_broker_egress_can_be_disabled():
    docs = _render("--set", "broker.enabled=false")
    assert docs["CiliumNetworkPolicy", "roam"]["spec"]["egress"] == []


def test_application_yaml_enforces_restricted_pod_security():
    app = yaml.safe_load(Path(os.environ["APPLICATION_YAML"]).read_text())
    labels = app["spec"]["syncPolicy"]["managedNamespaceMetadata"]["labels"]
    assert labels["pod-security.kubernetes.io/enforce"] == "restricted"
    assert app["spec"]["destination"]["namespace"] == "roam"


def _jobs(docs) -> dict[str, dict]:
    """The CronJob spec, pod spec and all containers of each backup CronJob."""
    jobs = {}
    for (kind, name), doc in docs.items():
        if kind == "CronJob":
            template = doc["spec"]["jobTemplate"]["spec"]["template"]
            pod = template["spec"]
            jobs[name] = {
                "spec": doc["spec"],
                "labels": template["metadata"]["labels"],
                "pod": pod,
                "containers": {
                    c["name"]: c for c in pod["initContainers"] + pod["containers"]
                },
            }
    return jobs


def _keys(container) -> set[str]:
    return {
        e["valueFrom"]["secretKeyRef"]["name"]
        for e in container.get("env", [])
        if "valueFrom" in e
    }


def _mounts(container) -> dict[str, bool]:
    """Volume name to whether the mount is read-only."""
    return {m["name"]: m.get("readOnly", False) for m in container["volumeMounts"]}


@pytest.mark.parametrize(
    ("name", "containers", "volume"),
    [
        # Each container: its Secret, and whether its mount of the volume of the
        # host is read-only (None: it has no mount).
        (
            "roam-backup",
            {"snapshot": (set(), True), "backup": ({WRITE_KEY}, None)},
            {"claimName": "roam-data", "readOnly": True},
        ),
        (
            "roam-restore-drill",
            {"restore": ({READ_KEY}, None), "verify": (set(), None)},
            None,
        ),
        (
            "roam-restore",
            {"restore": ({READ_KEY}, None), "stage": (set(), False)},
            {"claimName": "roam-data"},
        ),
    ],
)
def test_no_backup_container_holds_both_a_key_and_the_volume(name, containers, volume):
    job = _jobs(_render("--set", "image.digest=sha256:test"))[name]
    assert list(job["containers"]) == list(containers)
    for step, (keys, read_only) in containers.items():
        container = job["containers"][step]
        assert _keys(container) == keys
        assert _mounts(container).get("data") is read_only
        assert container["securityContext"] == {
            "allowPrivilegeEscalation": False,
            "readOnlyRootFilesystem": True,
            "capabilities": {"drop": ["ALL"]},
        }
        assert "memory" in container["resources"]["limits"]
        assert "@sha256:" in container["image"]
        if not keys:
            # The same image, and so the same SQLite, as the host.
            assert container["image"].startswith("ghcr.io/jomcgi/homelab/")
            assert container["command"][1:3] == ["backup.mjs", step]

    pod = job["pod"]
    claims = [
        v["persistentVolumeClaim"]
        for v in pod["volumes"]
        if "persistentVolumeClaim" in v
    ]
    assert claims == ([volume] if volume else [])
    assert pod["serviceAccountName"] == "roam-backup"
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    # The local-path volume places the pod.
    assert "nodeSelector" not in pod and "affinity" not in pod
    # The Service and the policies of the host select the name "roam".
    assert job["labels"]["app.kubernetes.io/name"] == "roam-backup"


def test_backup_runs_daily_and_only_an_operator_starts_a_restore():
    jobs = _jobs(_render())
    assert set(jobs) == {"roam-backup", "roam-restore-drill", "roam-restore"}
    backup = jobs["roam-backup"]["spec"]
    # RoamBackupStale fires after two of these periods.
    assert backup["schedule"] == "45 3 * * *"
    assert backup["concurrencyPolicy"] == "Forbid"
    # backup.sh waits 10 hours for Garage, and a late run ends within the day.
    deadline = backup["jobTemplate"]["spec"]["activeDeadlineSeconds"]
    assert deadline >= 11 * 3600
    assert backup["startingDeadlineSeconds"] + deadline <= 24 * 3600
    assert "suspend" not in jobs["roam-restore-drill"]["spec"]
    restore = jobs["roam-restore"]["spec"]
    assert restore["suspend"] is True
    assert restore["schedule"] == "0 0 31 2 *"
    assert restore["jobTemplate"]["spec"]["backoffLimit"] == 0


def test_the_roam_pod_gets_no_key_and_no_way_to_garage():
    docs = _render()
    (container,) = docs["Deployment", "roam"]["spec"]["template"]["spec"]["containers"]
    assert _keys(container) == set() and "envFrom" not in container
    egress = {
        name: [
            peer["matchLabels"][NS]
            for rule in docs["CiliumNetworkPolicy", name]["spec"]["egress"]
            for peer in rule["toEndpoints"]
        ]
        for name in ("roam", "roam-backup")
    }
    assert egress == {"roam": ["roam-broker"], "roam-backup": ["garage"]}


def test_backup_pods_reach_only_the_garage_s3_api():
    s3 = [{"ports": [{"port": "3900", "protocol": "TCP"}]}]
    spec = _render()["CiliumNetworkPolicy", "roam-backup"]["spec"]
    assert spec == {
        "endpointSelector": {"matchLabels": {"app.kubernetes.io/name": "roam-backup"}},
        "enableDefaultDeny": {"ingress": True, "egress": True},
        "egress": [
            {
                "toEndpoints": [
                    {
                        "matchLabels": {
                            NS: "garage",
                            "app.kubernetes.io/name": "garage",
                        }
                    }
                ],
                "toPorts": s3,
            }
        ],
    }
    policies = yaml.safe_load_all((GARAGE / "network-policy.yaml").read_text())
    (garage,) = [p for p in policies if p["metadata"]["name"] == "garage"]
    from_roam = [
        (peer["matchLabels"], rule["toPorts"])
        for rule in garage["spec"]["ingress"]
        for peer in rule["fromEndpoints"]
        if peer.get("matchLabels", {}).get(NS) == "roam"
    ]
    assert from_roam == [({NS: "roam", "app.kubernetes.io/name": "roam-backup"}, s3)]


def test_keys_are_for_one_bucket_and_argo_keeps_them():
    spec = importlib.util.spec_from_file_location(
        "garage_init", GARAGE / "garage_init.py"
    )
    garage = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(garage)
    assert "roam-backups" in garage.BUCKETS
    assert "roam-backups" not in garage.WEBSITES
    grants = [g for g in garage.GRANTS if "roam" in g[1] or "roam" in g[0]]
    assert grants == [
        ("roam-backups", "roam", WRITE_KEY),
        ("roam-backups", "roam", READ_KEY, "read"),
    ]

    docs = _render()
    app = yaml.safe_load(Path(os.environ["APPLICATION_YAML"]).read_text())["spec"]
    assert "RespectIgnoreDifferences=true" in app["syncPolicy"]["syncOptions"]
    for name in (WRITE_KEY, READ_KEY):
        secret = docs["Secret", name]
        assert "data" not in secret and "stringData" not in secret
        assert secret["metadata"]["annotations"] == {
            "argocd.argoproj.io/sync-options": "Prune=false,Delete=false"
        }
        assert {
            "kind": "Secret",
            "namespace": "roam",
            "name": name,
            "jsonPointers": ["/data"],
        } in app["ignoreDifferences"]
    assert docs["Role", "garage-init"]["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": [WRITE_KEY, READ_KEY],
            "verbs": ["get", "update"],
        }
    ]
    assert docs["RoleBinding", "garage-init"]["subjects"] == [
        {"kind": "ServiceAccount", "name": "garage-init", "namespace": "garage"}
    ]


def test_backup_script_is_the_one_of_home_assistant():
    script = (HOME_ASSISTANT / "backup.sh").read_text()
    config = _render()["ConfigMap", "roam-backup"]["data"]
    assert config["backup.sh"].strip() == script.strip()


def test_a_copy_goes_to_the_bucket_and_back(tmp_path):
    """Runs the shipped script with the env of the chart and a fake rclone."""
    docs = _render()
    jobs = _jobs(docs)
    script = tmp_path / "backup.sh"
    script.write_text(docs["ConfigMap", "roam-backup"]["data"]["backup.sh"])
    fake = tmp_path / "rclone"
    fake.write_bytes((HOME_ASSISTANT / "fake_rclone.sh").read_bytes())
    fake.chmod(0o755)
    store = tmp_path / "store/roam-backups/roam"
    store.mkdir(parents=True)

    def run(job, mode, copy):
        container = jobs[job]["containers"][mode]
        env = {e["name"]: e["value"] for e in container["env"] if "value" in e}
        assert env["DATA_DIR"] == "/copy" and "copy" in _mounts(container)
        work = tmp_path / mode
        work.mkdir(exist_ok=True)
        return subprocess.run(
            ["sh", script, *container["command"][2:]],
            env={
                **env,
                "PATH": f"{tmp_path}:{os.environ['PATH']}",
                "TMPDIR": str(work),
                "DATA_DIR": str(copy),
                "STORE": str(tmp_path / "store"),
                "CALLS": str(tmp_path / "calls"),
                "BUCKET": "roam-backups",
            },
            capture_output=True,
            text=True,
        )

    copy = tmp_path / "copy"
    for path in ("server/store.sqlite", "workers/s1/store.sqlite"):
        (copy / path).parent.mkdir(parents=True)
        (copy / path).write_bytes(b"store of " + path.encode())
    # A copy without its manifest is not whole.
    assert "has no manifest.json" in run("roam-backup", "backup", copy).stderr
    assert list(store.iterdir()) == []

    (copy / "manifest.json").write_text('{"stores": []}\n')
    result = run("roam-backup", "backup", copy)
    assert result.returncode == 0, result.stderr
    (archive,) = store.iterdir()
    with tarfile.open(archive) as uploaded:
        assert "./workers/s1/store.sqlite" in uploaded.getnames()
    assert "delete --min-age 30d garage:roam-backups/roam/" in (
        (tmp_path / "calls").read_text().splitlines()
    )

    for job in ("roam-restore-drill", "roam-restore"):
        back = tmp_path / job
        back.mkdir()
        result = run(job, "restore", back)
        assert result.returncode == 0, result.stderr
        for path in ("server/store.sqlite", "workers/s1/store.sqlite", "manifest.json"):
            assert (back / path).read_bytes() == (copy / path).read_bytes()
