"""Generate temporal-db's login password once and write its credentials Secret.

Two modes, both safe to rerun:

  init         Before the Cluster: fill temporal-db-login's password when it
               is absent, wait for garage-init to fill temporal-db-s3, and
               apply the barman-cloud ObjectStore.
  connections  After every sync: write temporal-db-credentials into factory.

temporal-db-login (temporal-db namespace) is the source of truth: the operator
sets the temporal role's password from it, and a rerun never rotates it.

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

NAMESPACE = "temporal-db"
S3 = "temporal-db-s3"
HOST = "temporal-db-rw.temporal-db.svc"
PORT = "5432"
LOGIN_NAME = "temporal-db-login"
LOGIN_USER = "temporal"
TEMPORAL_DB = "temporal"
VISIBILITY_DB = "temporal_visibility"
TARGET_NAMESPACE = "factory"
TARGET_NAME = "temporal-db-credentials"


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


def get_eventually(name, namespace, timeout=900):
    """Wait for a Secret another Application creates, for up to timeout s."""
    deadline = time.monotonic() + timeout
    while True:
        secret = call("GET", secret_path(name, namespace))
        if secret is not None:
            return secret
        if time.monotonic() > deadline:
            raise SystemExit(
                f"{namespace}/{name} or its Role is still missing; "
                "the temporal-db-secrets Application creates them"
            )
        print(f"waiting for {namespace}/{name} (temporal-db-secrets)")
        time.sleep(10)


def b64(value):
    return base64.b64encode(value.encode()).decode()


def unb64(value):
    return base64.b64decode(value).decode()


def ensure_login():
    """Fill temporal-db-login's password once; return the password."""
    source = get(LOGIN_NAME)
    data = dict(source.get("data") or {})
    changed = False
    if unb64(data.get("username", "")) != LOGIN_USER:
        data["username"] = b64(LOGIN_USER)
        changed = True
    if not data.get("password"):
        # Hex, so the password needs no escaping in a connection URL.
        data["password"] = b64(secrets.token_hex(24))
        changed = True
    if changed:
        source["data"] = data
        call("PUT", secret_path(LOGIN_NAME), source)
        print(f"filled {NAMESPACE}/{LOGIN_NAME}")
    else:
        print(f"{NAMESPACE}/{LOGIN_NAME} complete")
    return unb64(data["password"])


def wait_for_key():
    """Return once garage-init has written temporal-db's Garage key."""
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
    call("PATCH", path + "?fieldManager=temporal-db-init", store)


def write_connections(password):
    base = f"postgres://{LOGIN_USER}:{password}@{HOST}:{PORT}"
    want = {
        "POSTGRES_HOST": b64(HOST),
        "POSTGRES_PORT": b64(PORT),
        "POSTGRES_USER": b64(LOGIN_USER),
        "POSTGRES_PASSWORD": b64(password),
        "TEMPORAL_DB": b64(TEMPORAL_DB),
        "TEMPORAL_VISIBILITY_DB": b64(VISIBILITY_DB),
        "DATABASE_URL": b64(f"{base}/{TEMPORAL_DB}?sslmode=require"),
        "VISIBILITY_DATABASE_URL": b64(f"{base}/{VISIBILITY_DB}?sslmode=require"),
    }
    current = get_eventually(TARGET_NAME, TARGET_NAMESPACE)
    if current.get("data") != want:
        current["data"] = want
        call("PUT", secret_path(TARGET_NAME, TARGET_NAMESPACE), current)
        print(f"updated {TARGET_NAMESPACE}/{TARGET_NAME}")
    else:
        print(f"{TARGET_NAMESPACE}/{TARGET_NAME} current")


def main(mode):
    password = ensure_login()
    if mode == "init":
        ensure_store(wait_for_key())
    elif mode == "connections":
        write_connections(password)
    else:
        raise SystemExit(f"unknown mode {mode!r}; use init or connections")


if __name__ == "__main__":
    main(sys.argv[1] if len(sys.argv) > 1 else "")
