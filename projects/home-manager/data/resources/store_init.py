"""Wait for Garage credentials and apply the barman-cloud ObjectStore.

Runs as a wave -1 Sync hook before the home-manager CNPG Cluster starts so the
first instance boots with a working WAL archive and backup store.
Uses only the Python standard library and the pod's service account token.
"""

import base64
import json
import os
import ssl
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

NAMESPACE = "home-manager"
S3 = "home-manager-backup-s3"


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
        if e.code in (403, 404) and method == "GET":
            return None
        raise SystemExit(f"{method} {path}: {e.code} {e.read().decode()}")


def wait_for_key():
    """Return the bucket name once garage-init populates the S3 Secret."""
    secret_path = f"/api/v1/namespaces/{NAMESPACE}/secrets/{S3}"
    while True:
        secret = call("GET", secret_path)
        data = (secret or {}).get("data") or {}
        if "AWS_SECRET_ACCESS_KEY" in data and data.get("BUCKET"):
            print(f"{NAMESPACE}/{S3} has a key")
            return base64.b64decode(data["BUCKET"]).decode()
        print(
            f"waiting for garage-init (CronJob garage/garage-bootstrap) "
            f"to fill {NAMESPACE}/{S3}"
        )
        time.sleep(15)


def ensure_store(bucket):
    store = json.loads(Path(__file__).with_name("store.json").read_text())
    store["spec"]["configuration"]["destinationPath"] = urlunsplit(
        ("s3", bucket, "/", "", "")
    )
    collection = f"/apis/barmancloud.cnpg.io/v1/namespaces/{NAMESPACE}/objectstores"
    path = f"{collection}/{store['metadata']['name']}"
    call("PATCH", path + "?fieldManager=home-manager-db-init", store)
    print(f"applied {NAMESPACE}/{store['metadata']['name']}")


if __name__ == "__main__":
    ensure_store(wait_for_key())
