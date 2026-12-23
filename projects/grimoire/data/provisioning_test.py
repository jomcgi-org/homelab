"""Pin Grimoire's private data boundary: peers, keys, logins and grants."""

import base64
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess

import pytest
import yaml

ROOT = Path(__file__).resolve().parent
REPO = ROOT.parents[2]


def peer(labels, port):
    return frozenset(labels.items()), port


DATABASE = peer({"cnpg.io/cluster": "grimoire"}, "5432")
RECOVERED = peer({"cnpg.io/cluster": "grimoire-recovered"}, "5432")
GARAGE = peer(
    {"k8s:io.kubernetes.pod.namespace": "garage", "app.kubernetes.io/name": "garage"},
    "3900",
)
EMBEDDINGS = peer(
    {
        "k8s:io.kubernetes.pod.namespace": "inference",
        "app.kubernetes.io/name": "inference",
        "app.kubernetes.io/component": "embeddings",
    },
    "8080",
)
# This account's R2 endpoint, where the hub writes the migration runs.
R2_HOST = "7c56b458cd657d96b095c63d181c051f.r2.cloudflarestorage.com"
R2 = (f"fqdn:{R2_HOST}", "443")
# The only name that a policy adds. The baseline allows the lookup of cluster names.
R2_LOOKUP = {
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
            "rules": {"dns": [{"matchName": R2_HOST}]},
        }
    ],
}
R2_SECRET = "grimoire-migration-r2"
# Every egress peer of each Job and runtime identity.
PEERS = {
    "grimoire-api": {DATABASE, GARAGE},
    "grimoire-worker": {DATABASE, GARAGE, EMBEDDINGS},
    "grimoire-restore": {DATABASE, RECOVERED, R2},
    "grimoire-migration-check": {R2},
    "grimoire-object-copy": {R2, GARAGE},
    "grimoire-db-setup": {("kube-apiserver", "6443")},
}
# (Secret, bucket, access)
CLAIMS = {
    ("grimoire-backup-s3", "grimoire-backups", "readwrite"),
    ("grimoire-recovery-s3", "grimoire-backups", "read"),
    ("grimoire-api-s3", "grimoire-private", "read"),
    ("grimoire-derivatives-s3", "grimoire-derivatives", "readwrite"),
    ("grimoire-worker-s3", "grimoire-private", "readwrite"),
    ("grimoire-object-copy-s3", "grimoire-private", "readwrite"),
    # The campaign API writes DM handout uploads.
    ("grimoire-campaign-s3", "grimoire-private", "readwrite"),
}


def read(path):
    return [doc for doc in yaml.safe_load_all((REPO / path).read_text()) if doc]


def resources(name):
    return read(f"projects/grimoire/data/resources/{name}")


def by_kind(docs, kind):
    return {doc["metadata"]["name"]: doc for doc in docs if doc["kind"] == kind}


APPLICATION_ROOT = "projects/grimoire/data/resources"
DEPLOY = "projects/grimoire/deploy"


def materialize(tmp_path_factory):
    """Copy the Application's source tree out of the runfiles."""
    # Kustomize's load restriction rejects symlinks that resolve outside a
    # resource directory in a Bazel sandbox.
    root = tmp_path_factory.mktemp("kustomize")
    for directory in (APPLICATION_ROOT, DEPLOY):
        # Not the file modes: remote inputs can be read-only, and tests edit this
        # copy.
        shutil.copytree(
            REPO / directory, root / directory, copy_function=shutil.copyfile
        )
    return root


def kustomize_build(root):
    return subprocess.run(
        [
            os.environ.get("KUSTOMIZE_BIN", "kustomize"),
            "build",
            root / APPLICATION_ROOT,
        ],
        capture_output=True,
        text=True,
    )


def add_resource(kustomization, entry):
    doc = yaml.safe_load(kustomization.read_text())
    doc["resources"].append(entry)
    kustomization.write_text(yaml.safe_dump(doc))


@pytest.fixture(scope="module")
def rendered(tmp_path_factory):
    """The grimoire Application's manifests, as Argo CD builds them."""
    result = kustomize_build(materialize(tmp_path_factory))
    assert result.returncode == 0, result.stderr
    return [doc for doc in yaml.safe_load_all(result.stdout) if doc]


def wave(doc):
    return int(
        doc["metadata"].get("annotations", {}).get("argocd.argoproj.io/sync-wave", "0")
    )


def peers(rule):
    ports = [port["port"] for entry in rule["toPorts"] for port in entry["ports"]]
    assert all(
        port["protocol"] == "TCP"
        for entry in rule["toPorts"]
        for port in entry["ports"]
    ), rule
    assert len(ports) == 1, rule
    if "toEntities" in rule:
        return {(entity, ports[0]) for entity in rule["toEntities"]}
    if "toFQDNs" in rule:
        # Exact names only: a pattern would reach other hosts.
        assert all(set(name) == {"matchName"} for name in rule["toFQDNs"]), rule
        return {(f"fqdn:{name['matchName']}", ports[0]) for name in rule["toFQDNs"]}
    return {peer(selector["matchLabels"], ports[0]) for selector in rule["toEndpoints"]}


@pytest.mark.parametrize("name", sorted(PEERS))
def test_each_identity_reaches_only_its_peers(name):
    policy = by_kind(resources("policy.yaml"), "CiliumNetworkPolicy")[name]
    assert "ingress" not in policy["spec"]
    egress = policy["spec"]["egress"]
    assert egress.count(R2_LOOKUP) == (R2 in PEERS[name])
    reached = set()
    for rule in egress:
        if rule != R2_LOOKUP:
            reached |= peers(rule)
    assert reached == PEERS[name]


def test_embedding_egress_is_limited_to_runtime_accounts():
    callers = {}
    for policy in resources("policy.yaml"):
        rules = policy["spec"].get("egress", [])
        for rule in rules:
            if "inference" in yaml.safe_dump(rule):
                assert peers(rule) == {EMBEDDINGS}
                callers[policy["metadata"]["name"]] = policy["spec"]["endpointSelector"]
    assert callers == {
        "grimoire-api-embeddings": {
            "matchLabels": {
                "io.cilium.k8s.policy.serviceaccount": "grimoire-api",
                "app.kubernetes.io/name": "grimoire-campaign",
            }
        },
        "grimoire-worker": {
            "matchLabels": {
                "io.cilium.k8s.policy.serviceaccount": "grimoire-worker",
            }
        },
    }


def test_no_policy_reaches_the_world():
    policies = resources("policy.yaml")
    specs = yaml.safe_dump([policy["spec"] for policy in policies])
    for word in ("world", "toCIDR", "0.0.0.0", "matchPattern"):
        assert word not in specs
    # A rule for port 53 without names allows the lookup of every name.
    outside = {
        policy["metadata"]["name"]
        for policy in policies
        for rule in policy["spec"].get("egress", [])
        if "toFQDNs" in rule
        or any(port["port"] == "53" for to in rule["toPorts"] for port in to["ports"])
    }
    # PEERS says which host these three reach and look up: the R2 endpoint.
    assert outside == {name for name in PEERS if R2 in PEERS[name]}
    assert outside == {
        "grimoire-restore",
        "grimoire-migration-check",
        "grimoire-object-copy",
    }


def test_runtime_and_restore_pods_select_their_policies(rendered):
    cronjob = by_kind(rendered, "CronJob")["grimoire-restore"]
    pod = cronjob["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "grimoire-restore"
    assert pod["automountServiceAccountToken"] is False
    env = {item["name"]: item.get("value") for item in pod["containers"][0]["env"]}
    assert env["PGHOST"] == "grimoire-rw.grimoire.svc"
    assert env["PGUSER"] == "grimoire_restore"
    accounts = by_kind(resources("runtime.yaml"), "ServiceAccount")
    assert set(accounts) == {
        "grimoire-api",
        "grimoire-worker",
        "grimoire-restore",
        "grimoire-migration-check",
        "grimoire-object-copy",
    }
    for account in accounts.values():
        assert account["automountServiceAccountToken"] is False


def on_demand_pod(rendered, name):
    cronjob = by_kind(rendered, "CronJob")[name]
    # The CronJob never starts a scheduled run or renders a Job of that name.
    assert cronjob["spec"]["suspend"] is True
    assert cronjob["spec"]["schedule"] == "0 0 31 2 *"
    assert name not in by_kind(rendered, "Job")
    job = cronjob["spec"]["jobTemplate"]["spec"]
    assert job["backoffLimit"] == 0
    pod = job["template"]["spec"]
    assert pod["serviceAccountName"] == name
    assert pod["automountServiceAccountToken"] is False
    return pod


def env_of(container):
    return {item["name"]: item for item in container["env"]}


def secrets_of(container):
    return {
        item["valueFrom"]["secretKeyRef"]["name"]
        for item in container["env"]
        if "secretKeyRef" in item.get("valueFrom", {})
    }


def reads_r2(container):
    env = env_of(container)
    assert env["RCLONE_CONFIG_R2_ENDPOINT"]["value"] == f"https://{R2_HOST}"
    assert env["R2_BUCKET"]["value"] == "grimoire"
    assert env["MIGRATION_PREFIX"]["value"] == "migration/"
    for name, key in (
        ("RCLONE_CONFIG_R2_ACCESS_KEY_ID", "access-key-id"),
        ("RCLONE_CONFIG_R2_SECRET_ACCESS_KEY", "secret-access-key"),
    ):
        assert env[name]["valueFrom"]["secretKeyRef"] == {"name": R2_SECRET, "key": key}
    assert container["image"].startswith("docker.io/rclone/rclone@sha256:")


def test_a_changed_setup_script_reaches_its_jobs(rendered):
    """Argo CD replaces a Job whose pod template changed. A server-side diff
    dry-runs that change first, fails on the immutable field, and then the
    Application syncs nothing."""

    def option(doc, name):
        annotations = doc["metadata"].get("annotations", {})
        return annotations.get(f"argocd.argoproj.io/{name}", "").split(",")

    replaced = {
        name
        for name, job in by_kind(rendered, "Job").items()
        if "Replace=true" in option(job, "sync-options")
    }
    assert replaced == {"grimoire-db-init", "grimoire-issuer-rewrite"}
    (application,) = read("projects/grimoire/data/application.yaml")
    assert "ServerSideDiff=false" in option(application, "compare-options")


def test_application_deploys_the_restore_on_demand_only(rendered):
    pod = on_demand_pod(rendered, "grimoire-restore")
    # An unbound claim stays Progressing, and Argo CD would then hold the
    # PostSync grants. Each run makes its own claim instead.
    assert "PersistentVolumeClaim" not in {doc["kind"] for doc in rendered}
    volumes = {volume["name"]: volume for volume in pod["volumes"]}
    claim = volumes["snapshot"]["ephemeral"]["volumeClaimTemplate"]["spec"]
    assert claim["storageClassName"] == "local-path"
    # Only the fetch container writes the dump and holds the R2 key. The
    # restore reads the dump and holds the database login.
    (fetch,) = pod["initContainers"]
    (restore,) = pod["containers"]
    mounts = {
        container["name"]: {mount["name"]: mount for mount in container["volumeMounts"]}
        for container in (fetch, restore)
    }
    assert not mounts["fetch"]["snapshot"].get("readOnly")
    assert mounts["pg-restore"]["snapshot"]["readOnly"] is True
    assert fetch["command"] == [
        "/bin/sh",
        "/scripts/migration.sh",
        "fetch",
        "/snapshot",
    ]
    reads_r2(fetch)
    assert secrets_of(fetch) == {R2_SECRET}
    assert secrets_of(restore) == {"grimoire-app"}
    assert restore["command"] == ["bash", "/scripts/restore.sh"]
    env = env_of(restore)
    assert env["PRIVATE_DUMP"]["value"] == "/snapshot/grimoire.dump"
    assert env["VECTOR_METADATA"]["value"] == "/snapshot/vector.metadata"
    assert env["SOURCE_INVENTORY"]["value"] == "/snapshot/source.inventory"
    assert env["INVENTORY_SQL"]["value"] == "/scripts/inventory.sql"
    assert mounts["pg-restore"]["scripts"]["mountPath"] == "/scripts"

    # The mounted scripts are the repository's.
    name = volumes["scripts"]["configMap"]["name"]
    script = by_kind(rendered, "ConfigMap")[name]
    assert name.startswith("grimoire-restore-script-")
    assert script["metadata"]["namespace"] == "grimoire"
    assert script["data"] == {
        file: (REPO / DEPLOY / file).read_text()
        for file in ("restore.sh", "migration.sh", "inventory.sql")
    }


def test_the_migration_check_reads_r2_and_nothing_else(rendered):
    pod = on_demand_pod(rendered, "grimoire-migration-check")
    assert "initContainers" not in pod
    (check,) = pod["containers"]
    assert check["command"] == ["/bin/sh", "/scripts/migration.sh", "check"]
    reads_r2(check)
    assert secrets_of(check) == {R2_SECRET}
    assert not any(name.startswith("PG") for name in env_of(check))
    volumes = {volume["name"]: volume for volume in pod["volumes"]}
    assert volumes["scripts"]["configMap"]["name"].startswith(
        "grimoire-restore-script-"
    )


COPY_KEY_NAME = "grimoire-object-copy-s3"


def test_the_object_copy_reads_r2_and_writes_the_private_bucket(rendered):
    pod = on_demand_pod(rendered, "grimoire-object-copy")
    assert "initContainers" not in pod
    (copy,) = pod["containers"]
    assert copy["command"] == ["/bin/sh", "/scripts/migration.sh", "copy"]
    reads_r2(copy)
    env = env_of(copy)
    assert env["GARAGE_BUCKET"]["value"] == "grimoire-private"
    assert env["RCLONE_CONFIG_GARAGE_ENDPOINT"]["value"] == (
        "http://garage.garage.svc:3900"
    )
    # The scoped key cannot create a bucket.
    assert env["RCLONE_CONFIG_GARAGE_NO_CHECK_BUCKET"]["value"] == "true"
    for name, key in (
        ("RCLONE_CONFIG_GARAGE_ACCESS_KEY_ID", "AWS_ACCESS_KEY_ID"),
        ("RCLONE_CONFIG_GARAGE_SECRET_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY"),
    ):
        assert env[name]["valueFrom"]["secretKeyRef"] == {
            "name": COPY_KEY_NAME,
            "key": key,
        }
    # Its own Garage key and the read-only R2 key: no worker key, no database.
    assert secrets_of(copy) == {R2_SECRET, COPY_KEY_NAME}
    assert not any(name.startswith("PG") for name in env)
    assert copy["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    assert pod["securityContext"]["runAsNonRoot"] is True
    volumes = {volume["name"]: volume for volume in pod["volumes"]}
    assert volumes["scripts"]["configMap"]["name"].startswith(
        "grimoire-restore-script-"
    )
    # No other workload names the copy's Garage key.
    holders = {
        doc["metadata"]["name"]
        for doc in rendered
        if doc["kind"] in {"CronJob", "Job", "Deployment", "StatefulSet", "Cluster"}
        and COPY_KEY_NAME in yaml.safe_dump(doc)
    }
    assert holders == {"grimoire-object-copy"}


def test_the_copy_keeps_original_keys_and_checks_each_object():
    script = (REPO / DEPLOY / "migration.sh").read_text()
    copy = script.split("\ncopy)\n", 1)[1].split("\n\t;;\n", 1)[0]
    # The source is the run's objects/ prefix and the target is the bucket
    # root, so each object keeps the key it had on the hub.
    assert 'run copy --checksum "$root$id/objects" "$target"' in copy
    assert 'target="GARAGE:$GARAGE_BUCKET"' in copy
    # Each copy is read back and compared with the run's SHA256SUMS.
    assert "run checksum sha256 --download" in copy
    assert copy.index("run copy ") < copy.index("run checksum ")
    # The copy never deletes or lists the target's other objects.
    for word in ("sync", "delete", "purge", "move"):
        assert word not in copy


def test_the_r2_key_comes_from_its_1password_item(rendered):
    item = by_kind(rendered, "OnePasswordItem")[R2_SECRET]
    assert item["metadata"]["namespace"] == "grimoire"
    assert item["spec"] == {
        "itemPath": "vaults/k8s-homelab/items/grimoire-migration-r2"
    }
    # Only the restore and checksum workloads name the key.
    readers = set()
    for doc in rendered:
        if doc["kind"] in {"CronJob", "Job", "Deployment", "StatefulSet"}:
            if R2_SECRET in yaml.safe_dump(doc):
                readers.add(doc["metadata"]["name"])
    assert readers == {
        "grimoire-restore",
        "grimoire-migration-check",
        "grimoire-object-copy",
    }


def test_database_admits_only_grimoire_identities():
    cluster = by_kind(resources("policy.yaml"), "CiliumNetworkPolicy")["grimoire"]
    clients = cluster["spec"]["ingress"][0]["fromEndpoints"]
    accounts = {
        selector["matchLabels"].get("io.cilium.k8s.policy.serviceaccount")
        for selector in clients
    }
    assert accounts == {"grimoire-api", "grimoire-worker", "grimoire-restore", None}


def test_the_database_ends_the_session_of_a_lost_client():
    cluster = by_kind(resources("database.yaml"), "Cluster")["grimoire"]
    parameters = cluster["spec"]["postgresql"]["parameters"]
    idle, interval, count = (
        int(parameters[f"tcp_keepalives_{name}"])
        for name in ("idle", "interval", "count")
    )
    # PostgreSQL takes 0 as the default of the kernel, which is 2 hours.
    assert min(idle, interval, count) > 0
    assert idle + interval * count <= 60


def test_private_buckets_have_scoped_keys_and_no_public_mirror():
    storage = resources("storage.yaml")
    claims = by_kind(storage, "ConfigMap")
    found = set()
    for name, claim in claims.items():
        data = claim["data"]
        assert set(data) == {"namespace", "secretName", "bucket", "access"}
        assert data["namespace"] == "grimoire"
        digest = hashlib.sha256(f"grimoire/{data['secretName']}".encode()).hexdigest()
        assert name == f"garage-claim-{digest}"
        assert wave(claim) <= -2
        found.add((data["secretName"], data["bucket"], data["access"]))
    assert found == CLAIMS
    owners = json.loads(
        (
            REPO / "projects/home-cluster/platform/garage/resources/bucket-owners.json"
        ).read_text()
    )
    for _, bucket, access in found:
        assert owners.get(bucket, {}).get("grimoire") in (access, "readwrite"), (
            bucket,
            access,
        )
    secrets = by_kind(storage, "Secret")
    assert set(secrets) == {secret for secret, _, _ in CLAIMS}
    role = by_kind(storage, "Role")["garage-init"]
    assert set(role["rules"][0]["resourceNames"]) == set(secrets)


def test_garage_admits_grimoire_runtime_and_databases_only():
    policy = read(
        "projects/home-cluster/platform/garage/resources/network-policy.yaml"
    )[0]
    s3 = next(
        rule
        for rule in policy["spec"]["ingress"]
        if rule["toPorts"][0]["ports"][0]["port"] == "3900"
    )
    grimoire = {
        frozenset(selector["matchLabels"].items())
        for selector in s3["fromEndpoints"]
        if selector.get("matchLabels", {}).get("k8s:io.kubernetes.pod.namespace")
        == "grimoire"
    }
    expected = [
        {"io.cilium.k8s.policy.serviceaccount": "grimoire-api"},
        {"io.cilium.k8s.policy.serviceaccount": "grimoire-worker"},
        {"io.cilium.k8s.policy.serviceaccount": "grimoire-object-copy"},
        {"cnpg.io/cluster": "grimoire"},
        {"cnpg.io/cluster": "grimoire-recovered"},
    ]
    assert grimoire == {
        frozenset({**labels, "k8s:io.kubernetes.pod.namespace": "grimoire"}.items())
        for labels in expected
    }


def test_logins_come_from_the_chart():
    setup = resources("setup.yaml")
    cluster = by_kind(resources("database.yaml"), "Cluster")["grimoire"]
    roles = cluster["spec"]["managed"]["roles"]
    placeholders = by_kind(setup, "Secret")
    assert {role["name"]: role["passwordSecret"]["name"] for role in roles} == {
        "grimoire_api": "grimoire-api-login",
        "grimoire_worker": "grimoire-worker-login",
        "grimoire_corpus": "grimoire-corpus-login",
    }
    for role in roles:
        assert role["login"] is True
        for attribute in (
            "superuser",
            "createdb",
            "createrole",
            "replication",
            "bypassrls",
        ):
            assert role[attribute] is False
        secret = placeholders[role["passwordSecret"]["name"]]
        assert secret["type"] == "kubernetes.io/basic-auth"
        assert secret["stringData"] == {"username": role["name"]}
    assert cluster["spec"]["bootstrap"]["initdb"]["owner"] == "grimoire_restore"
    assert cluster["spec"]["enableSuperuserAccess"] is False
    assert cluster["spec"]["priorityClassName"] == "factory-platform"

    jobs = by_kind(setup, "Job")
    assert wave(jobs["grimoire-db-init"]) < wave(cluster)
    backup = by_kind(resources("storage.yaml"), "Secret")["grimoire-backup-s3"]
    assert wave(backup) < wave(jobs["grimoire-db-init"])
    grants = jobs["grimoire-db-grants"]
    assert grants["metadata"]["annotations"]["argocd.argoproj.io/hook"] == "PostSync"
    pod = grants["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "grimoire-restore"
    container = pod["containers"][0]
    command = container["command"]
    assert "--single-transaction" in command
    # The factory's columns come first, so the grants cover them.
    assert command.index("--file=/scripts/schema.sql") < command.index(
        "--file=/scripts/grants.sql"
    )
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["PGUSER"] == "grimoire_restore"


def test_backups_are_scheduled_and_restorable():
    docs = resources("database.yaml")
    store = by_kind(docs, "Cluster")["grimoire"]["spec"]["backup"]["barmanObjectStore"]
    scheduled = by_kind(docs, "ScheduledBackup")["grimoire-daily"]["spec"]
    assert scheduled == {
        "schedule": "0 15 3 * * *",
        "immediate": True,
        "backupOwnerReference": "self",
        "method": "barmanObjectStore",
        "cluster": {"name": "grimoire"},
    }
    recovery = read(f"{DEPLOY}/recovery.yaml")[0]["spec"]
    source = recovery["externalClusters"][0]["barmanObjectStore"]
    assert recovery["bootstrap"]["recovery"]["source"] == source["serverName"]
    for key in ("destinationPath", "serverName", "endpointURL"):
        assert source[key] == store[key]
    assert source["s3Credentials"]["accessKeyId"]["name"] == "grimoire-recovery-s3"
    assert "backup" not in recovery


def test_application_deploys_recovery_from_the_runbook_step(tmp_path_factory):
    # README.md "Restore a backup", step 3: the child kustomization lists it.
    root = materialize(tmp_path_factory)
    add_resource(root / DEPLOY / "kustomization.yaml", "recovery.yaml")
    result = kustomize_build(root)
    assert result.returncode == 0, result.stderr
    docs = [doc for doc in yaml.safe_load_all(result.stdout) if doc]
    clusters = by_kind(docs, "Cluster")
    assert set(clusters) == {"grimoire", "grimoire-recovered"}
    assert clusters["grimoire-recovered"] == read(f"{DEPLOY}/recovery.yaml")[0]


def test_application_root_cannot_list_recovery_directly(tmp_path_factory):
    # The load restriction keeps files outside the Application's root out.
    root = materialize(tmp_path_factory)
    add_resource(
        root / APPLICATION_ROOT / "kustomization.yaml",
        "../../../grimoire/deploy/recovery.yaml",
    )
    result = kustomize_build(root)
    assert result.returncode != 0
    assert "is not in or below" in result.stderr


class FakeAPI:
    def __init__(self, secrets, key_after=0):
        self.secrets = secrets
        self.key_after = key_after
        self.puts = []

    def __call__(self, method, path, body=None):
        name = path.rsplit("/", 1)[1]
        assert path == f"/api/v1/namespaces/grimoire/secrets/{name}"
        if method == "PUT":
            self.puts.append(name)
            self.secrets[name] = body
            return body
        assert method == "GET"
        if name == "grimoire-backup-s3":
            if self.key_after:
                self.key_after -= 1
                return {"data": {}}
            return {"data": {"AWS_SECRET_ACCESS_KEY": "a2V5"}}
        return self.secrets[name]


def load_init(monkeypatch, api):
    path = ROOT / "resources/secret_init.py"
    spec = importlib.util.spec_from_file_location("grimoire_secret_init", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    monkeypatch.setattr(module, "call", api)
    return module


def decode(secret, key):
    return base64.b64decode(secret["data"][key]).decode()


def test_init_fills_missing_passwords_once(monkeypatch):
    kept = base64.b64encode(b"existing").decode()
    api = FakeAPI(
        {
            "grimoire-api-login": {"data": {}},
            "grimoire-corpus-login": {"data": {}},
            "grimoire-worker-login": {
                "data": {
                    "username": base64.b64encode(b"grimoire_worker").decode(),
                    "password": kept,
                }
            },
        },
        key_after=2,
    )
    init = load_init(monkeypatch, api)
    init.ensure_logins()
    init.wait_for_key(sleep=lambda _: None)
    assert api.puts == ["grimoire-api-login", "grimoire-corpus-login"]
    created = api.secrets["grimoire-api-login"]
    assert decode(created, "username") == "grimoire_api"
    assert len(decode(created, "password")) == 48
    assert api.secrets["grimoire-worker-login"]["data"]["password"] == kept
    assert api.key_after == 0

    init.ensure_logins()
    assert api.puts == ["grimoire-api-login", "grimoire-corpus-login"]


def test_the_issuer_rewrite_moves_only_hub_identities(rendered):
    # HOME-1841: the hub identities move to the factory Authentik issuer,
    # whose grimoire provider sends the account's email as the subject.
    job = by_kind(rendered, "Job")["grimoire-issuer-rewrite"]
    pod = job["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "grimoire-restore"
    assert pod["automountServiceAccountToken"] is False
    (container,) = pod["containers"]
    assert container["command"][-1] == "--file=/scripts/issuer.sql"
    assert "--single-transaction" in container["command"]
    env = {item["name"]: item.get("value") for item in container["env"]}
    assert env["PGUSER"] == "grimoire_restore"
    (script,) = [
        doc
        for doc in rendered
        if doc["kind"] == "ConfigMap"
        and doc["metadata"]["name"].startswith("grimoire-db-setup-")
    ]
    volumes = {volume["name"]: volume for volume in pod["volumes"]}
    assert volumes["scripts"]["configMap"]["name"] == script["metadata"]["name"]
    sql = script["data"]["issuer.sql"]
    statements = [
        " ".join(line for line in part.split("\n") if not line.startswith("--"))
        for part in sql.split(";")
    ]
    updates = [s.split() for s in statements if "UPDATE" in s]
    assert updates == [
        [
            "UPDATE",
            "grimoire.app_user",
            "SET",
            "issuer",
            "=",
            "'https://factory-auth.jomcgi.dev/application/o/grimoire/',",
            "subject",
            "=",
            "email",
            "WHERE",
            "issuer",
            "=",
            "'https://auth.jomcgi.dev/application/o/grimoire/'",
            # A legacy "@username" label is no mailbox: the row keeps its
            # hub identity and the log counts it.
            "AND",
            "email",
            "NOT",
            "LIKE",
            "'@%'",
        ]
    ]
    assert "hub_label_rows_skipped" in sql
    # Nothing else writes.
    for word in ("DELETE", "INSERT", "ALTER", "DROP", "TRUNCATE"):
        assert word not in sql.upper().replace("UPDATE", ""), word


def test_the_schema_step_only_adds_the_factory_schema_objects(rendered):
    # HOME-1859: filed feedback stores its itsaplan issue. HOME-1861: a
    # campaign stores its book adventure. HOME-1837: fact_extraction_job queues
    # per-viewer extraction jobs. HOME-2069: chunk_extraction_attempt holds a
    # chunk's next extraction time. The grants Job applies each change after
    # every sync; a table a restore has not made is skipped.
    (script,) = [
        doc
        for doc in rendered
        if doc["kind"] == "ConfigMap"
        and doc["metadata"]["name"].startswith("grimoire-db-setup-")
    ]
    code = [
        line.strip()
        for line in script["data"]["schema.sql"].splitlines()
        if line.strip() and not line.strip().startswith("--")
    ]
    assert code == [
        "DO $schema$",
        "BEGIN",
        "IF to_regclass('grimoire.feedback') IS NOT NULL THEN",
        "ALTER TABLE grimoire.feedback ADD COLUMN IF NOT EXISTS tracker_issue_id bigint;",
        "END IF;",
        "END",
        "$schema$;",
        "DO $adventure$",
        "BEGIN",
        "IF to_regclass('grimoire.campaign') IS NOT NULL",
        "AND to_regclass('grimoire.adventure') IS NOT NULL THEN",
        "ALTER TABLE grimoire.campaign",
        "ADD COLUMN IF NOT EXISTS adventure_id uuid REFERENCES grimoire.adventure (id);",
        "END IF;",
        "END",
        "$adventure$;",
        "DO $fact_queue$",
        "BEGIN",
        "IF to_regclass('grimoire.campaign') IS NOT NULL",
        "AND to_regclass('grimoire.game_session') IS NOT NULL THEN",
        "CREATE TABLE IF NOT EXISTS grimoire.fact_extraction_job (",
        "name text PRIMARY KEY,",
        "campaign_id uuid NOT NULL REFERENCES grimoire.campaign (id) ON DELETE CASCADE,",
        "session_id uuid NOT NULL REFERENCES grimoire.game_session (id) ON DELETE CASCADE,",
        "viewer_key text NOT NULL,",
        "status text NOT NULL DEFAULT 'queued',",
        "attempts integer NOT NULL DEFAULT 0,",
        "claimed_by text,",
        "claimed_at timestamptz,",
        "finished_at timestamptz,",
        "summary text,",
        "created_at timestamptz NOT NULL DEFAULT now(),",
        "CONSTRAINT fact_extraction_job_status_chk CHECK (status IN ('queued', 'done', 'failed'))",
        ");",
        "CREATE INDEX IF NOT EXISTS fact_extraction_job_status_idx",
        "ON grimoire.fact_extraction_job (status, created_at);",
        "END IF;",
        "END",
        "$fact_queue$;",
        "DO $extraction_attempt$",
        "BEGIN",
        "IF to_regclass('grimoire.knowledge_chunk') IS NOT NULL THEN",
        "CREATE TABLE IF NOT EXISTS grimoire.chunk_extraction_attempt (",
        "chunk_id uuid NOT NULL REFERENCES grimoire.knowledge_chunk (id) ON DELETE CASCADE,",
        "model text NOT NULL,",
        "prompt_version text NOT NULL,",
        "attempts integer NOT NULL,",
        "retry_at timestamptz NOT NULL,",
        "PRIMARY KEY (chunk_id, model, prompt_version)",
        ");",
        "END IF;",
        "END",
        "$extraction_attempt$;",
        "DO $dm_notes$",
        "BEGIN",
        "IF to_regclass('grimoire.note') IS NOT NULL",
        "AND NOT EXISTS (",
        "SELECT 1 FROM pg_constraint",
        "WHERE conrelid = to_regclass('grimoire.note')",
        "AND conname = 'note_kind_chk'",
        "AND pg_get_constraintdef(oid) ~ $re$'character'[^)]*'party'[^)]*'dm'$re$",
        ") THEN",
        "ALTER TABLE grimoire.note",
        "DROP CONSTRAINT IF EXISTS note_kind_chk,",
        "ADD CONSTRAINT note_kind_chk CHECK (kind IN ('character', 'party', 'dm'));",
        "END IF;",
        "IF to_regclass('grimoire.embedding') IS NOT NULL",
        "AND NOT EXISTS (",
        "SELECT 1 FROM pg_constraint",
        "WHERE conrelid = to_regclass('grimoire.embedding')",
        "AND conname = 'embedding_play_audience_chk'",
        "AND pg_get_constraintdef(oid) ~ $re$'character'[^)]*'party'[^)]*'dm'$re$",
        ") THEN",
        "ALTER TABLE grimoire.embedding",
        "DROP CONSTRAINT IF EXISTS embedding_play_audience_chk,",
        "ADD CONSTRAINT embedding_play_audience_chk CHECK (",
        "(embeddable_kind IN ('entity', 'chunk') AND campaign_id IS NULL",
        "AND audience IS NULL AND audience_pc_ids IS NULL AND dm_readable IS NULL)",
        "OR (embeddable_kind IN ('note', 'event', 'transcript', 'fact')",
        "AND campaign_id IS NOT NULL AND audience IS NOT NULL",
        "AND audience_pc_ids IS NOT NULL AND (",
        "(embeddable_kind = 'note' AND audience IN ('character', 'party', 'dm')",
        "AND dm_readable IS NOT NULL)",
        "OR (embeddable_kind IN ('event', 'transcript')",
        "AND audience IN ('table', 'dm', 'pcs'))",
        "OR (embeddable_kind = 'fact' AND audience IN ('table', 'pcs')",
        "AND author_member_id IS NULL AND dm_readable IS NULL)",
        "))",
        ");",
        "END IF;",
        "END",
        "$dm_notes$;",
    ]


def test_grants_sql_keeps_grimoire_chat_isolated_to_grimoire_api(rendered):
    (script,) = [
        doc
        for doc in rendered
        if doc["kind"] == "ConfigMap"
        and doc["metadata"]["name"].startswith("grimoire-db-setup-")
    ]
    sql = script["data"]["grants.sql"]
    assert "IF schema_name = 'grimoire_chat' THEN" in sql
    assert "IN SCHEMA grimoire" in sql
    assert "FROM grimoire_worker, grimoire_corpus" in sql
