"""Fill session-mesh's cluster-internal Secrets once.

Each key is generated only when absent so sync reruns never rotate an active
Erlang distribution cookie, reply signing key ring, or charge token signing key
ring. The public charge JWKS Secret is derived deterministically from the
charge signing key ring so broker-meter receives only public Ed25519 keys.
Uses only the standard library and the pod's ServiceAccount token.
"""

import base64
import hashlib
import json
import os
import secrets
import ssl
import urllib.error
import urllib.request

NAMESPACE = "session-mesh"
SA = "/var/run/secrets/kubernetes.io/serviceaccount"

# RFC 8032 Ed25519 curve constants (twisted Edwards curve over GF(2^255 - 19)).
_P = (1 << 255) - 19
_D = (-121665 * pow(121666, _P - 2, _P)) % _P
_BX = 15112221349535400772501151409588531511454012693041857206046113283949847762202
_BY = (4 * pow(5, _P - 2, _P)) % _P
_BASE = (_BX, _BY, 1, (_BX * _BY) % _P)


def _ed_add(p1, p2):
    x1, y1, z1, t1 = p1
    x2, y2, z2, t2 = p2
    a = ((y1 - x1) * (y2 - x2)) % _P
    b = ((y1 + x1) * (y2 + x2)) % _P
    c = (2 * t1 * t2 * _D) % _P
    d = (2 * z1 * z2) % _P
    e = (b - a) % _P
    f = (d - c) % _P
    g = (d + c) % _P
    h = (b + a) % _P
    return ((e * f) % _P, (g * h) % _P, (f * g) % _P, (e * h) % _P)


def ed25519_public_key(seed: bytes) -> bytes:
    """Derive the 32-byte RFC 8032 Ed25519 public key from a 32-byte seed."""
    if len(seed) != 32:
        raise ValueError("Ed25519 seed must be 32 bytes")
    digest = hashlib.sha512(seed).digest()
    scalar = int.from_bytes(digest[:32], "little")
    scalar &= (1 << 254) - 8
    scalar |= 1 << 254
    acc = (0, 1, 1, 0)
    addend = _BASE
    while scalar:
        if scalar & 1:
            acc = _ed_add(acc, addend)
        addend = _ed_add(addend, addend)
        scalar >>= 1
    x, y, z, _ = acc
    zinv = pow(z, _P - 2, _P)
    x = (x * zinv) % _P
    y = (y * zinv) % _P
    return (y | ((x & 1) << 255)).to_bytes(32, "little")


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


def generate_charge_keys_json():
    key = base64.b64encode(secrets.token_bytes(32)).decode()
    return json.dumps([{"kid": "c1", "key": key}])


def derive_charge_jwks_json(keys_json: str) -> str:
    """Build the public-only Ed25519 JWKS from mesh-charge-keys keys.json."""
    entries = json.loads(keys_json)
    public_keys = []
    for entry in entries:
        seed = base64.b64decode(entry["key"])
        pub = ed25519_public_key(seed)
        public_keys.append(
            {
                "kty": "OKP",
                "crv": "Ed25519",
                "kid": entry["kid"],
                "use": "sig",
                "alg": "EdDSA",
                "x": base64.urlsafe_b64encode(pub).rstrip(b"=").decode("ascii"),
            }
        )
    return json.dumps({"keys": public_keys})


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
        ("mesh-charge-keys", {"keys.json": generate_charge_keys_json}),
    ]
    charge_keys_json = None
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
        if name == "mesh-charge-keys":
            charge_keys_json = base64.b64decode(data["keys.json"]).decode()

    jwks_path = f"/api/v1/namespaces/{NAMESPACE}/secrets/mesh-charge-jwks"
    jwks_secret = _call(api, token, ctx, "GET", jwks_path)
    want_jwks = {"jwks.json": _b64(derive_charge_jwks_json(charge_keys_json))}
    if (jwks_secret.get("data") or {}) != want_jwks:
        jwks_secret["data"] = want_jwks
        _call(api, token, ctx, "PUT", jwks_path, jwks_secret)
        print(f"updated jwks.json in {NAMESPACE}/mesh-charge-jwks")
    else:
        print(f"{NAMESPACE}/mesh-charge-jwks current")


if __name__ == "__main__":
    main()
