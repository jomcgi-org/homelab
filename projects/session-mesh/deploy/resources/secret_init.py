"""Fill session-mesh's cluster-internal Secrets once.

Each key is generated only when absent so sync reruns never rotate an active
Erlang distribution cookie or reply signing key ring. Uses only the standard
library and the pod's ServiceAccount token.
"""

import base64
import json
import os
import secrets
import ssl
import urllib.error
import urllib.request

NAMESPACE = "session-mesh"
SA = "/var/run/secrets/kubernetes.io/serviceaccount"


def _api_base():
    return "https://{}:{}".format(
        os.environ["KUBERNETES_SERVICE_HOST"], os.environ["KUBERNETES_SERVICE_PORT"]
    )


def _b64(text):
    return base64.b64encode(text.encode()).decode()


def generate_cookie():
    return secrets.token_urlsafe(48)


def generate_reply_keys_json():
    key = base64.b64encode(secrets.token_bytes(32)).decode()
    return json.dumps([{"kid": "k1", "key": key}])


def ensure_keys(data, builders):
    updated = dict(data or {})
    added = []
    for key, builder in builders.items():
        if key not in updated or not updated[key]:
            updated[key] = _b64(builder())
            added.append(key)
    return updated, added


def _call(api, token, ctx, method, path, body=None):
    req = urllib.request.Request(
        api + path,
        method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={
            "Authorization": f"Bearer {token}",
            "Content-Type": "application/json",
        },
    )
    try:
        with urllib.request.urlopen(req, context=ctx, timeout=30) as resp:
            return json.load(resp)
    except urllib.error.HTTPError as err:
        raise SystemExit(f"{method} {path}: {err.code} {err.read().decode()}")


def main():
    api = _api_base()
    with open(f"{SA}/token") as fh:
        token = fh.read().strip()
    ctx = ssl.create_default_context(cafile=f"{SA}/ca.crt")

    targets = [
        ("mesh-dist-cookie", {"cookie": generate_cookie}),
        ("mesh-reply-keys", {"keys.json": generate_reply_keys_json}),
    ]
    for name, builders in targets:
        path = f"/api/v1/namespaces/{NAMESPACE}/secrets/{name}"
        secret = _call(api, token, ctx, "GET", path)
        data, added = ensure_keys(secret.get("data"), builders)
        if added:
            secret["data"] = data
            _call(api, token, ctx, "PUT", path, secret)
            print(f"populated {', '.join(added)} in {NAMESPACE}/{name}")
        else:
            print(f"{NAMESPACE}/{name} already populated")


if __name__ == "__main__":
    main()
