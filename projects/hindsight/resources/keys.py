"""Generate Hindsight's keys once and provision their consumers.

Two modes, both safe to rerun:

  init    Before the Deployment: fill the missing FIELDS of hindsight-keys, the
          tenant API key and one token for each binding.
  agents  After every sync: copy each token to its Secrets in CONSUMERS.

hindsight-keys is the source of truth, and a rerun never rotates a key. Uses
only the standard library and the pod's service account token.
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

NAMESPACE = "hindsight"
KEYS = "hindsight-keys"
# Source key in hindsight-keys -> destination namespace and Secret.
CONSUMERS = [
    ("mcp-token", "factory-r-homelab", "hindsight-mcp"),
    ("recall-token", "factory-r-homelab", "hindsight-recall"),
    ("auditor-token", "factory-memory-audit", "hindsight-auditor"),
    ("recall-token", "factory-r-homelab-review", "hindsight-recall"),
]
FIELDS = (
    "tenant-api-key",
    "mcp-token",
    "recall-token",
    "auditor-token",
)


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
        # 403: the Role naming this Secret is not there yet (it comes from
        # another Application), the same as a missing Secret.
        if e.code in (403, 404) and method == "GET":
            return None
        raise SystemExit(f"{method} {path}: {e.code}")


def secret_path(name, namespace):
    return f"/api/v1/namespaces/{namespace}/secrets/{name}"


def get_eventually(name, namespace, timeout=900):
    """Wait for a Secret ArgoCD creates, for up to timeout seconds."""
    deadline = time.monotonic() + timeout
    while True:
        secret = call("GET", secret_path(name, namespace))
        if secret is not None:
            return secret
        if time.monotonic() > deadline:
            raise SystemExit(f"{namespace}/{name} or its Role is still missing")
        print(f"waiting for {namespace}/{name}")
        time.sleep(10)


def b64(value):
    return base64.b64encode(value.encode()).decode()


def ensure_keys():
    """Fill each absent key once; return the Secret's data."""
    source = get_eventually(KEYS, NAMESPACE)
    data = dict(source.get("data") or {})
    # The v1 connector no longer has a REST route. Remove its old token
    # even on an upgrade where every current field is already present.
    retired = data.pop("retain-token", None)
    missing = [field for field in FIELDS if not data.get(field)]
    for field in missing:
        # Hex, so the value needs no escaping in a header.
        data[field] = b64(secrets.token_hex(32))
    if missing or retired is not None:
        source["data"] = data
        call("PUT", secret_path(KEYS, NAMESPACE), source)
        print(f"updated {NAMESPACE}/{KEYS}")
    else:
        print(f"{NAMESPACE}/{KEYS} complete")
    return data


def share_token(data):
    for field, namespace, name in CONSUMERS:
        want = {"token": data[field]}
        current = get_eventually(name, namespace)
        if current.get("data") != want:
            current["data"] = want
            call("PUT", secret_path(name, namespace), current)
            print(f"updated {namespace}/{name}")
        else:
            print(f"{namespace}/{name} current")


def main(mode):
    data = ensure_keys()
    if mode == "agents":
        share_token(data)
    elif mode != "init":
        raise SystemExit(f"unknown mode {mode!r}; use init or agents")


if __name__ == "__main__":
    main(sys.argv[1] if len(sys.argv) > 1 else "")
