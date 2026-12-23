"""Generate factory-db's login passwords once and write its connection strings.

Two modes, both safe to rerun:

  init         Before the Cluster: fill each login Secret's password when it
               is absent, then wait for garage-init to fill the backup key.
  connections  After every sync: write each database's connection string
               into its client's namespace.

The login Secrets (factory-db namespace) are the source of truth: the operator
sets each role's password from its Secret, and a rerun never rotates one. The
connection strings the factory chart and Hindsight read are derived from
them.

Uses only the standard library and the pod's service account token.
"""

import base64
import json
import os
import secrets
import ssl
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path
from urllib.parse import urlunsplit

SA = "/var/run/secrets/kubernetes.io/serviceaccount"
API = "https://{}:{}".format(
    os.environ["KUBERNETES_SERVICE_HOST"], os.environ["KUBERNETES_SERVICE_PORT"]
)
with open(f"{SA}/token") as f:
    TOKEN = f.read()
CTX = ssl.create_default_context(cafile=f"{SA}/ca.crt")

NAMESPACE = "factory-db"
S3 = "factory-db-s3"
HOST = "factory-db-rw.factory-db.svc"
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
# Logins without a client. Trips is not deployed (Joe, 2026-11-26), but its
# role and database stay. CNPG creates no role while its passwordSecret is empty,
# and Argo CD waits for the database, so that would stop every later step.
NO_CLIENT = [("factory-db-trips-login", "factory_trips")]
# Additional connection strings that reuse an existing login Secret against
# another database: (login Secret, login role, database, client namespace, target Secret).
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


def call(method, path, body=None):
    req = urllib.request.Request(
        API + path,
        method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={
            "Authorization": f"Bearer {TOKEN}",
            "Content-Type": "application/apply-patch+yaml"
            if method == "PATCH"
            else "application/json",
        },
    )
    try:
        with urllib.request.urlopen(req, context=CTX, timeout=30) as resp:
            return json.load(resp)
    except urllib.error.HTTPError as e:
        # 403: the Role granting this name is not there yet (it comes from
        # another Application), the same as a missing Secret.
        if e.code in (403, 404) and method == "GET":
            return None
        raise SystemExit(f"{method} {path}: {e.code} {e.read().decode()}")


def secret_path(name, namespace=NAMESPACE):
    return f"/api/v1/namespaces/{namespace}/secrets/{name}"


def get(name, namespace=NAMESPACE):
    secret = call("GET", secret_path(name, namespace))
    if secret is None:
        raise SystemExit(f"{namespace}/{name} is missing; ArgoCD creates it")
    return secret


def b64(value):
    return base64.b64encode(value.encode()).decode()


def unb64(value):
    return base64.b64decode(value).decode()


def ensure_logins():
    """Fill each login Secret's password once; return {Secret: password}."""
    passwords = {}
    for name, login in [entry[:2] for entry in LOGINS] + NO_CLIENT:
        source = get(name)
        data = dict(source.get("data") or {})
        changed = False
        if unb64(data.get("username", "")) != login:
            data["username"] = b64(login)
            changed = True
        if not data.get("password"):
            # Hex, so the password needs no escaping in a connection URL.
            data["password"] = b64(secrets.token_hex(24))
            changed = True
        if changed:
            source["data"] = data
            call("PUT", secret_path(name), source)
            print(f"filled {NAMESPACE}/{name}")
        else:
            print(f"{NAMESPACE}/{name} complete")
        passwords[name] = unb64(data["password"])
    return passwords


def wait_for_key():
    """Return once garage-init has written factory-db's Garage key."""
    while True:
        data = get(S3).get("data") or {}
        if "AWS_SECRET_ACCESS_KEY" in data and data.get("BUCKET"):
            print(f"{NAMESPACE}/{S3} has a key")
            return unb64(data["BUCKET"])
        print(
            f"waiting for garage-init (CronJob garage/garage-bootstrap, every "
            f"10 minutes) to fill {NAMESPACE}/{S3}"
        )
        time.sleep(15)


def ensure_store(bucket):
    store = json.loads(Path(__file__).with_name("store.json").read_text())
    store["spec"]["configuration"]["destinationPath"] = urlunsplit(
        ("s3", bucket, "/", "", "")
    )
    collection = f"/apis/barmancloud.cnpg.io/v1/namespaces/{NAMESPACE}/objectstores"
    path = f"{collection}/{store['metadata']['name']}"
    call("PATCH", path + "?fieldManager=factory-db-init", store)


def write_connections(passwords, timeout=900):
    """Fill each client's Secret that exists, then wait for the others."""
    pending = [
        (name, login, DATABASES.get(login, login), namespace, target)
        for name, login, namespace, target in LOGINS
    ] + EXTRA_CONNECTIONS
    deadline = time.monotonic() + timeout
    while True:
        pending = [
            entry for entry in pending if not write_connection(passwords, *entry)
        ]
        if not pending:
            return
        missing = ", ".join(
            f"{namespace}/{target}" for *_, namespace, target in pending
        )
        if time.monotonic() > deadline:
            raise SystemExit(
                f"no connection string in {missing}; "
                "the client's Application creates the Secret and its Role"
            )
        print(f"waiting for the client's Application: {missing}")
        time.sleep(10)


def write_connection(passwords, name, login, database, namespace, target):
    """Return False while the client's Secret does not accept the string."""
    current = call("GET", secret_path(target, namespace))
    if current is None:
        return False
    password = passwords[name]
    url = f"postgres://{login}:{password}@{HOST}:5432/{database}?sslmode=require"
    want = {"DATABASE_URL": b64(url)}
    if current.get("data") != want:
        current["data"] = want
        try:
            call("PUT", secret_path(target, namespace), current)
        except SystemExit as refused:
            print(refused)
            return False
        print(f"updated {namespace}/{target}")
    else:
        print(f"{namespace}/{target} current")
    return True


def main(mode):
    passwords = ensure_logins()
    if mode == "init":
        ensure_store(wait_for_key())
    elif mode == "connections":
        write_connections(passwords)
    else:
        raise SystemExit(f"unknown mode {mode!r}; use init or connections")


if __name__ == "__main__":
    main(sys.argv[1] if len(sys.argv) > 1 else "")
