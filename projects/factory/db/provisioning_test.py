"""Exercise factory-db's initializer using its Secret and RBAC manifests."""

import base64
import contextlib
import copy
import importlib.util
import io
import json
import random
import urllib.error
import urllib.request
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
        "factory-db-migrator-login",
        "factory_migrator",
        "factory",
        "factory-connector-db",
    ),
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
        "factory-db-v2-broker-accounting",
    ),
    (
        "factory-db-storyboard-login",
        "factory_storyboard",
        "factory",
        "factory-storyboard-db",
    ),
    (
        "factory-db-webhook-login",
        "factory_webhook",
        "factory",
        "factory-webhook-db",
    ),
    # The bridge owns the archive. History and the image viewer have
    # separate read-only logins (HOME-909, HOME-2851).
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
    (
        "factory-db-discord-image-viewer-login",
        "factory_discord_image_viewer",
        "factory-discord",
        "bosun-images-viewer-db",
    ),
    # Bosun's factory requests (HOME-941).
    (
        "factory-db-bosun-requests-login",
        "factory_bosun_requests",
        "factory-discord",
        "bosun-requests-db",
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
    # session-mesh broker-meter ledger + FACT-12 accounting (factory_v2).
    (
        "factory-db-mesh-meter-login",
        "factory_mesh_meter",
        "session-mesh",
        "broker-meter-db",
    ),
    # session-mesh shared durable route store (session_mesh_routes).
    (
        "factory-db-session-mesh-routes-login",
        "session_mesh_routes",
        "session-mesh",
        "session-mesh-routes-db",
    ),
    # session-mesh shared durable mailbox store (session_mesh_mailboxes).
    (
        "factory-db-session-mesh-mailboxes-login",
        "session_mesh_mailboxes",
        "session-mesh",
        "session-mesh-mailboxes-db",
    ),
]
# These logins share another login's database and own none.
DATABASES = {
    "factory_migrator": "factory_connector",
    "factory_broker_accounting": "factory_v2",
    "factory_storyboard": "factory_connector",
    "factory_webhook": "factory_connector",
    "factory_discord_archive_reader": "factory_discord_archive",
    "factory_discord_image_viewer": "factory_discord_archive",
    "factory_bosun_requests": "factory_connector",
    "factory_observe": "factory_connector",
    "bosun_reader": "factory_connector",
    "bosun_gloves_reader": "factory_connector",
    "factory_reader": "factory_connector",
    "factory_discord_sql_185442367703220224": "factory_discord_archive",
    "factory_discord_sql_1290668195249917964": "factory_discord_archive",
    "factory_discord_sql_1501965852042330302": "factory_discord_archive",
    "factory_discord_sql_1512814732392927463": "factory_discord_archive",
    "factory_discord_sql_1579434484175208529": "factory_discord_archive",
    "factory_v2_artifacts": "factory_v2",
    "factory_v2_intsec": "factory_v2",
    "factory_mesh_meter": "factory_v2",
}
# No program uses these roles. The first two own a database.
UNUSED = [
    "factory_reviewer",
    "factory_trips",
    "factory_reaper",
    "factory_leaderboard",
    "factory_connector_archive",
    "factory_v2_worker",
]
STORYBOARD_LOGIN = ("factory-db", "factory-db-storyboard-login")
STORYBOARD_CONNECTION = ("factory", "factory-storyboard-db")
# Each client's placeholders and the Role that lets factory-db-setup fill them.
CLIENT_SECRETS = [
    "factory/secrets.yaml",
    "../../hindsight/resources/secrets.yaml",
    "../../hindsight-discord/resources/secrets.yaml",
    "discord/secrets.yaml",
    "../../session-mesh/deploy/resources/secrets.yaml",
]


def read(path):
    return list(yaml.safe_load_all((ROOT / path).read_text()))


def encode(value):
    return base64.b64encode(value.encode()).decode()


def decode(value):
    return base64.b64decode(value).decode()


def cluster_manifests():
    """Return the Cluster's spec, its roles by name, and each Database's spec."""
    documents = read("resources/cluster.yaml")
    cluster = next(doc["spec"] for doc in documents if doc["kind"] == "Cluster")
    roles = {role["name"]: role for role in cluster["managed"]["roles"]}
    databases = [doc["spec"] for doc in documents if doc["kind"] == "Database"]
    return cluster, roles, databases


class Clock:
    """The script's time module, without the waiting."""

    def __init__(self):
        self.now = 0

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class SecretAPI:
    """Serve manifest placeholders, enforcing the setup account's bound Roles."""

    def __init__(self):
        documents = read("resources/setup.yaml")
        for path in CLIENT_SECRETS:
            documents += read(path)
        self.secrets = {}
        self.permissions = set()
        self.writes = []
        self.requests = 0
        self.fault_at, self.fault = None, None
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
                secret["metadata"]["resourceVersion"] = "1"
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

    def urlopen(self, request, context, timeout):
        """Answer one request of the script. The request `fault_at` goes wrong."""
        assert 0 < timeout <= 60, "a request without a limit can hang the Job"
        assert context is self.tls
        method = request.get_method()
        assert request.get_header("Authorization") == "Bearer fake-token"
        assert request.get_header("Content-type") == (
            "application/apply-patch+yaml" if method == "PATCH" else "application/json"
        )
        path = request.full_url.removeprefix("https://kubernetes:443")
        self.requests += 1
        fault = self.fault if self.requests == self.fault_at else None
        if isinstance(fault, int):
            raise self.error(request, fault)
        if fault == "changed" and method == "PUT":
            self.touch((path.split("/")[4], path.rsplit("/", 1)[1]))
        code, answer = self.answer(
            method, path, json.loads(request.data) if request.data else None
        )
        if fault == "lost":
            raise urllib.error.URLError("the reply was lost")
        if code != 200:
            raise self.error(request, code)
        return contextlib.closing(io.BytesIO(json.dumps(answer).encode()))

    @staticmethod
    def error(request, code):
        return urllib.error.HTTPError(
            request.full_url, code, "refused", {}, io.BytesIO(b"{}")
        )

    def touch(self, key):
        metadata = self.secrets[key]["metadata"]
        metadata["resourceVersion"] = str(int(metadata["resourceVersion"]) + 1)

    def answer(self, method, path, body=None):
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
            return 200, self.store
        key = tuple(path.removeprefix("/api/v1/namespaces/").split("/secrets/"))
        verb = {"GET": "get", "PUT": "update"}[method]
        if (*key, verb) not in self.permissions:
            return 403, None
        if key not in self.secrets:
            return 404, None
        if method == "PUT":
            assert (body["metadata"]["namespace"], body["metadata"]["name"]) == key
            stored = self.secrets[key]["metadata"]["resourceVersion"]
            # Without a version the API server would overwrite another change.
            assert "resourceVersion" in body["metadata"]
            if body["metadata"]["resourceVersion"] != stored:
                return 409, None
            self.secrets[key] = copy.deepcopy(body)
            self.touch(key)
            self.writes.append(key)
        # The API server leaves out empty data.
        secret = copy.deepcopy(self.secrets[key])
        return 200, {name: value for name, value in secret.items() if value}


@pytest.fixture
def provisioning(monkeypatch):
    monkeypatch.setenv("KUBERNETES_SERVICE_HOST", "kubernetes")
    monkeypatch.setenv("KUBERNETES_SERVICE_PORT", "443")
    spec = importlib.util.spec_from_file_location(
        "factory_db_secret_init", ROOT / "resources/secret_init.py"
    )
    script = importlib.util.module_from_spec(spec)
    with (
        patch("builtins.open", mock_open(read_data="fake-token")),
        patch("ssl.create_default_context") as tls,
    ):
        spec.loader.exec_module(script)
    tls.assert_called_once_with(
        cafile="/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
    )
    api = SecretAPI()
    api.tls = tls.return_value
    monkeypatch.setattr(urllib.request, "urlopen", api.urlopen)
    monkeypatch.setattr(script, "time", Clock())
    monkeypatch.setattr(script.secrets, "token_hex", Mock(return_value="c" * 48))
    return script, api


@pytest.mark.parametrize(
    "existing_count",
    [0, 2, 3, 4],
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
            if login == "factory_migrator":
                url += "&role=factory_connector"
            api.secrets[(namespace, target)]["data"] = {"DATABASE_URL": encode(url)}

    script.main("init")
    assert set(api.writes) == {
        ("factory-db", name) for name, _, _, _ in LOGINS[existing_count:]
    }
    script.secrets.token_hex.assert_called_with(24)
    generated = len(LOGINS) - existing_count
    assert script.secrets.token_hex.call_count == generated
    passwords = {}
    for name, login, _, _ in LOGINS:
        data = api.secrets[("factory-db", name)]["data"]
        assert base64.b64decode(data["username"]).decode() == login
        passwords[name] = base64.b64decode(data["password"]).decode()
        assert passwords[name] == old_passwords.get(name, "c" * 48)
    for _, _, namespace, target in LOGINS[existing_count:]:
        assert "DATABASE_URL" not in api.secrets[(namespace, target)]["data"]

    api.writes.clear()
    script.main("connections")
    assert set(api.writes) == {
        (namespace, target) for _, _, namespace, target in LOGINS[existing_count:]
    }
    for name, login, namespace, target in LOGINS:
        data = api.secrets[(namespace, target)]["data"]
        assert set(data) == {"DATABASE_URL"}
        url = urlsplit(base64.b64decode(data["DATABASE_URL"]).decode())
        assert url.scheme == "postgres"
        assert url.username == login
        assert url.password == passwords[name]
        assert url.hostname == "factory-db-rw.factory-db.svc"
        assert url.port == 5432
        assert url.path == f"/{DATABASES.get(login, login)}"
        query = {"sslmode": ["require"]}
        if login == "factory_migrator":
            query["role"] = ["factory_connector"]
        assert parse_qs(url.query) == query

    snapshot = copy.deepcopy(api.secrets)
    api.writes.clear()
    script.main("init")
    script.main("connections")
    assert api.secrets == snapshot
    assert api.writes == []
    assert script.secrets.token_hex.call_count == generated
    output = capsys.readouterr().out
    assert all(password not in output for password in passwords.values())


def test_init_waits_for_the_backup_key(provisioning, monkeypatch, capsys):
    """On a first install, garage-init fills the key after the Job starts."""
    script, api = provisioning
    data = api.secrets["factory-db", "factory-db-s3"]["data"]
    late = dict(data)
    data.clear()
    sleep = Mock(side_effect=lambda _: data.update([late.popitem()]))
    monkeypatch.setattr(script.time, "sleep", sleep)
    script.main("init")
    assert sleep.call_count == 2
    assert "waiting for garage-init" in capsys.readouterr().out
    destination = api.store["spec"]["configuration"]["destinationPath"]
    assert urlsplit(destination).netloc == "factory-db-backups"


def test_connections_wait_for_the_other_application(provisioning, monkeypatch, capsys):
    script, api = provisioning
    placeholder = api.secrets.pop(STORYBOARD_CONNECTION)
    sleep = Mock(
        side_effect=lambda _: api.secrets.update({STORYBOARD_CONNECTION: placeholder})
    )
    monkeypatch.setattr(script.time, "sleep", sleep)
    script.main("connections")
    sleep.assert_called_once_with(10)
    assert "Application: factory/factory-storyboard-db\n" in capsys.readouterr().out
    assert set(api.secrets[STORYBOARD_CONNECTION]["data"]) == {"DATABASE_URL"}


def test_connections_repair_a_stale_url_without_rotating_login(provisioning):
    script, api = provisioning
    script.main("connections")
    login = copy.deepcopy(api.secrets[STORYBOARD_LOGIN])
    api.secrets[STORYBOARD_CONNECTION]["data"] = {"DATABASE_URL": encode("stale")}
    api.writes.clear()
    script.main("connections")
    assert api.secrets[STORYBOARD_LOGIN] == login
    assert api.writes == [STORYBOARD_CONNECTION]
    assert script.secrets.token_hex.call_count == len(LOGINS)


@pytest.mark.parametrize("missing", ["Role", "update", "Secret"])
@pytest.mark.parametrize(
    "late",
    ["factory", "factory-discord", "hindsight", "hindsight-discord", "session-mesh"],
)
def test_a_late_client_holds_back_no_other_client(provisioning, late, missing):
    script, api = provisioning
    clients = {key[:2] for key in api.permissions if key[0] != "factory-db"}
    if missing == "Secret":
        api.secrets = {key: s for key, s in api.secrets.items() if key[0] != late}
    else:
        api.permissions = {
            (namespace, name, verb)
            for namespace, name, verb in api.permissions
            if namespace != late or missing not in ("Role", verb)
        }
    with pytest.raises(SystemExit) as stopped:
        script.main("connections")
    assert 900 <= script.time.now < 1000
    filled = {
        key for key, secret in api.secrets.items() if "DATABASE_URL" in secret["data"]
    }
    assert filled == {key for key in clients if key[0] != late}
    for key in clients:
        assert ("/".join(key) in str(stopped.value)) == (key not in filled), key


def test_interrupted_runs_lose_nothing(provisioning, capfd):
    """Whatever stops a run, no password in use changes and no URL is wrong."""
    script, api = provisioning
    placeholders = copy.deepcopy(api.secrets)
    logins = {name: login for name, login, _, _ in LOGINS}
    connections = [
        (name, login, DATABASES.get(login, login), namespace, target)
        for name, login, namespace, target in LOGINS
    ]
    faults = [500, 403, "changed", "lost"]

    def passwords():
        stored = {name: api.secrets["factory-db", name]["data"] for name in logins}
        return {
            name: data["password"]
            for name, data in stored.items()
            if data.get("password")
        }

    for seed in range(100):
        rng = random.Random(seed)
        script.secrets.token_hex.side_effect = lambda size: rng.randbytes(size).hex()
        api.secrets = copy.deepcopy(placeholders)
        for name in rng.sample(sorted(logins), rng.randrange(len(logins))):
            data = api.secrets["factory-db", name]["data"]
            data["password"] = encode(rng.choice(["", rng.randbytes(24).hex()]))
            data["username"] = rng.choice([data["username"], encode("edited")])
        steps = [
            (rng.choice(["init", "connections"]), rng.choice(faults))
            for _ in range(rng.randrange(1, 6))
        ]
        for mode, fault in steps + [("init", None), ("connections", None)]:
            in_use = passwords()
            api.requests, api.fault_at, api.fault = 0, rng.randrange(1, 89), fault
            finished = True
            try:
                script.main(mode)
            except (SystemExit, urllib.error.URLError) as error:
                assert fault, "a run without a fault failed"
                finished = False
                print(error)
            stored = passwords()
            assert in_use.items() <= stored.items(), "a password in use changed"
            for name, login, database, *client in connections:
                url = api.secrets[tuple(client)]["data"].get("DATABASE_URL")
                if url is None:
                    assert not (finished and mode == "connections"), client
                    continue
                parts = urlsplit(decode(url))
                assert (parts.username, encode(parts.password), parts.path) == (
                    login,
                    stored[name],
                    f"/{database}",
                )
        for name, login in logins.items():
            assert api.secrets["factory-db", name]["data"]["username"] == encode(login)
        api.writes.clear()
        script.main("init")
        script.main("connections")
        assert not api.writes, "a finished setup was written again"
        output = "".join(capfd.readouterr())
        for password in stored.values():
            assert password not in output and decode(password) not in output


def test_first_install_creates_every_role(provisioning):
    """CNPG creates no role while its passwordSecret is empty."""
    script, api = provisioning
    script.main("init")
    cluster, roles, databases = cluster_manifests()
    for name, role in roles.items():
        if role["login"]:
            data = api.secrets["factory-db", role["passwordSecret"]["name"]]["data"]
            assert decode(data["username"]) == name
            assert data.get("password"), name
    initdb = cluster["bootstrap"]["initdb"]
    assert roles[initdb["owner"]]["passwordSecret"] == initdb["secret"]
    assert {database["owner"] for database in databases} <= set(roles)


def test_connect_grants_match_the_connection_strings(provisioning):
    """CNPG 1.31 gives PUBLIC no CONNECT on a database that it creates."""
    script, api = provisioning
    script.main("connections")
    cluster, roles, databases = cluster_manifests()
    initdb = cluster["bootstrap"]["initdb"]
    owners, granted, used = {(initdb["owner"], initdb["database"])}, set(), set()
    for database in databases:
        owners.add((database["owner"], database["name"]))
        permissions = database.get("permissions", {"connect": []})
        assert set(permissions) == {"connect"}
        connect = permissions["connect"]
        # Stated, so that the entry matches the defaulted live one in Argo CD's diff.
        assert {entry["type"] for entry in connect} <= {"grant", "revoke"}
        # CNPG never finishes a Database that names an unknown role.
        assert {entry["name"] for entry in connect} <= set(roles)
        assert len({entry["name"] for entry in connect}) == len(connect)
        names = {entry["name"] for entry in connect if entry["type"] == "grant"}
        for name, role in roles.items():
            groups = role.get("inRoles", []) if role["inherit"] else []
            if role["login"] and names & {name, *groups}:
                granted.add((name, database["name"]))
    for secret in api.secrets.values():
        if "DATABASE_URL" in secret["data"]:
            url = urlsplit(decode(secret["data"]["DATABASE_URL"]))
            used.add((url.username, url.path.removeprefix("/")))
    assert used - owners == granted
    hba = cluster["postgresql"]["pg_hba"]
    for login, database in used:
        assert f"host {database} {login} all reject" not in hba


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
    owners = {login for _, login, _, _ in LOGINS[1:]} - set(DATABASES)
    owners |= {"factory_connector", *UNUSED[:2]}
    assert set(databases) == owners
    for login, database in databases.items():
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


def test_only_the_migrator_can_assume_the_connector_owner(provisioning):
    script, api = provisioning
    _, roles, _ = cluster_manifests()
    owner = roles["factory_connector"]
    assert owner["ensure"] == "present"
    assert not owner["login"] and owner["disablePassword"]
    assert "passwordSecret" not in owner
    assert [r for r in roles if "factory_connector" in roles[r].get("inRoles", [])] == [
        "factory_migrator"
    ]
    migrator = roles["factory_migrator"]
    assert migrator["inherit"] is False
    assert migrator["inRoles"] == ["factory_connector"]
    for flag in ("superuser", "createdb", "createrole", "replication", "bypassrls"):
        assert migrator[flag] is False
    # On upgrade the receiver still mounts the same Secret. Replace its old URL.
    target = ("factory", "factory-connector-db")
    api.secrets[target]["data"] = {
        "DATABASE_URL": encode("postgres://factory_connector:old@db/factory_connector")
    }
    script.main("connections")
    url = urlsplit(decode(api.secrets[target]["data"]["DATABASE_URL"]))
    assert url.username == "factory_migrator" and url.password != "old"
    assert url.path == "/factory_connector"
    assert parse_qs(url.query)["role"] == ["factory_connector"]


def test_a_role_that_no_program_uses_cannot_log_in(provisioning):
    script, api = provisioning
    script.main("connections")
    cluster, roles, databases = cluster_manifests()
    for name in UNUSED:
        role = roles[name]
        # Grants, row policies, connect entries or a database depend on it.
        assert role["ensure"] == "present"
        assert role["login"] is False and role["disablePassword"] is True
        # Another key can give a password, a membership or an attribute.
        assert set(role) <= {
            "name",
            "ensure",
            "login",
            "inherit",
            "connectionLimit",
            "disablePassword",
        }
    connect = [
        (entry["name"], entry["type"])
        for database in databases
        for entry in database.get("permissions", {}).get("connect", [])
    ]
    revoked = [name for name, kind in connect if kind == "revoke"]
    # The first two own a database, so they have no connect entry.
    assert sorted(revoked) == sorted(["factory_broker_accounting", *UNUSED[2:]])
    assert not {name for name, kind in connect if kind != "revoke"} & set(UNUSED)
    # The broker uses only factory_v2, and a revoke leaves what PUBLIC may do.
    reject = "host factory_connector factory_broker_accounting all reject"
    assert reject in cluster["postgresql"]["pg_hba"]
    login_secrets = {name for name, _, _, _ in LOGINS}
    extra = {"factory-db-s3", "factory-db-backups"}
    readable = {name for space, name, _ in api.permissions if space == "factory-db"}
    assert readable == login_secrets | extra
    filled = {"password", "DATABASE_URL", "AWS_SECRET_ACCESS_KEY"}
    for (namespace, name), secret in api.secrets.items():
        if namespace in ("factory-db", "factory"):
            assert filled & set(secret["data"]), f"unused Secret left behind: {name}"
            options = secret["metadata"].get("annotations", {})
            assert options.get("argocd.argoproj.io/sync-options") == (
                "Prune=false,Delete=false"
            ), name


def test_image_viewer_connects_only_to_the_archive_without_role_membership():
    cluster, roles, _ = cluster_manifests()
    login = "factory_discord_image_viewer"
    assert DATABASES[login] == "factory_discord_archive"
    role = roles[login]
    assert not role.get("inRoles")
    assert role["inherit"] is False
    for flag in ("superuser", "createdb", "createrole", "replication", "bypassrls"):
        assert role[flag] is False
    hba = cluster["postgresql"]["pg_hba"]
    assert [rule for rule in hba if login in rule.split()] == [
        f"hostssl factory_discord_archive {login} all scram-sha-256",
        f"host all {login} all reject",
    ]


def test_history_sql_logins_cover_the_discord_servers():
    """One history_sql login per bridge.policy.guilds server, each only in the group."""
    values = yaml.safe_load((ROOT / "../../bosun/deploy/values.yaml").read_text())
    guilds = set(values["bridge"]["policy"]["guilds"])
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

    for non_owner in ("factory_v2_artifacts", "factory_v2_intsec"):
        assert non_owner not in databases

    hba = cluster["spec"]["postgresql"]["pg_hba"]
    assert not any(
        "factory_v2" in line and "factory_broker_accounting" in line for line in hba
    )


@pytest.mark.parametrize(
    "namespace,name,port,allowed",
    [
        ("factory", "factory-itsaplan/api", "5432", True),
        ("factory", "factory-itsaplan/worker", "5432", True),
        ("factory", "factory-itsaplan/web", "5432", False),
        ("factory", "factory-itsaplan-secret-init", "5432", True),
        ("factory", "factory-itsaplan-revoke-keys", "5432", True),
        ("other", "factory-itsaplan-revoke-keys", "5432", False),
        ("factory", "factory-broker", "5432", True),
        ("factory", "factory-storyboard", "5432", True),
        ("factory", "factory-github-receiver", "5432", True),
        ("factory", "factory-artifacts", "5432", True),
        ("factory", "factory-artifacts-intsec", "5432", True),
        ("other", "factory-artifacts", "5432", False),
        ("other", "factory-artifacts-intsec", "5432", False),
        ("factory", "factory-artifacts", "8000", False),
        ("factory", "factory-artifacts-intsec", "8000", False),
        ("other", "factory-broker", "5432", False),
        ("factory", "factory-broker", "8000", False),
        ("hindsight", "hindsight", "5432", True),
        ("hindsight", "hindsight-keys", "5432", False),
        ("hindsight-discord", "hindsight", "5432", True),
        ("hindsight-discord", "hindsight-keys", "5432", False),
        ("factory-discord", "hindsight", "5432", False),
        ("trips", "trips", "5432", True),
        ("factory-discord", "factory-discord-bridge", "5432", True),
        ("factory", "factory-discord-bridge", "5432", False),
        ("factory-discord", "bosun-gallery", "5432", True),
        ("factory", "bosun-gallery", "5432", False),
        ("factory-discord", "factory-observe", "5432", True),
        ("factory-discord", "bosun-artifacts", "5432", False),
        ("cnpg-system", "cloudnative-pg", "5432", False),
        ("cnpg-system", "cloudnative-pg", "8000", True),
        ("factory", "unrelated", "5432", False),
        # The v2 workers call the artifacts services instead.
        ("factory", "factory-v2-worker", "5432", False),
        # This Job calls only itsaplan's API and the Kubernetes API.
        ("factory", "factory-itsaplan-bootstrap", "5432", False),
        # Factory v1 and Bosun's old tool servers have no pods.
        ("factory", "factory-connector", "5432", False),
        ("factory", "factory-leaderboard", "5432", False),
        ("factory", "factory-reaper", "5432", False),
        ("factory", "factory-reviewer", "5432", False),
        ("factory-discord", "bosun-history", "5432", False),
        ("factory-discord", "bosun-requests", "5432", False),
        ("session-mesh", "broker-meter", "5432", True),
        ("session-mesh", "broker-meter", "8000", False),
        ("session-mesh", "session-mesh", "5432", True),
        ("session-mesh", "session-mesh", "8000", False),
        ("other", "broker-meter", "5432", False),
        ("other", "session-mesh", "5432", False),
    ],
)
def test_database_ingress_is_scoped(namespace, name, port, allowed):
    policy = read("resources/network-policy.yaml")[0]
    name, _, component = name.partition("/")
    labels = {
        "k8s:io.kubernetes.pod.namespace": namespace,
        "app.kubernetes.io/name": name,
        "app.kubernetes.io/component": component,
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


def test_session_mesh_routes_database_and_role_are_isolated():
    """session_mesh_routes owns only its database and is blocked from other DBs."""
    cluster, roles, databases = cluster_manifests()
    by_name = {db["name"]: db for db in databases}
    db = by_name["session_mesh_routes"]
    assert db["owner"] == "session_mesh_routes"
    assert db["databaseReclaimPolicy"] == "retain"
    role = roles["session_mesh_routes"]
    assert role["ensure"] == "present"
    assert role["login"] is True
    assert role["inherit"] is False
    assert role["connectionLimit"] == 12
    assert not role.get("inRoles")
    for capability in (
        "superuser",
        "createdb",
        "createrole",
        "replication",
        "bypassrls",
    ):
        assert role[capability] is False
    hba = cluster["postgresql"]["pg_hba"]
    for other in (
        "factory_connector",
        "factory_v2",
        "itsaplan",
        "factory_discord_archive",
    ):
        assert f"host {other} session_mesh_routes all reject" in hba


def test_session_mesh_mailboxes_database_and_role_are_isolated():
    """session_mesh_mailboxes owns only its database and is blocked from other DBs."""
    cluster, roles, databases = cluster_manifests()
    by_name = {db["name"]: db for db in databases}
    db = by_name["session_mesh_mailboxes"]
    assert db["owner"] == "session_mesh_mailboxes"
    assert db["databaseReclaimPolicy"] == "retain"
    role = roles["session_mesh_mailboxes"]
    assert role["ensure"] == "present"
    assert role["login"] is True
    assert role["inherit"] is False
    assert role["connectionLimit"] == 12
    assert not role.get("inRoles")
    for capability in (
        "superuser",
        "createdb",
        "createrole",
        "replication",
        "bypassrls",
    ):
        assert role[capability] is False
    hba = cluster["postgresql"]["pg_hba"]
    for other in (
        "factory_connector",
        "factory_v2",
        "itsaplan",
        "factory_discord_archive",
        "session_mesh_routes",
    ):
        assert f"host {other} session_mesh_mailboxes all reject" in hba
    # The route store login does not read the message bodies.
    assert "host session_mesh_mailboxes session_mesh_routes all reject" in hba


def test_the_instances_reach_each_other():
    instances = {"matchLabels": {"cnpg.io/cluster": "factory-db"}}
    for rule in read("resources/network-policy.yaml")[0]["spec"]["ingress"]:
        assert instances in rule["fromEndpoints"], rule["toPorts"]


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
        api.answer(
            "PATCH",
            "/apis/barmancloud.cnpg.io/v1/namespaces/factory-db/objectstores/other?fieldManager=factory-db-init",
            {"metadata": {"name": "other"}},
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
