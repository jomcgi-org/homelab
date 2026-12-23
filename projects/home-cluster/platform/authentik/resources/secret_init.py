"""Fill authentik's generated secrets once and copy the OIDC client secrets.

authentik-secrets (authentik namespace) is the source of truth. Each key is
generated only when it is absent, so reruns never rotate a value. The OIDC
client secrets are then copied to the namespaces that present them: the edge
Gateway's SecurityPolicy, ArgoCD, itsaplan (factory chart), Grafana, session-mesh and the
Grimoire route's SecurityPolicy (also in the edge namespace).

With the argument `copy` it only corrects copies that differ. The CronJob runs
that, and it never adds a key or waits.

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

SOURCE = ("authentik", "authentik-secrets")
GENERATED = {
    # Django signing key; changing it invalidates every session and token.
    "AUTHENTIK_SECRET_KEY": 60,
    "EDGE_OIDC_CLIENT_SECRET": 48,
    "ARGOCD_OIDC_CLIENT_SECRET": 48,
    "ITSAPLAN_OIDC_CLIENT_SECRET": 48,
    "GRAFANA_OIDC_CLIENT_SECRET": 48,
    "GRIMOIRE_OIDC_CLIENT_SECRET": 48,
    "SESSION_MESH_OIDC_CLIENT_SECRET": 48,
}
# (namespace, name, key in the copy, key in the source, seconds to wait for
# it). ArgoCD creates each Secret empty; this fills it. Other Applications may sync later.
COPIES = [
    ("edge", "edge-oidc-client", "client-secret", "EDGE_OIDC_CLIENT_SECRET", 0),
    (
        "argocd",
        "argocd-authentik-oidc",
        "client-secret",
        "ARGOCD_OIDC_CLIENT_SECRET",
        0,
    ),
    (
        "factory",
        "factory-itsaplan-oidc",
        "client-secret",
        "ITSAPLAN_OIDC_CLIENT_SECRET",
        900,
    ),
    ("grafana", "grafana-oidc", "client-secret", "GRAFANA_OIDC_CLIENT_SECRET", 900),
    (
        "edge",
        "grimoire-oidc-client",
        "client-secret",
        "GRIMOIRE_OIDC_CLIENT_SECRET",
        900,
    ),
    (
        "session-mesh",
        "mesh-oidc-client",
        "client-secret",
        "SESSION_MESH_OIDC_CLIENT_SECRET",
        900,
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
        raise SystemExit(f"{method} {path}: {e.code} {e.read().decode()}")


def get(namespace, name):
    """Return (Secret, None), or (None, why) when it cannot be read yet.

    404 is a missing Secret; 403 a missing Role. Both come from the Secret's
    own Application, which may sync after this one, and are reported apart.
    """
    try:
        with urllib.request.urlopen(
            urllib.request.Request(
                API + secret_path(namespace, name),
                headers={"Authorization": f"Bearer {TOKEN}"},
            ),
            context=CTX,
            timeout=30,
        ) as resp:
            return json.load(resp), None
    except urllib.error.HTTPError as e:
        if e.code == 404:
            return None, "missing; its Application creates it"
        if e.code == 403:
            return None, (
                "forbidden: the Role letting authentik-secret-init get and "
                "update it is missing (it comes with the Secret's Application)"
            )
        raise SystemExit(f"GET {namespace}/{name}: {e.code} {e.read().decode()}")


def secret_path(namespace, name=""):
    return f"/api/v1/namespaces/{namespace}/secrets" + (f"/{name}" if name else "")


def b64(value):
    return base64.b64encode(value.encode()).decode()


def read_source():
    namespace, name = SOURCE
    source, why = get(namespace, name)
    if source is None:
        raise SystemExit(f"{namespace}/{name} is {why}")
    return source


def update_copy(namespace, name, key, source_key, wait):
    """Give one copy the value of the source, or exit with the reason."""
    deadline = time.monotonic() + wait
    current, why = get(namespace, name)
    while current is None and time.monotonic() < deadline:
        print(f"waiting for {namespace}/{name}: {why}")
        time.sleep(10)
        current, why = get(namespace, name)
    if current is None:
        raise SystemExit(f"{namespace}/{name} is {why}")
    # Read the source last. The Job writes the source first, so a change after
    # this read also changes the copy, and the PUT fails with a conflict.
    data = read_source().get("data") or {}
    if not data.get(source_key):
        raise SystemExit(
            f"{'/'.join(SOURCE)} has no {source_key}. If the Secret is damaged, "
            "restore it. To change the key, remove it from the Secret, then sync "
            "the authentik Application."
        )
    want = {key: data[source_key]}
    if current.get("data") != want:
        current["data"] = want
        call("PUT", secret_path(namespace, name), current)
        print(f"updated {namespace}/{name}")
    else:
        print(f"{namespace}/{name} current")


def main():
    """Add the missing keys to the source, then fill each copy."""
    source = read_source()
    data = dict(source.get("data") or {})
    missing = [key for key in GENERATED if key not in data]
    for key in missing:
        data[key] = b64(secrets.token_urlsafe(GENERATED[key]))
    if missing:
        source["data"] = data
        call("PUT", secret_path(*SOURCE), source)
        print(f"added {', '.join(missing)} to {'/'.join(SOURCE)}")
    else:
        print(f"{'/'.join(SOURCE)} complete")
    for target in COPIES:
        update_copy(*target)


def correct_copies():
    """Correct each copy. A problem with one does not stop the others."""
    problems = []
    for *target, _ in COPIES:
        try:
            update_copy(*target, wait=0)
        except (SystemExit, OSError) as problem:
            problems.append(str(problem))
    if problems:
        raise SystemExit("\n".join(problems))


if __name__ == "__main__":
    if not sys.argv[1:]:
        main()
    elif sys.argv[1:] == ["copy"]:
        correct_copies()
    else:
        raise SystemExit(f"unknown arguments: {sys.argv[1:]}")
