"""Generate kagent's database passwords once and write its connection strings.

kagent-pg-logins (kagent-pg namespace) is the source of truth. Each password is
generated only when it is absent, so reruns never rotate one; CNPG
reads them from per-login basic-auth Secrets. The connection
strings the kagent chart reads (kagent-postgres-owner and
kagent-postgres-readwrite, in the kagent namespace) are derived from it.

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

SA = "/var/run/secrets/kubernetes.io/serviceaccount"
API = "https://{}:{}".format(
    os.environ["KUBERNETES_SERVICE_HOST"], os.environ["KUBERNETES_SERVICE_PORT"]
)
with open(f"{SA}/token") as f:
    TOKEN = f.read()
CTX = ssl.create_default_context(cafile=f"{SA}/ca.crt")

NAMESPACE = "kagent-pg"
SOURCE = "kagent-pg-logins"
TARGET_NAMESPACE = "kagent"
HOST = "kagent-pg-rw.kagent-pg.svc"
DATABASE = "kagent"
# (password key in SOURCE, login, Secret the chart reads, key in it)
LOGINS = [
    (
        "owner-password",
        "kagent_owner_user",
        "kagent-postgres-owner",
        "ownerConnectionString",
    ),
    (
        "readwrite-password",
        "kagent_readwrite_user",
        "kagent-postgres-readwrite",
        "readWriteConnectionString",
    ),
]


def call(method, path, body=None):
    req = urllib.request.Request(
        API + path,
        method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={
            "Authorization": f"Bearer {TOKEN}",
            "Content-Type": "application/json",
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
        raise SystemExit(f"{method} {path}: {e.code}")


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
                "the kagent-postgres-secrets Application creates them"
            )
        print(f"waiting for {namespace}/{name} (kagent-postgres-secrets)")
        time.sleep(10)


def b64(value):
    return base64.b64encode(value.encode()).decode()


def prepare_logins():
    source = get(SOURCE)
    data = dict(source.get("data") or {})
    # Hex, so the password needs no escaping in a connection URL.
    missing = [key for key, _, _, _ in LOGINS if key not in data]
    for key in missing:
        data[key] = b64(secrets.token_hex(24))
    if missing:
        source["data"] = data
        call("PUT", secret_path(SOURCE), source)
        print(f"added {', '.join(missing)} to {NAMESPACE}/{SOURCE}")
    else:
        print(f"{NAMESPACE}/{SOURCE} complete")

    for key, login, _, _ in LOGINS:
        name = f"kagent-pg-{key.removesuffix('-password')}-login"
        current = get(name)
        want = {"username": b64(login), "password": data[key]}
        if current.get("data") != want:
            current["data"] = want
            call("PUT", secret_path(name), current)


def write_pool_creators():
    # Match kagent auth.PrincipalID for the factory-home TokenReview authority.
    def encode(value):
        return base64.urlsafe_b64encode(value.encode()).decode().rstrip("=")

    with open("/tmp/pool-creators.psql", "w") as output:
        for kind in ("triage", "audit"):
            account = call(
                "GET",
                f"/api/v1/namespaces/factory/serviceaccounts/factory-intsec-{kind}",
            )
            if not account:
                raise SystemExit(
                    f"waiting for factory-intsec-{kind} account and metrics RBAC"
                )
            creator = (
                encode("kubernetes:factory-home")
                + "."
                + encode(account["metadata"]["uid"])
            )
            print(f"resolved factory-intsec-{kind} creator")
            print(f"\\set {kind}_creator '{creator}'", file=output)


def main():
    write_pool_creators()
    data = get(SOURCE)["data"]
    for key, login, name, url_key in LOGINS:
        password = base64.b64decode(data[key]).decode()
        url = f"postgres://{login}:{password}@{HOST}:5432/{DATABASE}?sslmode=require"
        want = {url_key: b64(url)}
        current = get_eventually(name, TARGET_NAMESPACE)
        if current.get("data") != want:
            current["data"] = want
            call("PUT", secret_path(name, TARGET_NAMESPACE), current)
            print(f"updated {TARGET_NAMESPACE}/{name}")
        else:
            print(f"{TARGET_NAMESPACE}/{name} current")


def wait_for_key():
    """Return once garage-init has written kagent-pg's Garage key."""
    prepare_logins()
    while True:
        data = get("kagent-pg-s3").get("data") or {}
        if "AWS_SECRET_ACCESS_KEY" in data:
            print(f"{NAMESPACE}/kagent-pg-s3 has a key")
            return
        print(
            f"waiting for garage-init (CronJob garage/garage-bootstrap, every "
            f"10 minutes) to fill {NAMESPACE}/kagent-pg-s3"
        )
        time.sleep(15)


if __name__ == "__main__":
    wait_for_key() if sys.argv[1:] == ["wait-for-key"] else main()
