"""Exercise factory-db's initializer using its Secret and RBAC manifests."""

import base64
import copy
import importlib.util
from pathlib import Path
from unittest.mock import Mock, mock_open, patch
from urllib.parse import parse_qs, urlsplit

import pytest
import yaml

ROOT = Path(__file__).resolve().parent
# (login Secret, login role, client namespace, connection-string Secret there)
LOGINS = [
    ("factory-db-itsaplan-login", "itsaplan", "factory", "factory-itsaplan-db"),
    (
        "factory-db-connector-login",
        "factory_connector",
        "factory",
        "factory-connector-db",
    ),
    ("factory-db-reviewer-login", "factory_reviewer", "factory", "factory-reviewer-db"),
    ("factory-db-hindsight-login", "factory_hindsight", "hindsight", "hindsight-db"),
    (
        "factory-db-discord-hindsight-login",
        "factory_discord_hindsight",
        "hindsight-discord",
        "hindsight-db",
    ),
    (
        "factory-db-broker-accounting-login",
        "factory_broker_accounting",
        "factory",
        "factory-broker-accounting-db",
    ),
    (
        "factory-db-storyboard-login",
        "factory_storyboard",
        "factory",
        "factory-storyboard-db",
    ),
    ("factory-db-reaper-login", "factory_reaper", "factory", "factory-reaper-db"),
    (
        "factory-db-leaderboard-login",
        "factory_leaderboard",
        "factory",
        "factory-leaderboard-db",
    ),
    (
        "factory-db-webhook-login",
        "factory_webhook",
        "factory",
        "factory-webhook-db",
    ),
    # Bosun's message archive (HOME-909): the bridge's login and
    # bosun-history's SELECT-only login.
    (
        "factory-db-discord-archive-login",
        "factory_discord_archive",
        "factory-discord",
        "discord-archive-db",
    ),
    (
        "factory-db-discord-archive-reader-login",
        "factory_discord_archive_reader",
        "factory-discord",
        "discord-archive-reader-db",
    ),
    # Bosun's factory requests (HOME-941).
    (
        "factory-db-bosun-requests-login",
        "factory_bosun_requests",
        "factory-discord",
        "bosun-requests-db",
    ),
    # The connector's check of Joe's triage decisions (HOME-386).
    (
        "factory-db-connector-archive-login",
        "factory_connector_archive",
        "factory",
        "factory-connector-archive-db",
    ),
    # factory-observe's triage tool (HOME-386).
    (
        "factory-db-observe-login",
        "factory_observe",
        "factory-discord",
        "factory-observe-db",
    ),
    # factory-observe's factory_sql (HOME-1170): the normal and gloves-off
    # agents' read-all logins.
    (
        "factory-db-bosun-reader-login",
        "bosun_reader",
        "factory-discord",
        "bosun-reader-db",
    ),
    (
        "factory-db-bosun-gloves-reader-login",
        "bosun_gloves_reader",
        "factory-discord",
        "bosun-gloves-reader-db",
    ),
    # factory_sql for the coder, reviewer and planner agents (HOME-1163).
    (
        "factory-db-factory-reader-login",
        "factory_reader",
        "factory-discord",
        "factory-reader-db",
    ),
    # history_sql (HOME-909): one login per Discord server.
    (
        "factory-db-discord-sql-185442367703220224-login",
        "factory_discord_sql_185442367703220224",
        "factory-discord",
        "discord-sql-185442367703220224-db",
    ),
    (
        "factory-db-discord-sql-1290668195249917964-login",
        "factory_discord_sql_1290668195249917964",
        "factory-discord",
        "discord-sql-1290668195249917964-db",
    ),
    (
        "factory-db-discord-sql-1501965852042330302-login",
        "factory_discord_sql_1501965852042330302",
        "factory-discord",
        "discord-sql-1501965852042330302-db",
    ),
    (
        "factory-db-discord-sql-1512814732392927463-login",
        "factory_discord_sql_1512814732392927463",
        "factory-discord",
        "discord-sql-1512814732392927463-db",
    ),
    (
        "factory-db-discord-sql-1579434484175208529-login",
        "factory_discord_sql_1579434484175208529",
        "factory-discord",
        "discord-sql-1579434484175208529-db",
    ),
    # Factory v2 (v2-architecture.md): owner and non-owner RLS logins.
    (
        "factory-db-v2-owner-login",
        "factory_v2",
        "factory",
        "factory-db-v2-owner",
    ),
    (
        "factory-db-v2-artifacts-login",
        "factory_v2_artifacts",
        "factory",
        "factory-db-v2-artifacts",
    ),
    (
        "factory-db-v2-intsec-login",
        "factory_v2_intsec",
        "factory",
        "factory-db-v2-intsec",
    ),
    (
        "factory-db-v2-worker-login",
        "factory_v2_worker",
        "factory",
        "factory-db-v2-worker",
    ),
]
EXTRA_CONNECTIONS = [
    (
        "factory-db-broker-accounting-login",
        "factory_broker_accounting",
        "factory_v2",
        "factory",
        "factory-db-v2-broker-accounting",
    ),
]
# These logins share another login's database and own none.
DATABASES = {
    "factory_broker_accounting": "factory_connector",
    "factory_storyboard": "factory_connector",
    "factory_reaper": "factory_connector",
    "factory_leaderboard": "factory_connector",
    "factory_webhook": "factory_connector",
    "factory_discord_archive_reader": "factory_discord_archive",
    "factory_bosun_requests": "factory_connector",
    "factory_observe": "factory_connector",
    "bosun_reader": "factory_connector",
    "bosun_gloves_reader": "factory_connector",
    "factory_reader": "factory_connector",
    "factory_connector_archive": "factory_discord_archive",
    "factory_discord_sql_185442367703220224": "factory_discord_archive",
    "factory_discord_sql_1290668195249917964": "factory_discord_archive",
    "factory_discord_sql_1501965852042330302": "factory_discord_archive",
    "factory_discord_sql_1512814732392927463": "factory_discord_archive",
    "factory_discord_sql_1579434484175208529": "factory_discord_archive",
    "factory_v2_artifacts": "factory_v2",
    "factory_v2_intsec": "factory_v2",
    "factory_v2_worker": "factory_v2",
}
REVIEWER_LOGIN = ("factory-db", "factory-db-reviewer-login")
REVIEWER_CONNECTION = ("factory", "factory-reviewer-db")
# Each client's placeholders and the Role that lets factory-db-setup fill them.
CLIENT_SECRETS = [
    "factory/secrets.yaml",
    "../../hindsight/resources/secrets.yaml",
    "../../hindsight-discord/resources/secrets.yaml",
    "discord/secrets.yaml",
]


def read(path):
    return list(yaml.safe_load_all((ROOT / path).read_text()))


def encode(value):
    return base64.b64encode(value.encode()).decode()


class SecretAPI:
    """Serve manifest placeholders, enforcing the setup account's bound Roles."""

    def __init__(self):
        documents = read("resources/setup.yaml")
        for path in CLIENT_SECRETS:
            documents += read(path)
        self.secrets = {}
        self.permissions = set()
        self.writes = []
        subject = {
            "kind": "ServiceAccount",
            "name": "factory-db-setup",
            "namespace": "factory-db",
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
        self.secrets[("factory-db", "factory-db-s3")]["data"] = {
            "AWS_SECRET_ACCESS_KEY": encode("fake-backup-key"),
            "BUCKET": encode("factory-db-backups"),
        }

    def call(self, method, path, body=None):
        if "/objectstores" in path:
            name = urlsplit(path).path.rsplit("/", 1)[1]
            assert method == "PATCH"
            assert parse_qs(urlsplit(path).query) == {
                "fieldManager": ["factory-db-init"]
            }
            for verb in ("patch", "create"):
                assert ("factory-db", name, verb) in self.permissions, (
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
        "factory_db_secret_init", ROOT / "resources/secret_init.py"
    )
    script = importlib.util.module_from_spec(spec)
    with (
        patch("builtins.open", mock_open(read_data="fake-service-account-token")),
        patch("ssl.create_default_context"),
    ):
        spec.loader.exec_module(script)
    api = SecretAPI()
    monkeypatch.setattr(script, "call", api.call)
    monkeypatch.setattr(script.secrets, "token_hex", Mock(return_value="c" * 48))
    return script, api


@pytest.mark.parametrize(
    "existing_count",
    [0, 2, 4, 5],
    ids=["fresh", "later-logins", "discord", "accounting"],
)
def test_provisioning_preserves_passwords_and_reruns_without_writes(
    provisioning, existing_count, capsys
):
    script, api = provisioning
    old_passwords = {}
    if existing_count:
        for index, (name, login, namespace, target) in enumerate(
            LOGINS[:existing_count]
        ):
            old_passwords[name] = str(index + 1) * 48
            api.secrets[("factory-db", name)]["data"]["password"] = encode(
                old_passwords[name]
            )
            url = (
                f"postgres://{login}:{old_passwords[name]}@"
                f"factory-db-rw.factory-db.svc:5432/{DATABASES.get(login, login)}?sslmode=require"
            )
            api.secrets[(namespace, target)]["data"] = {"DATABASE_URL": encode(url)}

    script.main("init")
    assert set(api.writes) == {
        ("factory-db", name) for name, _, _, _ in LOGINS[existing_count:]
    }
    script.secrets.token_hex.assert_called_with(24)
    assert script.secrets.token_hex.call_count == len(LOGINS) - existing_count
    passwords = {}
    for name, login, _, _ in LOGINS:
        data = api.secrets[("factory-db", name)]["data"]
        assert base64.b64decode(data["username"]).decode() == login
        passwords[name] = base64.b64decode(data["password"]).decode()
        assert passwords[name] == old_passwords.get(name, "c" * 48)
    for _, _, namespace, target in LOGINS[existing_count:]:
        assert "DATABASE_URL" not in api.secrets[(namespace, target)]["data"]
    for _, _, _, namespace, target in EXTRA_CONNECTIONS:
        assert "DATABASE_URL" not in api.secrets[(namespace, target)]["data"]

    api.writes.clear()
    script.main("connections")
    assert set(api.writes) == {
        (namespace, target) for _, _, namespace, target in LOGINS[existing_count:]
    } | {(namespace, target) for _, _, _, namespace, target in EXTRA_CONNECTIONS}
    expected_connections = [
        (name, login, DATABASES.get(login, login), namespace, target)
        for name, login, namespace, target in LOGINS
    ] + list(EXTRA_CONNECTIONS)
    for name, login, database, namespace, target in expected_connections:
        data = api.secrets[(namespace, target)]["data"]
        assert set(data) == {"DATABASE_URL"}
        url = urlsplit(base64.b64decode(data["DATABASE_URL"]).decode())
        assert url.scheme == "postgres"
        assert url.username == login
        assert url.password == passwords[name]
        assert url.hostname == "factory-db-rw.factory-db.svc"
        assert url.port == 5432
        assert url.path == f"/{database}"
        assert parse_qs(url.query) == {"sslmode": ["require"]}

    snapshot = copy.deepcopy(api.secrets)
    api.writes.clear()
    script.main("init")
    script.main("connections")
    assert api.secrets == snapshot
    assert api.writes == []
    assert script.secrets.token_hex.call_count == len(LOGINS) - existing_count
    output = capsys.readouterr().out
    assert all(password not in output for password in passwords.values())


def test_connections_wait_for_the_other_application(provisioning, monkeypatch):
    script, api = provisioning
    placeholder = api.secrets.pop(REVIEWER_CONNECTION)
    sleep = Mock(
        side_effect=lambda _: api.secrets.update({REVIEWER_CONNECTION: placeholder})
    )
    monkeypatch.setattr(script.time, "sleep", sleep)
    script.main("connections")
    sleep.assert_called_once_with(10)
    assert set(api.secrets[REVIEWER_CONNECTION]["data"]) == {"DATABASE_URL"}


def test_connections_repair_a_stale_url_without_rotating_login(provisioning):
    script, api = provisioning
    script.main("connections")
    login = copy.deepcopy(api.secrets[REVIEWER_LOGIN])
    api.secrets[REVIEWER_CONNECTION]["data"] = {"DATABASE_URL": encode("stale")}
    api.writes.clear()
    script.main("connections")
    assert api.secrets[REVIEWER_LOGIN] == login
    assert api.writes == [REVIEWER_CONNECTION]
    assert script.secrets.token_hex.call_count == len(LOGINS)


def test_managed_roles_and_databases_use_the_provisioned_logins():
    documents = read("resources/cluster.yaml")
    cluster = next(doc for doc in documents if doc["kind"] == "Cluster")
    roles = {role["name"]: role for role in cluster["spec"]["managed"]["roles"]}
    for secret, login, _, _ in LOGINS:
        assert roles[login]["login"] is True
        assert roles[login]["ensure"] == "present"
        assert roles[login]["passwordSecret"]["name"] == secret
    databases = {
        doc["spec"]["name"]: doc for doc in documents if doc["kind"] == "Database"
    }
    assert "factory_broker_accounting" not in databases
    broker = roles["factory_broker_accounting"]
    assert broker["inherit"] is False
    for capability in (
        "superuser",
        "createdb",
        "createrole",
        "replication",
        "bypassrls",
    ):
        assert broker[capability] is False
    assert not broker.get("inRoles")
    for _, login, _, _ in LOGINS[1:]:
        if login in DATABASES:
            continue
        database = databases[login]
        assert database["spec"]["owner"] == login
        assert database["spec"]["cluster"]["name"] == cluster["metadata"]["name"]
        assert database["spec"]["ensure"] == "present"
        assert database["spec"]["databaseReclaimPolicy"] == "retain"
        assert database["metadata"]["namespace"] == "factory-db"
        annotations = database["metadata"]["annotations"]
        assert annotations["argocd.argoproj.io/sync-wave"] == "1"
        assert annotations["argocd.argoproj.io/sync-options"] == (
            "Prune=false,Delete=false"
        )
    # Hindsight's migrations need both in public, and vector needs a superuser.
    for name in ("factory_hindsight", "factory_discord_hindsight"):
        assert databases[name]["spec"]["extensions"] == [
            {"name": extension, "ensure": "present", "schema": "public"}
            for extension in ("vector", "pg_trgm")
        ]


def test_history_sql_logins_cover_the_discord_servers():
    """One history_sql login per bridge.policy.guilds server, each only in the group."""
    values = yaml.safe_load((ROOT / "../../factory/deploy/values.yaml").read_text())
    guilds = set(values["discord"]["bridge"]["policy"]["guilds"])
    prefix = "factory_discord_sql_"
    logins = {login for _, login, _, _ in LOGINS if login.startswith(prefix)}
    assert logins == {prefix + guild for guild in guilds}
    cluster = next(
        doc for doc in read("resources/cluster.yaml") if doc["kind"] == "Cluster"
    )
    roles = {role["name"]: role for role in cluster["spec"]["managed"]["roles"]}
    group = roles["factory_discord_sql"]
    assert group["login"] is False
    assert not group.get("inRoles")
    for login in logins:
        role = roles[login]
        assert role["inRoles"] == ["factory_discord_sql"]
        assert DATABASES[login] == "factory_discord_archive"
        for capability in (
            "superuser",
            "createdb",
            "createrole",
            "replication",
            "bypassrls",
        ):
            assert role[capability] is False


def test_factory_sql_logins_hold_no_role_and_skip_two_databases():
    """factory_sql's logins (HOME-1170): explicit grants only, never pg_read_all_data."""
    cluster = next(
        doc for doc in read("resources/cluster.yaml") if doc["kind"] == "Cluster"
    )
    roles = {role["name"]: role for role in cluster["spec"]["managed"]["roles"]}
    # pg_read_all_data also reads pg_authid's password verifiers.
    assert not [
        name
        for name, role in roles.items()
        if "pg_read_all_data" in (role.get("inRoles") or [])
    ]
    hba = cluster["spec"]["postgresql"]["pg_hba"]
    # factory_reader (HOME-1163) is the factory agents' login.
    for login in ("bosun_reader", "bosun_gloves_reader", "factory_reader"):
        role = roles[login]
        assert not role.get("inRoles")
        assert role["inherit"] is False
        for capability in (
            "superuser",
            "createdb",
            "createrole",
            "replication",
            "bypassrls",
        ):
            assert role[capability] is False
        assert DATABASES[login] == "factory_connector"
        for database in ("factory_discord_archive", "itsaplan", "factory_v2"):
            assert f"host {database} {login} all reject" in hba


def test_factory_v2_database_and_rls_roles():
    """Factory v2 database owner and non-owner RLS logins stay least-privilege."""
    documents = read("resources/cluster.yaml")
    cluster = next(doc for doc in documents if doc["kind"] == "Cluster")
    roles = {role["name"]: role for role in cluster["spec"]["managed"]["roles"]}
    databases = {
        doc["spec"]["name"]: doc for doc in documents if doc["kind"] == "Database"
    }

    assert databases["factory_v2"]["spec"]["owner"] == "factory_v2"
    assert databases["factory_v2"]["spec"]["databaseReclaimPolicy"] == "retain"
    for login, limit in (
        ("factory_v2", 8),
        ("factory_v2_artifacts", 16),
        ("factory_v2_intsec", 8),
        ("factory_v2_worker", 16),
    ):
        role = roles[login]
        assert role["ensure"] == "present"
        assert role["login"] is True
        assert role["inherit"] is False
        assert role["connectionLimit"] == limit
        assert not role.get("inRoles")
        for capability in (
            "superuser",
            "createdb",
            "createrole",
            "replication",
            "bypassrls",
        ):
            assert role[capability] is False

    for non_owner in ("factory_v2_artifacts", "factory_v2_intsec", "factory_v2_worker"):
        assert non_owner not in databases

    hba = cluster["spec"]["postgresql"]["pg_hba"]
    assert not any(
        "factory_v2" in line and "factory_broker_accounting" in line for line in hba
    )


@pytest.mark.parametrize(
    "namespace,name,port,allowed",
    [
        ("factory", "factory-reviewer", "5432", True),
        ("factory", "factory-connector", "5432", True),
        ("factory", "factory-broker", "5432", True),
        ("factory", "factory-github-receiver", "5432", True),
        ("factory", "factory-artifacts", "5432", True),
        ("factory", "factory-artifacts-intsec", "5432", True),
        ("factory", "factory-v2-worker", "5432", True),
        ("other", "factory-artifacts", "5432", False),
        ("other", "factory-artifacts-intsec", "5432", False),
        ("other", "factory-v2-worker", "5432", False),
        ("factory", "factory-artifacts", "8000", False),
        ("factory", "factory-artifacts-intsec", "8000", False),
        ("factory", "factory-v2-worker", "8000", False),
        ("other", "factory-broker", "5432", False),
        ("factory", "factory-broker", "8000", False),
        ("hindsight", "hindsight", "5432", True),
        ("hindsight", "hindsight-keys", "5432", False),
        ("hindsight-discord", "hindsight", "5432", True),
        ("hindsight-discord", "hindsight-keys", "5432", False),
        ("factory-discord", "hindsight", "5432", False),
        ("factory-discord", "factory-discord-bridge", "5432", True),
        ("factory-discord", "bosun-history", "5432", True),
        ("factory-discord", "bosun-artifacts", "5432", False),
        ("factory", "bosun-history", "5432", False),
        ("other", "factory-reviewer", "5432", False),
        ("factory", "unrelated", "5432", False),
        ("factory", "factory-reviewer", "8000", False),
    ],
)
def test_database_ingress_is_scoped(namespace, name, port, allowed):
    policy = read("resources/network-policy.yaml")[0]
    labels = {
        "k8s:io.kubernetes.pod.namespace": namespace,
        "app.kubernetes.io/name": name,
    }
    assert policy["metadata"]["namespace"] == "factory-db"
    assert policy["spec"]["endpointSelector"]["matchLabels"] == {
        "cnpg.io/cluster": "factory-db"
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


def test_backup_plugin(provisioning):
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
        "serverName": "factory-db-v1",
    }
    assert store["spec"]["retentionPolicy"] == "3d"
    assert urlsplit(store["spec"]["configuration"]["destinationPath"]) == (
        "s3",
        "factory-db-backups",
        "/",
        "",
        "",
    )
    assert store["spec"]["configuration"]["data"]["additionalCommandArgs"] == [
        "--min-chunk-size=64MB"
    ]
    schedule = docs["ScheduledBackup"]["spec"]
    assert schedule["method"] == "plugin"
    assert schedule["pluginConfiguration"]["name"] == plugin["name"]


def test_setup_cannot_apply_another_store(provisioning):
    _, api = provisioning
    assert ("factory-db", "*", "create") not in api.permissions
    with pytest.raises(AssertionError, match="RBAC denies ObjectStore"):
        api.call(
            "PATCH",
            "/apis/barmancloud.cnpg.io/v1/namespaces/factory-db/objectstores/other?fieldManager=factory-db-init",
            {"metadata": {"name": "other"}},
        )
