"""Exercise temporal-db manifests, RBAC, network policies, and secret_init."""

import base64
import copy
import importlib.util
from pathlib import Path
from unittest.mock import Mock, mock_open, patch
from urllib.parse import parse_qs, urlsplit

import pytest
import yaml

ROOT = Path(__file__).resolve().parent


def read(path):
    return list(yaml.safe_load_all((ROOT / path).read_text()))


def encode(value):
    return base64.b64encode(value.encode()).decode()


def decode(value):
    return base64.b64decode(value).decode()


class SecretAPI:
    """Serve manifest placeholders, enforcing temporal-db-setup's bound Roles."""

    def __init__(self):
        documents = read("resources/setup.yaml") + read("factory/secrets.yaml")
        self.secrets = {}
        self.permissions = set()
        self.writes = []
        subject = {
            "kind": "ServiceAccount",
            "name": "temporal-db-setup",
            "namespace": "temporal-db",
        }
        bound_roles = {
            (doc["metadata"]["namespace"], doc["roleRef"]["name"])
            for doc in documents
            if doc["kind"] == "RoleBinding"
            and doc["roleRef"]["kind"] == "Role"
            and subject in doc["subjects"]
        }
        for doc in documents:
            key = (doc["metadata"]["namespace"], doc["metadata"]["name"])
            if doc["kind"] == "Secret":
                secret = copy.deepcopy(doc)
                secret["data"] = {
                    name: encode(value)
                    for name, value in secret.pop("stringData", {}).items()
                }
                self.secrets[key] = secret
            elif doc["kind"] == "Role" and key in bound_roles:
                for rule in doc["rules"]:
                    if rule["resources"] == ["objectstores"]:
                        for name in rule.get("resourceNames", ["*"]):
                            for verb in rule["verbs"]:
                                self.permissions.add((key[0], name, verb))
                        continue
                    assert rule["apiGroups"] == [""]
                    assert rule["resources"] == ["secrets"]
                    for name in rule["resourceNames"]:
                        for verb in rule["verbs"]:
                            self.permissions.add((key[0], name, verb))
        self.secrets[("temporal-db", "temporal-db-s3")]["data"] = {
            "AWS_SECRET_ACCESS_KEY": encode("fake-backup-key"),
            "BUCKET": encode("temporal-db-backups"),
        }

    def call(self, method, path, body=None):
        if "/objectstores" in path:
            name = urlsplit(path).path.rsplit("/", 1)[1]
            assert method == "PATCH"
            assert parse_qs(urlsplit(path).query) == {
                "fieldManager": ["temporal-db-init"]
            }
            for verb in ("patch", "create"):
                assert ("temporal-db", name, verb) in self.permissions, (
                    "RBAC denies ObjectStore"
                )
            assert body["metadata"]["name"] == name
            self.store = copy.deepcopy(body)
            return self.store
        key = (path.split("/")[4], path.rsplit("/", 1)[1])
        verb = {"GET": "get", "PUT": "update"}[method]
        assert (*key, verb) in self.permissions, f"RBAC denies {verb} {key}"
        if method == "GET":
            return copy.deepcopy(self.secrets.get(key))
        assert key in self.secrets, "ArgoCD must create the placeholder first"
        assert (body["metadata"]["namespace"], body["metadata"]["name"]) == key
        self.secrets[key] = copy.deepcopy(body)
        self.writes.append(key)
        return copy.deepcopy(body)


@pytest.fixture
def provisioning(monkeypatch):
    monkeypatch.setenv("KUBERNETES_SERVICE_HOST", "kubernetes")
    monkeypatch.setenv("KUBERNETES_SERVICE_PORT", "443")
    spec = importlib.util.spec_from_file_location(
        "temporal_db_secret_init", ROOT / "resources/secret_init.py"
    )
    script = importlib.util.module_from_spec(spec)
    with (
        patch("builtins.open", mock_open(read_data="fake-service-account-token")),
        patch("ssl.create_default_context"),
    ):
        spec.loader.exec_module(script)
    api = SecretAPI()
    monkeypatch.setattr(script, "call", api.call)
    monkeypatch.setattr(script.secrets, "token_hex", Mock(return_value="a" * 48))
    return script, api


def test_provisioning_preserves_password_and_reruns_without_writes(
    provisioning, capsys
):
    script, api = provisioning
    script.main("init")
    assert api.writes == [("temporal-db", "temporal-db-login")]
    script.secrets.token_hex.assert_called_once_with(24)

    login_data = api.secrets[("temporal-db", "temporal-db-login")]["data"]
    assert decode(login_data["username"]) == "temporal"
    password = decode(login_data["password"])
    assert password == "a" * 48
    assert (
        "DATABASE_URL"
        not in api.secrets[("factory", "temporal-db-credentials")]["data"]
    )

    api.writes.clear()
    script.main("connections")
    assert api.writes == [("factory", "temporal-db-credentials")]
    creds = {
        k: decode(v)
        for k, v in api.secrets[("factory", "temporal-db-credentials")]["data"].items()
    }
    assert creds["POSTGRES_HOST"] == "temporal-db-rw.temporal-db.svc"
    assert creds["POSTGRES_PORT"] == "5432"
    assert creds["POSTGRES_USER"] == "temporal"
    assert creds["POSTGRES_PASSWORD"] == password
    assert creds["TEMPORAL_DB"] == "temporal"
    assert creds["TEMPORAL_VISIBILITY_DB"] == "temporal_visibility"
    for key, db in (
        ("DATABASE_URL", "/temporal"),
        ("VISIBILITY_DATABASE_URL", "/temporal_visibility"),
    ):
        url = urlsplit(creds[key])
        assert url.scheme == "postgres"
        assert url.username == "temporal"
        assert url.password == password
        assert url.hostname == "temporal-db-rw.temporal-db.svc"
        assert url.port == 5432
        assert url.path == db
        assert parse_qs(url.query) == {"sslmode": ["require"]}

    snapshot = copy.deepcopy(api.secrets)
    api.writes.clear()
    script.main("init")
    script.main("connections")
    assert api.secrets == snapshot
    assert api.writes == []
    assert script.secrets.token_hex.call_count == 1
    assert password not in capsys.readouterr().out


def test_connections_wait_for_factory_placeholder(provisioning, monkeypatch):
    script, api = provisioning
    target = ("factory", "temporal-db-credentials")
    placeholder = api.secrets.pop(target)
    sleep = Mock(side_effect=lambda _: api.secrets.update({target: placeholder}))
    monkeypatch.setattr(script.time, "sleep", sleep)
    script.main("connections")
    sleep.assert_called_once_with(10)
    assert "DATABASE_URL" in api.secrets[target]["data"]


def test_connections_repair_stale_credentials_without_rotating_login(provisioning):
    script, api = provisioning
    script.main("connections")
    login = copy.deepcopy(api.secrets[("temporal-db", "temporal-db-login")])
    api.secrets[("factory", "temporal-db-credentials")]["data"] = {
        "DATABASE_URL": encode("stale")
    }
    api.writes.clear()
    script.main("connections")
    assert api.secrets[("temporal-db", "temporal-db-login")] == login
    assert api.writes == [("factory", "temporal-db-credentials")]
    assert script.secrets.token_hex.call_count == 1


def test_cluster_configuration_and_no_superuser():
    documents = read("resources/cluster.yaml")
    cluster = next(doc for doc in documents if doc["kind"] == "Cluster")
    spec = cluster["spec"]

    assert cluster["metadata"]["namespace"] == "temporal-db"
    assert cluster["metadata"]["annotations"]["argocd.argoproj.io/sync-options"] == (
        "Prune=false,Delete=false"
    )
    assert spec["instances"] == 2
    assert spec["imageName"].startswith("ghcr.io/cloudnative-pg/postgresql:16.")
    assert "@sha256:" in spec["imageName"]
    assert spec["enableSuperuserAccess"] is False
    assert spec["priorityClassName"] == "factory-platform"
    assert spec["smartShutdownTimeout"] == 15
    assert spec["affinity"] == {
        "enablePodAntiAffinity": True,
        "podAntiAffinityType": "required",
        "topologyKey": "kubernetes.io/hostname",
    }
    assert spec["storage"] == {"size": "5Gi", "storageClass": "local-path"}
    assert spec["resources"] == {
        "requests": {"cpu": "50m", "memory": "512Mi"},
        "limits": {"memory": "1Gi"},
    }
    assert spec["postgresql"]["parameters"] == {
        "synchronous_commit": "local",
        "wal_compression": "zstd",
        "checkpoint_timeout": "15min",
    }
    assert spec["bootstrap"]["initdb"] == {
        "database": "temporal",
        "owner": "temporal",
        "secret": {"name": "temporal-db-login"},
    }

    (role,) = spec["managed"]["roles"]
    assert role["name"] == "temporal"
    assert role["ensure"] == "present"
    assert role["login"] is True
    assert role["inherit"] is False
    for capability in (
        "superuser",
        "createdb",
        "createrole",
        "replication",
        "bypassrls",
    ):
        assert role[capability] is False
    assert role["passwordSecret"] == {"name": "temporal-db-login"}

    databases = {
        doc["spec"]["name"]: doc for doc in documents if doc["kind"] == "Database"
    }
    assert set(databases) == {"temporal_visibility"}
    vis = databases["temporal_visibility"]
    assert vis["spec"]["owner"] == "temporal"
    assert vis["spec"]["cluster"]["name"] == "temporal-db"
    assert vis["spec"]["ensure"] == "present"
    assert vis["spec"]["databaseReclaimPolicy"] == "retain"
    assert vis["metadata"]["annotations"]["argocd.argoproj.io/sync-options"] == (
        "Prune=false,Delete=false"
    )


def test_a_replica_that_missed_writes_does_not_become_the_primary():
    cluster = next(
        doc for doc in read("resources/cluster.yaml") if doc["kind"] == "Cluster"
    )
    postgresql = cluster["spec"]["postgresql"]
    assert postgresql["synchronous"] == {
        "method": "any",
        # The operator refuses a number that is not below instances.
        "number": cluster["spec"]["instances"] - 1,
        # The default, required, stops all writes while the replica is away.
        "dataDurability": "preferred",
        "failoverQuorum": True,
    }
    # Commits do not wait for the replica.
    assert postgresql["parameters"]["synchronous_commit"] == "local"


def test_backup_plugin_and_objectstore(provisioning):
    script, api = provisioning
    script.main("init")
    docs = {doc["kind"]: doc for doc in read("resources/cluster.yaml")}
    cluster = docs["Cluster"]["spec"]
    assert "backup" not in cluster
    (plugin,) = cluster["plugins"]
    store = api.store
    assert plugin["name"] == "barman-cloud.cloudnative-pg.io"
    assert plugin["enabled"] is True
    assert plugin["isWALArchiver"] is True
    assert plugin["parameters"] == {
        "barmanObjectName": store["metadata"]["name"],
        "serverName": "temporal-db-v1",
    }
    assert store["metadata"]["name"] == "temporal-db-backups"
    assert store["spec"]["retentionPolicy"] == "3d"
    assert urlsplit(store["spec"]["configuration"]["destinationPath"]) == (
        "s3",
        "temporal-db-backups",
        "/",
        "",
        "",
    )
    schedule = docs["ScheduledBackup"]["spec"]
    assert schedule["method"] == "plugin"
    assert schedule["pluginConfiguration"]["name"] == plugin["name"]


def test_setup_cannot_apply_another_store(provisioning):
    _, api = provisioning
    assert ("temporal-db", "*", "create") not in api.permissions
    with pytest.raises(AssertionError, match="RBAC denies ObjectStore"):
        api.call(
            "PATCH",
            "/apis/barmancloud.cnpg.io/v1/namespaces/temporal-db/objectstores/other?fieldManager=temporal-db-init",
            {"metadata": {"name": "other"}},
        )


@pytest.mark.parametrize(
    "namespace,name,port,allowed",
    [
        ("factory", "temporal-server", "5432", True),
        ("factory", "temporal-server", "8000", False),
        ("other", "temporal-server", "5432", False),
        ("factory", "factory-connector", "5432", False),
        ("factory", "factory-artifacts", "5432", False),
        ("factory", "unrelated", "5432", False),
        ("cnpg-system", "cloudnative-pg", "8000", True),
        ("cnpg-system", "cloudnative-pg", "5432", False),
    ],
)
def test_database_ingress_is_scoped_to_temporal_server(namespace, name, port, allowed):
    policy = read("resources/network-policy.yaml")[0]
    labels = {
        "k8s:io.kubernetes.pod.namespace": namespace,
        "app.kubernetes.io/name": name,
    }
    assert policy["metadata"]["namespace"] == "temporal-db"
    assert policy["spec"]["endpointSelector"]["matchLabels"] == {
        "cnpg.io/cluster": "temporal-db"
    }
    permitted = any(
        any(
            endpoint["matchLabels"].items() <= labels.items()
            for endpoint in rule["fromEndpoints"]
        )
        and any(
            entry == {"port": port, "protocol": "TCP"}
            for group in rule["toPorts"]
            for entry in group["ports"]
        )
        for rule in policy["spec"]["ingress"]
    )
    assert permitted is allowed


def test_applications_preserve_secrets_and_data():
    for filename in ("application.yaml", "application-factory.yaml"):
        (app,) = read(filename)
        assert app["metadata"]["annotations"]["argocd.argoproj.io/sync-options"] == (
            "Prune=false,Delete=false"
        )
        assert (
            "RespectIgnoreDifferences=true" in app["spec"]["syncPolicy"]["syncOptions"]
        )
        assert any(
            diff["kind"] == "Secret" and "/data" in diff["jsonPointers"]
            for diff in app["spec"]["ignoreDifferences"]
        )
