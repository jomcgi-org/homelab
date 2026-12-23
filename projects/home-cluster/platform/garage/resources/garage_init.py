"""Create Garage's secrets, layout, buckets and per-bucket keys, idempotently.

Two modes, both safe to rerun:

  secrets    Fill garage/garage-secrets (RPC secret, admin token) once. Runs
             before the StatefulSet; an existing value is never rotated.
  bootstrap  Wait for the three nodes, assign the initial layout, create the
             buckets, and give each consuming namespace its own key. Runs
             after each sync and on a schedule, so a consumer whose Secret
             appears later is served on the next run.

The consumer's Secret is the source of truth for its key: credentials are
generated into it when absent and imported into Garage when Garage lacks
them, so a rerun never rotates a key and a rebuilt Garage gets the same keys
back. ArgoCD creates every Secret named here empty and ignores its data; this
script only updates those names. Library charts declare authorizations in the
garage namespace, protected by RBAC and ArgoCD-only admission. Consumer
ConfigMaps and Secret labels cannot authorize grants. Discovery never lists Secrets.
A key whose grant or claim is gone loses its access in the next run.

Uses only the standard library and the pod's service account token.
"""

import base64
import datetime
import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET

SA = "/var/run/secrets/kubernetes.io/serviceaccount"
NAMESPACE = "garage"
SECRETS = "garage-storage-secrets"
ADMIN = os.environ.get("GARAGE_ADMIN_URL", "http://garage-admin.garage.svc:3903")
S3_ENDPOINT = "http://garage.garage.svc:3900"
S3_DATA_ENDPOINT = ""
REGION = "garage"

# Single-node RF=1 Garage on the dedicated storage node (storage-1, HOME-2588).
POD_PREFIX = "garage-s3"
NODES = 1
QUORUM = 1
CAPACITY = 1500 * 10**9  # bytes; used for layout capacity, not enforced
READ_ONLY_SECRETS = False

BUCKETS = [
    "factory-itsaplan",
    "factory-evidence",
    "factory-bundles",
    "factory-intsec-bundles",
    "ate-snapshots",
    "factory-db-backups",
    "temporal-db-backups",
    "authentik-pg-backups",
    "bosun-artifacts",
    "bosun-libs",
    "bosun-notes",
    "home-assistant-backups",
]
# (bucket, namespace, Secret[, access]); access is readwrite unless named.
# ate-snapshots is Substrate's snapshot store
# (projects/platform-factory/substrate/resources/garage-snapshots.yaml).
GRANTS = [
    ("factory-itsaplan", "factory", "factory-itsaplan-s3"),
    ("factory-evidence", "factory", "factory-evidence-s3"),
    ("factory-bundles", "factory", "factory-bundles-s3"),
    ("factory-intsec-bundles", "factory", "factory-intsec-bundles-s3"),
    ("factory-db-backups", "factory-db", "factory-db-s3"),
    ("factory-db-backups", "factory-db-drill", "factory-db-recovery-s3", "read"),
    ("temporal-db-backups", "temporal-db", "temporal-db-s3"),
    ("temporal-db-backups", "temporal-db-drill", "temporal-db-recovery-s3", "read"),
    ("authentik-pg-backups", "authentik", "authentik-pg-s3"),
    ("ate-snapshots", "ate-system", "ate-snapshots-s3"),
    # Bosun's artifacts (projects/factory/discord/artifacts): only the MCP
    # service holds a key.
    ("bosun-artifacts", "factory-discord", "bosun-artifacts-s3"),
    # Share links for artifacts (HOME-917): a read-only key that only the
    # discord bridge holds, to sign presigned GETs after Joe confirms.
    # Rotating it revokes every link (README).
    ("bosun-artifacts", "factory-discord", "bosun-artifacts-share-s3", "read"),
    # The pinned libraries artifact pages load from /_lib/: only the
    # bosun-libs Job holds a key, so the artifact tools cannot write them.
    ("bosun-libs", "factory-discord", "bosun-libs-s3"),
    # Bosun's notes vault (projects/factory/discord/notes): only the
    # bosun-artifacts MCP service holds this key, beside its artifact key.
    ("bosun-notes", "factory-discord", "bosun-notes-s3"),
    # The members' notes viewer (projects/factory/discord/notesview) only
    # reads the vault.
    ("bosun-notes", "factory-discord", "bosun-notes-viewer-s3", "read"),
    # Nightly Home Assistant and Zigbee2MQTT volume archives.
    ("home-assistant-backups", "home-assistant", "home-assistant-backups-s3"),
    # Daily copy-only off-cluster R2 mirror (projects/home-cluster/platform/backup-mirror).
    ("factory-db-backups", "backup-mirror", "backup-mirror-factory-db-s3", "read"),
    ("temporal-db-backups", "backup-mirror", "backup-mirror-temporal-db-s3", "read"),
    ("authentik-pg-backups", "backup-mirror", "backup-mirror-authentik-pg-s3", "read"),
    (
        "home-assistant-backups",
        "backup-mirror",
        "backup-mirror-home-assistant-s3",
        "read",
    ),
]
# Buckets Garage's website endpoint serves (garage.toml [s3_web]), each with
# its quota (bytes, objects). Every other bucket has website access off, and
# a bucket removed here has it turned off. The edge serves bosun-artifacts at
# artifact.jomcgi.dev behind Authentik with a CSP sandbox, and bosun-libs at
# artifact.jomcgi.dev/_lib/ without sign-in.
WEBSITES = {
    "bosun-artifacts": (2 * 2**30, 20000),
    # Old library versions stay for older pages: raise this when an upload
    # fails on the quota.
    "bosun-libs": (64 * 2**20, 200),
}
# What every other bucket may hold (bytes, objects). Garage counts an object
# once and uncompressed, and refuses a write above the limit with a 403
# (GarageWritesRefused). Stored objects stay, and deletes work. On storage-1
# (RF=1), 10 GiB take about 10 GiB plus up to 2 GiB of metadata per million
# objects.
DEFAULT_LIMIT = (10 * 2**30, 1_000_000)
# Buckets with another limit; None is no limit. stars-state needs its own one
# before the stars archive starts, because that adds about a million objects in
# three days (HOME-1490).
LIMITS = {
    # Each factory turn adds objects, up to 1 GiB on the busiest day before
    # 2026-12-23. So this is a month of such days. HOME-2520 is to delete old
    # files.
    "factory-bundles": (30 * 2**30, 1_000_000),
    # A limit saves no disk here: PostgreSQL keeps each refused WAL segment,
    # uncompressed, on a volume of the same nodes. And recovery ends at the
    # last archived segment. These archives keep 3 days.
    "authentik-pg-backups": None,
    "factory-db-backups": None,
    "grimoire-backups": None,
    "temporal-db-backups": None,
    # A refused archive is a night without a backup. Its Jobs keep 30 days.
    "home-assistant-backups": None,
    # Sandbox snapshots, in both Garages. They come and go by tens of GiB
    # within hours, and a session whose snapshot is refused starts again. Choose
    # a limit from the sizes that each run prints.
    "ate-snapshots": None,
}
# Read authorizations from claim ConfigMaps (discover_grants).
CLAIMS = True
# Run the expiry sweep after the lifecycle rules (sweep).
SWEEP = True


def k8s(method, path, body=None, metadata_only=False):
    api = "https://{}:{}".format(
        os.environ["KUBERNETES_SERVICE_HOST"], os.environ["KUBERNETES_SERVICE_PORT"]
    )
    with open(f"{SA}/token") as f:
        token = f.read()
    req = urllib.request.Request(
        api + path,
        method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={
            "Authorization": f"Bearer {token}",
            "Content-Type": "application/json",
            "Accept": (
                "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1"
                if metadata_only
                else "application/json"
            ),
        },
    )
    ctx = ssl.create_default_context(cafile=f"{SA}/ca.crt")
    try:
        with urllib.request.urlopen(req, context=ctx, timeout=30) as resp:
            return json.load(resp)
    except urllib.error.HTTPError as e:
        # 403: the consumer's Role is not there yet, the same as a missing Secret.
        if e.code in (403, 404) and method == "GET":
            return None
        raise SystemExit(f"{method} {path}: {e.code}")


def secret_path(namespace, name):
    return f"/api/v1/namespaces/{namespace}/secrets/{name}"


def b64(value):
    return base64.b64encode(value.encode()).decode()


def unb64(value):
    return base64.b64decode(value).decode()


def ensure_secrets():
    source = k8s("GET", secret_path(NAMESPACE, SECRETS))
    if source is None:
        raise SystemExit(f"{NAMESPACE}/{SECRETS} is missing; ArgoCD creates it")
    data = dict(source.get("data") or {})
    generated = {
        # 32 bytes, hex encoded, as Garage requires.
        "rpc-secret": lambda: secrets.token_hex(32),
        "admin-token": lambda: secrets.token_urlsafe(32),
    }
    missing = [key for key in generated if key not in data]
    for key in missing:
        data[key] = b64(generated[key]())
    if missing:
        source["data"] = data
        k8s("PUT", secret_path(NAMESPACE, SECRETS), source)
        print(f"added {', '.join(missing)} to {NAMESPACE}/{SECRETS}")
    else:
        print(f"{NAMESPACE}/{SECRETS} complete")


def _garage_call(
    admin_url, token, method, endpoint, body=None, query=None, missing_ok=False
):
    url = f"{admin_url}/v2/{endpoint}"
    if query:
        url += "?" + urllib.parse.urlencode(query)
    req = urllib.request.Request(
        url,
        method=method,
        data=None if body is None else json.dumps(body).encode(),
        headers={
            "Authorization": f"Bearer {token}",
            "Content-Type": "application/json",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return json.load(resp)
    except urllib.error.HTTPError as e:
        if e.code == 404 and missing_ok:
            return None
        raise SystemExit(f"{method} {endpoint}: {e.code}")


def garage(method, endpoint, body=None, query=None, missing_ok=False):
    return _garage_call(
        ADMIN,
        os.environ["GARAGE_ADMIN_TOKEN"],
        method,
        endpoint,
        body=body,
        query=query,
        missing_ok=missing_ok,
    )


# Buckets whose objects expire outside their consumer, so expiry holds when
# the consumer's chart is rolled back to a release without its own prune:
# each run (every 10 minutes) deletes objects first received `days` ago or
# more (x-amz-meta-created-at), and a Garage lifecycle rule (daily, from the
# last upload) is the backstop if these runs stop. Per key prefix.
LIFECYCLE = {
    # The reviewer's private goal audits (HOME-1160): its own prune keeps
    # 14 days from first receipt; this bounds a rollback.
    "factory-reviewer-goal-audit": (14, ["records/", "tasks/", "invalid/"]),
}
LIFECYCLE_KEY = "garage-init-lifecycle"

# The second Garage, in garage-snapshots: one copy of each object, for
# Substrate's actor snapshots only (garage-snapshots.toml, HOME-136). Its
# Jobs set GARAGE_PROFILE=snapshots. A lost object costs one session: the
# connector or the reviewer then opens a new one.
SNAPSHOT_BINDINGS = ["factory-r-homelab", "factory-r-homelab-review"]
PROFILES = {
    "snapshots": {
        "NAMESPACE": "garage-snapshots",
        "SECRETS": "garage-storage-secrets",
        "ADMIN": "http://garage-admin.garage-snapshots.svc:3903",
        "S3_ENDPOINT": "http://garage.garage-snapshots.svc:3900",
        "POD_PREFIX": "garage-s3",
        # Single-node RF=1 snapshot Garage on the dedicated storage node.
        "NODES": 1,
        "QUORUM": 1,
        "CAPACITY": 500 * 10**9,
        "BUCKETS": ["ate-snapshots"],
        "GRANTS": [("ate-snapshots", "ate-system", "ate-snapshots-rf1-s3")],
        "WEBSITES": {},
        # Coder and reviewer actors only: the snapshots of a factory binding's
        # actors, <namespace>/atespaces/<namespace>/actors/ under the factory
        # chart's location. Never the tags/ prefixes or the staged assets.
        # Garage's daily run at 00:00 UTC expires an object on the second
        # day after its upload day: 24 to 48 hours after the upload.
        "LIFECYCLE": {
            "ate-snapshots": (
                1,
                [f"{ns}/atespaces/{ns}/actors/" for ns in SNAPSHOT_BINDINGS],
            )
        },
        # Only the bucket list above authorizes a key: the claim admission
        # policy protects ConfigMaps in the garage namespace only.
        "CLAIMS": False,
        # Snapshot objects are never rewritten, so their upload time is
        # their age, and the rule alone expires them.
        "SWEEP": False,
        # These are the live snapshots: nothing here is retired.
        "RETIRED": {},
    },
    # Single-node RF=1 staging profile on the dedicated storage node for the
    # main Garage namespace (garage-storage.yaml). Imports every existing
    # consumer key without altering any consumer Secret.
    "storage": {
        "NAMESPACE": "garage",
        "SECRETS": "garage-storage-secrets",
        "ADMIN": "http://garage-storage-admin.garage.svc:3903",
        "S3_ENDPOINT": "http://garage.garage.svc:3900",
        "S3_DATA_ENDPOINT": "http://garage-storage.garage.svc:3900",
        "POD_PREFIX": "garage-storage",
        "NODES": 1,
        "QUORUM": 1,
        "CAPACITY": 1500 * 10**9,
        "READ_ONLY_SECRETS": True,
        "SWEEP": False,
        "RETIRED": {},
    },
    # Single-node RF=1 staging profile on the dedicated storage node for the
    # snapshot Garage namespace (garage-storage.yaml).
    "snapshots-storage": {
        "NAMESPACE": "garage-snapshots",
        "SECRETS": "garage-storage-secrets",
        "ADMIN": "http://garage-storage-admin.garage-snapshots.svc:3903",
        "S3_ENDPOINT": "http://garage.garage-snapshots.svc:3900",
        "S3_DATA_ENDPOINT": "http://garage-storage.garage-snapshots.svc:3900",
        "POD_PREFIX": "garage-storage",
        "NODES": 1,
        "QUORUM": 1,
        "CAPACITY": 500 * 10**9,
        "BUCKETS": ["ate-snapshots"],
        "GRANTS": [("ate-snapshots", "ate-system", "ate-snapshots-rf1-s3")],
        "WEBSITES": {},
        "LIFECYCLE": {
            "ate-snapshots": (
                1,
                [f"{ns}/atespaces/{ns}/actors/" for ns in SNAPSHOT_BINDINGS],
            )
        },
        "CLAIMS": False,
        "SWEEP": False,
        "RETIRED": {},
        "READ_ONLY_SECRETS": True,
    },
}


# Prefixes whose objects moved to another store and expire here after a
# short age. #9373 (2026-12-04 00:19Z) moved Substrate's actor snapshots to
# the one-copy Garage, and nothing reads them here any more. Joe chose 6
# hours on 2026-12-04 (HOME-1696). Only the coder and reviewer actor
# prefixes: the golden tags and assets stay, so reverting #9373 still finds
# them. A Garage lifecycle rule counts whole days, so the sweep below does
# this, within the same time budget. Maps bucket -> (age in days, prefixes).
RETIRED = {
    "ate-snapshots": (
        6 / 24,
        [f"{ns}/atespaces/{ns}/actors/" for ns in SNAPSHOT_BINDINGS],
    ),
}


def use_profile(name):
    """Replace this module's settings with the named profile's."""
    if name:
        globals().update(PROFILES[name])


use_profile(os.environ.get("GARAGE_PROFILE", ""))


def lifecycle_xml(days, prefixes):
    rules = "".join(
        f"<Rule><ID>expire-{prefix.strip('/')}</ID><Status>Enabled</Status>"
        f"<Filter><Prefix>{prefix}</Prefix></Filter>"
        f"<Expiration><Days>{days}</Days></Expiration></Rule>"
        for prefix in prefixes
    )
    return f"<LifecycleConfiguration>{rules}</LifecycleConfiguration>".encode()


def _hmac(key, data):
    return hmac.new(key, data.encode(), hashlib.sha256).digest()


def s3_signed(method, path, query, headers, body, key_id, secret, now=None):
    """SigV4 headers for a path-style request, as the Go clients sign them
    (projects/factory/reviewer/review/s3.go, which Garage accepts)."""
    now = now or datetime.datetime.now(datetime.timezone.utc)
    amz_date = now.strftime("%Y%m%dT%H%M%SZ")
    digest = hashlib.sha256(body).hexdigest()
    host = urllib.parse.urlsplit(S3_DATA_ENDPOINT or S3_ENDPOINT).netloc
    headers = {k.lower(): v for k, v in headers.items()}
    headers.update({"x-amz-content-sha256": digest, "x-amz-date": amz_date})
    signed = sorted([*headers, "host"])
    canonical_headers = "".join(
        f"{name}:{(host if name == 'host' else headers[name]).strip()}\n"
        for name in signed
    )
    canonical_path = "/".join(
        urllib.parse.quote(part, safe="-_.~") for part in path.split("/")
    )
    canonical_query = "&".join(
        f"{urllib.parse.quote(k, safe='-_.~')}={urllib.parse.quote(v, safe='-_.~')}"
        for k, v in sorted(query.items())
    )
    canonical = "\n".join(
        [
            method,
            canonical_path,
            canonical_query,
            canonical_headers,
            ";".join(signed),
            digest,
        ]
    )
    scope = f"{amz_date[:8]}/{REGION}/s3/aws4_request"
    to_sign = "\n".join(
        [
            "AWS4-HMAC-SHA256",
            amz_date,
            scope,
            hashlib.sha256(canonical.encode()).hexdigest(),
        ]
    )
    key = ("AWS4" + secret).encode()
    for part in (amz_date[:8], REGION, "s3", "aws4_request"):
        key = _hmac(key, part)
    signature = hmac.new(key, to_sign.encode(), hashlib.sha256).hexdigest()
    headers["authorization"] = (
        f"AWS4-HMAC-SHA256 Credential={key_id}/{scope},"
        f"SignedHeaders={';'.join(signed)},Signature={signature}"
    )
    return headers, canonical_query


def s3(method, path, query, body, key_id, secret, headers=None):
    """One signed S3 request: (status, response headers, body). A HEAD or
    GET of a missing key is None."""
    headers, canonical_query = s3_signed(
        method, path, query, headers or {}, body, key_id, secret
    )
    url = (
        (S3_DATA_ENDPOINT or S3_ENDPOINT)
        + path
        + ("?" + canonical_query if canonical_query else "")
    )
    req = urllib.request.Request(url, method=method, data=body or None, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status, resp.headers, resp.read()
    except urllib.error.HTTPError as e:
        if e.code == 404 and method in ("GET", "HEAD") and path.count("/") > 1:
            return None
        raise SystemExit(f"S3 {method} {path}: {e.code}")


def s3_time(value):
    """An S3 or Go RFC 3339 time; Python reads at most 6 fraction digits."""
    value = re.sub(r"(\.\d{6})\d+", r"\1", value.strip()).replace("Z", "+00:00")
    return datetime.datetime.fromisoformat(value)


SAFE_KEY = re.compile(r"[A-Za-z0-9._/-]+")


SWEEP_BUDGET = 60  # seconds for all expiry sweeps in one run


def expire_by_receipt(name, days, prefixes, key_id, secret, now=None, deadline=None):
    """Delete each object first received `days` ago or more.

    The consumer writes its first receipt time as x-amz-meta-created-at; a
    copy or rewrite moves the upload time, not that. An object last written
    before the cutoff is older still and needs no metadata read. An object
    without readable metadata is logged and left to the lifecycle rule, so
    one odd object cannot fail the run. It stops at `deadline` (a
    time.monotonic() value); the next run continues. Returns (deleted,
    skipped, complete)."""
    now = now or datetime.datetime.now(datetime.timezone.utc)
    cutoff = now - datetime.timedelta(days=days)
    deleted = skipped = 0
    for prefix in prefixes:
        token = None
        while True:
            if deadline is not None and time.monotonic() > deadline:
                return deleted, skipped, False
            query = {"list-type": "2", "prefix": prefix, "max-keys": "1000"}
            if token:
                query["continuation-token"] = token
            _, _, body = until_key_known(
                lambda: s3("GET", f"/{name}", query, b"", key_id, secret)
            )
            root = ET.fromstring(body)
            ns = root.tag[: root.tag.index("}") + 1] if root.tag.startswith("{") else ""
            for item in root.iter(f"{ns}Contents"):
                if deadline is not None and time.monotonic() > deadline:
                    return deleted, skipped, False
                key = item.findtext(f"{ns}Key", "")
                if not SAFE_KEY.fullmatch(key) or ".." in key:
                    skipped += 1
                    continue
                try:
                    expired = s3_time(item.findtext(f"{ns}LastModified", "")) <= cutoff
                    if not expired:
                        head = s3("HEAD", f"/{name}/{key}", {}, b"", key_id, secret)
                        created = head and head[1].get("x-amz-meta-created-at")
                        expired = bool(created) and s3_time(created) <= cutoff
                    if expired:
                        s3("DELETE", f"/{name}/{key}", {}, b"", key_id, secret)
                        deleted += 1
                except (Exception, SystemExit) as e:
                    print(
                        f"WARNING: expiry {name}/{key}: {e}; left to the lifecycle rule"
                    )
                    skipped += 1
            if root.findtext(f"{ns}IsTruncated", "false") != "true":
                break
            token = root.findtext(f"{ns}NextContinuationToken")
            if not token:
                raise SystemExit(f"S3 list {name}: truncated with no token")
    return deleted, skipped, True


# Each node reads keys from its own copy, and a write returns before the last
# node has it. So a new key can be unknown for a few seconds to the node that
# serves the next admin or S3 call: AllowBucketKey and DeleteKey return 404
# and S3 calls 403. On 2026-12-04, 3 of 6 runs from 19:20Z failed that way.
# Such a call is tried again, a bounded number of times. One success does not
# prove that the next node knows the key.
KEY_READY_TRIES = 6
KEY_READY_WAIT = 5  # seconds
UNKNOWN_KEY = re.compile(r": (403|404)$")


def until_key_known(call, tries=KEY_READY_TRIES, wait=KEY_READY_WAIT):
    for attempt in range(1, tries + 1):
        try:
            return call()
        except SystemExit as e:
            if attempt == tries or not UNKNOWN_KEY.search(str(e)):
                raise
            time.sleep(wait)


def delete_temp_key(key_id, leftover=False):
    """Delete this run's key, or one that an earlier call left. For a leftover
    key a 404 means that it is gone: a node can still list a key that another
    node has deleted. A key that stays unknown expires within the hour, and
    the next run deletes it by name, so a failure only logs."""
    try:
        until_key_known(
            lambda: garage(
                "POST", "DeleteKey", query={"id": key_id}, missing_ok=leftover
            )
        )
    except SystemExit as e:
        print(f"WARNING: temporary key not deleted ({e}); it expires within an hour")


def temp_key(bucket_id, name):
    """A key for this run only, with full rights on one bucket. Consumer keys
    never hold owner rights. It expires in an hour if a run dies before
    deleting it, and a key left by an earlier run is deleted first. It is
    returned once an S3 call with it succeeds."""
    for key in garage("GET", "ListKeys") or []:
        if key.get("name") == LIFECYCLE_KEY:
            delete_temp_key(key["id"], leftover=True)
    expires = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=1)
    key = garage(
        "POST",
        "CreateKey",
        {"name": LIFECYCLE_KEY, "expiration": expires.strftime("%Y-%m-%dT%H:%M:%SZ")},
    )
    try:
        until_key_known(
            lambda: garage(
                "POST",
                "AllowBucketKey",
                {
                    "bucketId": bucket_id,
                    "accessKeyId": key["accessKeyId"],
                    "permissions": {"read": True, "write": True, "owner": True},
                },
            )
        )
        until_key_known(
            lambda: s3(
                "GET",
                f"/{name}",
                {"location": ""},
                b"",
                key["accessKeyId"],
                key["secretAccessKey"],
            )
        )
    except BaseException:
        delete_temp_key(key["accessKeyId"])
        raise
    return key


def ensure_rule(bucket_id, name, days, prefixes):
    """Set the bucket's lifecycle rule: the backstop that holds if garage-init
    stops."""
    key = temp_key(bucket_id, name)
    try:
        body = lifecycle_xml(days, prefixes)
        md5 = base64.b64encode(hashlib.md5(body).digest()).decode()
        # Idempotent, and it can reach a node that does not know the key yet.
        until_key_known(
            lambda: s3(
                "PUT",
                f"/{name}",
                {"lifecycle": ""},
                body,
                key["accessKeyId"],
                key["secretAccessKey"],
                {"Content-MD5": md5, "Content-Type": "application/xml"},
            )
        )
    finally:
        delete_temp_key(key["accessKeyId"])
    print(
        f"bucket {name}: objects under {', '.join(prefixes)} expire after {days} days"
    )


def sweep(bucket_id, name, days, prefixes, deadline):
    key = temp_key(bucket_id, name)
    try:
        deleted, skipped, complete = expire_by_receipt(
            name,
            days,
            prefixes,
            key["accessKeyId"],
            key["secretAccessKey"],
            deadline=deadline,
        )
    finally:
        delete_temp_key(key["accessKeyId"])
    more = "" if complete else "; stopped at the time budget, next run continues"
    print(
        f"bucket {name}: deleted {deleted} objects first received {days} days ago, "
        f"skipped {skipped}{more}"
    )


def wait_for_nodes(timeout=600):
    deadline = time.monotonic() + timeout
    while True:
        try:
            # With a layout in place a node down for maintenance must not
            # fail the run: the other two hold a copy of every object.
            need = QUORUM if garage("GET", "GetClusterLayout")["roles"] else NODES
            # A peer's hostname arrives with its first status exchange, a
            # few seconds after it connects; it names the node's zone.
            status = garage("GET", "GetClusterStatus")["nodes"]
            nodes = [n for n in status if n["isUp"] and n.get("hostname")]
            if len(nodes) >= need:
                if len(nodes) < NODES:
                    print(f"WARNING: only {len(nodes)} of {NODES} Garage nodes up")
                return nodes
            print(f"{len(nodes)} of {NODES} Garage nodes up, {need} needed; waiting")
        except (urllib.error.URLError, OSError) as e:
            print(f"Garage admin API not answering ({e}); waiting")
        if time.monotonic() > deadline:
            raise SystemExit("Garage nodes did not come up")
        time.sleep(10)


# A node whose metadata database fails keeps its ports open, so the TCP
# liveness probe passes. On 2026-12-02 garage-1's LMDB answered every call
# with MDB_BAD_DBI from 03:15Z until the process crashed at 07:35Z: every
# write that reached it returned 500 and public health.json went stale
# (HOME-1174). GetNodeStatistics reads each table's length from the local
# database, so such a node reports a DB error there.
DB_ERROR = re.compile(r"DB error|LMDB|MDB_", re.IGNORECASE)


def restart_broken_node(nodes):
    """Delete the pod of one node whose local database fails, when every
    other node reads its own (at least NODES - 1 healthy). The StatefulSet
    starts it again, and a fresh process reopens the database."""
    stats = garage("GET", "GetNodeStatistics", query={"node": "*"})
    healthy = set(stats.get("success") or {})
    broken = sorted(
        node_id
        for node_id, message in (stats.get("error") or {}).items()
        if DB_ERROR.search(message)
    )
    if not broken:
        return None
    hostnames = {n["id"]: n.get("hostname") for n in nodes}
    node_id = broken[0]
    pod = hostnames.get(node_id)
    if len(broken) > 1 or len(healthy) < NODES - 1:
        print(
            f"ERROR: database errors on {len(broken)} node(s) with "
            f"{len(healthy)} healthy; refusing unsafe restart"
        )
        return None
    if not pod or not re.fullmatch(rf"{re.escape(POD_PREFIX)}-\d+", pod):
        print(f"ERROR: node {node_id[:16]} has a database error and no pod name")
        return None
    print(f"node {node_id[:16]} ({pod}) database error: {stats['error'][node_id]}")
    k8s("DELETE", f"/api/v1/namespaces/{NAMESPACE}/pods/{pod}")
    print(f"deleted pod {pod}; the StatefulSet starts it again")
    return pod


# A block whose only references point at deleted object versions (an aborted
# multipart upload, for one) can keep refcount 1 when the reference is not
# marked deleted with its version. Garage then tries to fetch the block from
# every node forever and GarageResyncErrors fires. On 2026-12-04, 4 such
# blocks had failed resync since 2026-12-03 00:40 (HOME-1535). `garage repair
# block-refs` marks those references deleted; the refcount falls to 0 and
# the resync drops the error. A block with a reference to a live version is
# missing data, so the healer leaves it and the alert stays.
RESYNC_ERRORS_BEFORE_REPAIR = 3
# The CronJob runs every 10 minutes; the repair scans the whole block_ref
# table, so it starts at most once an hour (the run in the first 10 minutes).
REPAIR_MINUTES = range(0, 10)


def heal_orphan_block_refs(now=None):
    """Repair stale block references behind failed resyncs. Returns the
    block hashes with a reference to a live object version: those are
    missing data, which only a person can recover."""
    now = now or time.gmtime()
    errors = garage("GET", "ListBlockErrors", query={"node": "*"})
    stuck = sorted(
        (node, err["blockHash"])
        for node, blocks in (errors.get("success") or {}).items()
        for err in blocks or []
        if err["errorCount"] >= RESYNC_ERRORS_BEFORE_REPAIR
    )
    orphaned, settled, live = {}, {}, []
    for node, block in stuck:
        info = (
            garage("POST", "GetBlockInfo", {"blockHash": block}, query={"node": node})
            .get("success", {})
            .get(node)
        )
        if info is None:
            # The node answered with an error (it may be restarting): next run.
            print(f"node {node[:16]}: block {block[:16]} unreadable; skipped")
            continue
        refs = [v for v in info["versions"] if not v["refDeleted"]]
        if info["refcount"] == 0 or not refs:
            settled.setdefault(node, []).append(block)
        elif all(v["versionDeleted"] for v in refs):
            orphaned.setdefault(node, []).append(block)
        else:
            live.append(block)
    for node, blocks in sorted(settled.items()):
        garage(
            "POST", "RetryBlockResync", {"blockHashes": blocks}, query={"node": node}
        )
        print(
            f"node {node[:16]}: retried {len(blocks)} block(s) whose references are gone"
        )
    if orphaned and now.tm_min in REPAIR_MINUTES:
        for node, blocks in sorted(orphaned.items()):
            garage(
                "POST",
                "LaunchRepairOperation",
                {"repairType": "blockRefs"},
                query={"node": node},
            )
            print(
                f"node {node[:16]}: {len(blocks)} block(s) referenced only by deleted "
                f"versions ({', '.join(b[:16] for b in blocks)}); started repair block-refs"
            )
    elif orphaned:
        print(
            f"{sum(map(len, orphaned.values()))} block(s) with stale references; repair waits for the hourly run"
        )
    for block in live:
        print(
            f"ERROR: block {block[:16]} is missing for a live object version; it needs a person"
        )
    return live


def ensure_layout(nodes):
    layout = garage("GET", "GetClusterLayout")
    if layout["roles"]:
        assigned = {role["id"] for role in layout["roles"]}
        new = [n["id"] for n in nodes if n["id"] not in assigned]
        print(f"layout version {layout['version']} has {len(assigned)} nodes")
        if new:
            # A node with a new ID means a pod lost its metadata volume. Its
            # replacement in the layout is an operator decision (README).
            print(f"WARNING: nodes without a role: {', '.join(new)}")
        return
    # Each admin call can reach another pod. During a restart one pod can
    # report roles and another none, so a run that waited only for QUORUM
    # nodes must not assign the first layout: a node left out of it never
    # gets a role (garage-init never changes an existing layout). An extra
    # peer, or a second ID of one pod, must not get a role for the same reason.
    expected = sorted(f"{POD_PREFIX}-{i}" for i in range(NODES))
    up = sorted(n["hostname"] for n in nodes)
    if up != expected:
        raise SystemExit(
            f"no layout yet: {', '.join(up)} up, and the first layout takes "
            f"exactly {', '.join(expected)}; waiting for the next run"
        )
    roles = [
        {
            "id": n["id"],
            "zone": n["hostname"],
            "capacity": CAPACITY,
            "tags": [n["hostname"]],
        }
        for n in nodes
    ]
    garage(
        "POST",
        "UpdateClusterLayout",
        {"roles": roles, "parameters": {"zoneRedundancy": "maximum"}},
    )
    garage("POST", "ApplyClusterLayout", {"version": layout["version"] + 1})
    print(f"applied layout version {layout['version'] + 1} with {len(roles)} nodes")


def ensure_bucket(name):
    info = garage("GET", "GetBucketInfo", query={"globalAlias": name}, missing_ok=True)
    if info is None:
        info = garage("POST", "CreateBucket", {"globalAlias": name})
        print(f"created bucket {name}")
    return info["id"]


def ensure_limit(bucket_id, name, info):
    """Set the limit of LIMITS. A first or a lower limit waits while the bucket
    uses more than half of it, so that it never stops a healthy writer."""
    size, objects = LIMITS.get(name, DEFAULT_LIMIT) or (None, None)
    want = {"maxSize": size, "maxObjects": objects}
    current = info["quotas"]
    if current == want:
        return
    for key, used in (("maxSize", info["bytes"]), ("maxObjects", info["objects"])):
        lowers = want[key] and (current[key] is None or want[key] < current[key])
        if lowers and used * 2 > want[key]:
            print(
                f"WARNING: bucket {name}: limit not set, {used} is more than "
                f"half of {key} {want[key]}"
            )
            return
    garage("POST", "UpdateBucket", {"quotas": want}, query={"id": bucket_id})
    print(f"bucket {name}: limit {size} bytes, {objects} objects")


# An upload that started this long ago has no client any more: the longest one,
# the base backup of a database, takes ten minutes.
UPLOAD_MAX_AGE = 6 * 3600  # seconds


def abort_old_uploads(bucket_id, name, info):
    """Delete the parts of uploads that their client neither finished nor
    aborted, as when it is killed. Garage keeps them forever, and no limit
    counts them."""
    if not info["unfinishedUploads"]:
        return  # The call below reads every object of the bucket.
    body = {"bucketId": bucket_id, "olderThanSecs": UPLOAD_MAX_AGE}
    aborted = garage("POST", "CleanupIncompleteUploads", body)["uploadsDeleted"]
    if aborted:
        print(f"bucket {name}: aborted the old uploads of {aborted} objects")


def ensure_website(bucket_id, name, info=None):
    """Website access and quotas for WEBSITES; website off and LIMITS for the
    rest."""
    info = info or garage("GET", "GetBucketInfo", query={"id": bucket_id})
    # Garage has no metric for the size of a bucket.
    print(
        f"bucket {name}: {info['bytes'] / 2**20:.1f} MiB in {info['objects']} objects, "
        f"{info['unfinishedMultipartUploadBytes'] / 2**20:.1f} MiB in unfinished uploads"
    )
    if name in WEBSITES:
        max_size, max_objects = WEBSITES[name]
        want = {
            "websiteAccess": {
                "enabled": True,
                "indexDocument": "index.html",
                "errorDocument": None,
            },
            "quotas": {"maxSize": max_size, "maxObjects": max_objects},
        }
        current = (info.get("websiteConfig") or {}).get("indexDocument")
        if (
            info.get("websiteAccess")
            and current == "index.html"
            and info.get("quotas") == want["quotas"]
        ):
            return
        garage("POST", "UpdateBucket", want, query={"id": bucket_id})
        print(
            f"bucket {name}: website on, quota {max_size} bytes, {max_objects} objects"
        )
    elif info.get("websiteAccess"):
        garage(
            "POST",
            "UpdateBucket",
            {"websiteAccess": {"enabled": False}},
            query={"id": bucket_id},
        )
        print(f"bucket {name}: website off")
    if name not in WEBSITES:
        ensure_limit(bucket_id, name, info)


def ensure_grant(bucket_id, bucket, namespace, name, access="readwrite"):
    secret = k8s("GET", secret_path(namespace, name))
    if secret is None:
        print(f"{namespace}/{name} not present yet; skipping {bucket}")
        return
    data = dict(secret.get("data") or {})
    if ("AWS_ACCESS_KEY_ID" in data) != ("AWS_SECRET_ACCESS_KEY" in data):
        raise RuntimeError(
            f"{namespace}/{name}: incomplete key pair; refusing rotation"
        )
    if "AWS_ACCESS_KEY_ID" in data and "AWS_SECRET_ACCESS_KEY" in data:
        key_id = unb64(data["AWS_ACCESS_KEY_ID"])
        key_secret = unb64(data["AWS_SECRET_ACCESS_KEY"])
    elif READ_ONLY_SECRETS:
        print(f"{namespace}/{name} has no credentials yet; skipping {bucket}")
        return
    else:
        key_id = "GK" + secrets.token_hex(12)
        key_secret = secrets.token_hex(32)
    want = {
        "AWS_ACCESS_KEY_ID": b64(key_id),
        "AWS_SECRET_ACCESS_KEY": b64(key_secret),
        "AWS_ENDPOINT_URL": b64(S3_ENDPOINT),
        "AWS_REGION": b64(REGION),
        "BUCKET": b64(bucket),
    }
    if not READ_ONLY_SECRETS and any(data.get(k) != v for k, v in want.items()):
        data.update(want)
        secret["data"] = data
        # Written before the key exists in Garage, so a failure in between
        # leaves credentials that the next run imports, never a lost key.
        k8s("PUT", secret_path(namespace, name), secret)
        print(f"updated {namespace}/{name}")
    info = garage(
        "GET",
        "GetKeyInfo",
        query={"id": key_id, "showSecretKey": "true"},
        missing_ok=True,
    )
    if info is not None and info.get("secretAccessKey") != key_secret:
        # Never overwrite either side: the Secret may be stale, or Garage's
        # key may have been changed by hand. An operator decides (README).
        raise RuntimeError(f"{namespace}/{name}: Garage key has a different secret")
    if info is None:
        garage(
            "POST",
            "ImportKey",
            {
                "accessKeyId": key_id,
                "secretAccessKey": key_secret,
                "name": f"{namespace}/{name}",
            },
        )
        print(f"imported key {namespace}/{name}")
    # A claim renamed to another bucket must not retain its old grant.
    for previous in (info or {}).get("buckets", []):
        if previous["id"] != bucket_id:
            garage(
                "POST",
                "DenyBucketKey",
                {
                    "bucketId": previous["id"],
                    "accessKeyId": key_id,
                    "permissions": {"read": True, "write": True, "owner": True},
                },
            )
    permissions = {
        "read": access in ("read", "readwrite"),
        "write": access in ("write", "readwrite"),
        "owner": False,
    }
    # AllowBucketKey is additive. Revoke unwanted rights on every reconcile,
    # including owner, so a values change can narrow access without key rotation.
    garage(
        "POST",
        "DenyBucketKey",
        {
            "bucketId": bucket_id,
            "accessKeyId": key_id,
            "permissions": {key: not value for key, value in permissions.items()},
        },
    )
    garage(
        "POST",
        "AllowBucketKey",
        {
            "bucketId": bucket_id,
            "accessKeyId": key_id,
            "permissions": permissions,
        },
    )
    print(f"{namespace}/{name} has {access} on {bucket}")


CLAIM_LABEL = "factory.jomcgi.dev/garage-claim"


def claim_name(namespace, secret):
    return (
        "garage-claim-" + hashlib.sha256(f"{namespace}/{secret}".encode()).hexdigest()
    )


def revoke_key(key_id):
    """Take every right from a key. Returns how many buckets it had."""
    buckets = garage("GET", "GetKeyInfo", query={"id": key_id})["buckets"]
    for bucket in buckets:
        garage(
            "POST",
            "DenyBucketKey",
            {
                "bucketId": bucket["id"],
                "accessKeyId": key_id,
                "permissions": {"read": True, "write": True, "owner": True},
            },
        )
    return len(buckets)


def revoke_claim_key(namespace, name):
    # ImportKey names each managed key after its destination Secret. Query
    # Garage directly so revocation also works after that Secret disappears.
    if any(grant[1:3] == (namespace, name) for grant in GRANTS):
        return  # Bootstrap reconciles this platform-managed key separately.
    for key in garage("GET", "ListKeys"):
        if key.get("name") == f"{namespace}/{name}":
            revoke_key(key["id"])


MANAGED_KEY = re.compile(r"[a-z0-9-]+/[a-z0-9.-]+")  # ImportKey's name


# invariant: HOME-2064-1
def revoke_withdrawn_keys(grants):
    """Take the rights from each managed key that `grants` does not declare.

    `grants` must be complete: only then is a missing entry a withdrawal. The
    key, its Secret and the objects stay, so a declaration that returns gets
    the same credentials. Returns what failed."""
    if CLAIMS and len(grants) == len(GRANTS):
        # A wrong label or a failed sync can hide every claim at once.
        print("WARNING: no bucket claim found, so no key is revoked")
        return []
    declared = {f"{namespace}/{name}" for _, namespace, name, _ in grants}
    failed = []
    for key in garage("GET", "ListKeys"):
        name = key.get("name") or ""
        if name in declared or not MANAGED_KEY.fullmatch(name):
            continue
        try:
            if revoke_key(key["id"]):
                print(f"WARNING: no grant or claim declares {name}; access revoked")
        except (Exception, SystemExit) as e:
            print(f"ERROR: revocation of {name}: {e}")
            failed.append(f"revocation of {name}")
    return failed


# invariant: PLAT-8
def discover_grants():
    """Read only protected declarations in Garage, never consumer metadata."""
    denials = []
    owners = json.loads(Path(__file__).with_name("bucket-owners.json").read_text())
    path = f"/api/v1/namespaces/{NAMESPACE}/configmaps"
    query = {"limit": 100, "labelSelector": f"{CLAIM_LABEL}=true"}
    while True:
        page = k8s("GET", path + "?" + urllib.parse.urlencode(query))
        if page is None:
            raise RuntimeError("Garage authorization discovery is not authorized")
        for claim in page.get("items", []):
            meta = claim["metadata"]
            data = claim.get("data") or {}
            ns = data.get("namespace", "")
            name = data.get("secretName", "")
            bucket = data.get("bucket", "")
            access = data.get("access", "")
            if (
                meta.get("namespace") != NAMESPACE
                or set(data) != {"namespace", "secretName", "bucket", "access"}
                or not all(
                    re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", value)
                    for value in (ns, name)
                )
                or meta["name"] != claim_name(ns, name)
                or not re.fullmatch(r"[a-z0-9][a-z0-9-]{1,61}[a-z0-9]", bucket)
                or access not in ("read", "write", "readwrite")
            ):
                raise ValueError(f"invalid Garage authorization {meta['name']}")
            maximum = owners.get(bucket, {}).get(ns)
            if maximum not in (access, "readwrite"):
                try:
                    revoke_claim_key(ns, name)
                except (Exception, SystemExit) as error:
                    denials.append(f"failed to revoke {ns}/{name}: {error}")
                denials.append(f"Garage owner policy denies {ns} {access} on {bucket}")
                continue
            yield bucket, ns, name, access
        token = page.get("metadata", {}).get("continue")
        if not token:
            if denials:
                raise ValueError("; ".join(denials))
            return
        query["continue"] = token


def bootstrap():
    nodes = wait_for_nodes()
    # First: a broken node fails the bucket and key calls below.
    try:
        restarted = restart_broken_node(nodes)
    except (Exception, SystemExit) as e:
        restarted = None
        print(f"ERROR: node database check: {e}")
    if restarted:
        # The admin Service can still route to the terminating pod, so the
        # calls below could fail. The next run completes the bootstrap.
        print(f"restarted {restarted}; the next run completes the bootstrap")
        return
    ensure_layout(nodes)
    ids = {name: ensure_bucket(name) for name in BUCKETS}
    failed = []
    grants = [grant if len(grant) == 4 else (*grant, "readwrite") for grant in GRANTS]
    try:
        if CLAIMS:
            grants.extend(discover_grants())
        # Reached only with every page of claims read and accepted.
        failed.extend(revoke_withdrawn_keys(grants))
    except (Exception, SystemExit) as e:
        print(f"ERROR: claim discovery: {e}")
        failed.append("claim discovery")
    # The rule first, for every listed bucket that exists, with or without a
    # claim: a bucket gets no grant until its rule is in place, and a bucket
    # whose claim was rolled back keeps its rule and sweep.
    expiring = set()
    for name, (days, prefixes) in LIFECYCLE.items():
        try:
            if name not in ids:
                if not any(bucket == name for bucket, *_ in grants):
                    info = garage(
                        "GET",
                        "GetBucketInfo",
                        query={"globalAlias": name},
                        missing_ok=True,
                    )
                    if info is None:
                        continue  # No claim and no bucket: nothing to expire.
                    ids[name] = info["id"]
                else:
                    ids[name] = ensure_bucket(name)
            ensure_rule(ids[name], name, days, prefixes)
            expiring.add(name)
        except (Exception, SystemExit) as e:
            print(f"ERROR: lifecycle {name}: {e}")
            failed.append(f"lifecycle {name}")
    # One bad grant must not stop the others.
    for bucket, namespace, name, access in grants:
        try:
            if bucket in LIFECYCLE and bucket not in expiring:
                raise RuntimeError(f"{bucket} has no expiry rule yet; no grant")
            if bucket not in ids:
                ids[bucket] = ensure_bucket(bucket)
            ensure_grant(ids[bucket], bucket, namespace, name, access)
        except (Exception, SystemExit) as e:
            print(f"ERROR: {namespace}/{name}: {e}")
            failed.append(f"{namespace}/{name}")
    # Every bucket of this run, so the claimed ones too.
    for name, bucket_id in ids.items():
        try:
            info = garage("GET", "GetBucketInfo", query={"id": bucket_id})
            ensure_website(bucket_id, name, info)
            abort_old_uploads(bucket_id, name, info)
        except (Exception, SystemExit) as e:
            print(f"ERROR: bucket {name}: {e}")
            failed.append(f"bucket {name}")
    # Sweeps last, within one time budget, so a slow Garage never delays a
    # grant or a key import.
    deadline = time.monotonic() + SWEEP_BUDGET
    for name in sorted(expiring) if SWEEP else []:
        days, prefixes = LIFECYCLE[name]
        try:
            sweep(ids[name], name, days, prefixes, deadline)
        except (Exception, SystemExit) as e:
            print(f"ERROR: expiry sweep {name}: {e}")
            failed.append(f"expiry sweep {name}")
    # Retired prefixes get their own budget, so a long backlog there never
    # starves the consumer expiry above.
    deadline = time.monotonic() + SWEEP_BUDGET
    for name, (days, prefixes) in sorted(RETIRED.items()):
        try:
            if name not in ids:
                continue  # not one of this Garage's buckets
            sweep(ids[name], name, days, prefixes, deadline)
        except (Exception, SystemExit) as e:
            print(f"ERROR: retired sweep {name}: {e}")
            failed.append(f"retired sweep {name}")
    try:
        heal_orphan_block_refs()
    except (Exception, SystemExit) as e:
        print(f"ERROR: block resync repair: {e}")
    health = garage("GET", "GetClusterHealth")
    print(
        f"cluster {health['status']}: {health['storageNodesUp']}/{health['storageNodes']} "
        f"storage nodes up, {health['partitionsAllOk']}/{health['partitions']} partitions all ok"
    )
    if failed:
        raise SystemExit(f"grants failed: {', '.join(failed)}")


def _create_migrate_key(admin_url, token, name, expires_iso):
    for key in _garage_call(admin_url, token, "GET", "ListKeys") or []:
        if key.get("name") == name:
            _garage_call(
                admin_url,
                token,
                "POST",
                "DeleteKey",
                query={"id": key["id"]},
                missing_ok=True,
            )
    return _garage_call(
        admin_url,
        token,
        "POST",
        "CreateKey",
        {"name": name, "expiration": expires_iso},
    )


def migrate_keys():
    """Mint short-lived migration keys on source (read-only) and target
    (readwrite) Garages, ensure every source bucket exists on target, and write
    an rclone env file."""
    src_url = os.environ["SOURCE_ADMIN_URL"]
    src_token = os.environ["SOURCE_ADMIN_TOKEN"]
    dst_url = os.environ["TARGET_ADMIN_URL"]
    dst_token = os.environ["TARGET_ADMIN_TOKEN"]
    cutover_url = os.environ.get("CUTOVER_ADMIN_URL", src_url)
    env_path = Path(os.environ.get("MIGRATE_ENV_PATH", "/work/keys.env"))

    # Idempotency and retry-recovery guard: once wave -1 has scaled the old
    # StatefulSet/garage to 0 (or deleted it), the final delta copy already
    # succeeded. Checking the StatefulSet directly ensures a sync retry after
    # wave -1 (even before garage-s3-0 is ready) skips cleanly and reaches
    # wave 1 instead of blocking on a missing source pod.
    old_sts = k8s("GET", f"/apis/apps/v1/namespaces/{NAMESPACE}/statefulsets/garage")
    if old_sts is None or (old_sts.get("spec") or {}).get("replicas", 1) == 0:
        env_path.write_text("SKIP=1\n")
        print(f"old {NAMESPACE}/garage scaled to 0; skipping delta copy")
        return

    try:
        _garage_call(cutover_url, dst_token, "GET", "GetClusterHealth")
        env_path.write_text("SKIP=1\n")
        print("cutover already complete; skipping delta copy")
        return
    except (SystemExit, urllib.error.URLError, OSError):
        pass

    src_buckets = []
    for entry in _garage_call(src_url, src_token, "GET", "ListBuckets") or []:
        aliases = entry.get("globalAliases") or []
        if aliases:
            src_buckets.append((aliases[0], entry["id"]))
    src_buckets.sort()
    if not src_buckets:
        raise SystemExit("no source buckets found to migrate")

    expires = (
        datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=2)
    ).strftime("%Y-%m-%dT%H:%M:%SZ")
    src_key = _create_migrate_key(src_url, src_token, "garage-migrate-src", expires)
    dst_key = _create_migrate_key(dst_url, dst_token, "garage-migrate-dst", expires)

    for alias, src_id in src_buckets:
        dst_info = _garage_call(
            dst_url,
            dst_token,
            "GET",
            "GetBucketInfo",
            query={"globalAlias": alias},
            missing_ok=True,
        )
        if dst_info is None:
            dst_info = _garage_call(
                dst_url, dst_token, "POST", "CreateBucket", {"globalAlias": alias}
            )
            print(f"created target bucket {alias}")
        _garage_call(
            src_url,
            src_token,
            "POST",
            "AllowBucketKey",
            {
                "bucketId": src_id,
                "accessKeyId": src_key["accessKeyId"],
                "permissions": {"read": True, "write": False, "owner": False},
            },
        )
        _garage_call(
            dst_url,
            dst_token,
            "POST",
            "AllowBucketKey",
            {
                "bucketId": dst_info["id"],
                "accessKeyId": dst_key["accessKeyId"],
                "permissions": {"read": True, "write": True, "owner": False},
            },
        )

    names = " ".join(alias for alias, _ in src_buckets)
    lines = [
        f"export RCLONE_CONFIG_SRC_ACCESS_KEY_ID={shlex.quote(src_key['accessKeyId'])}",
        f"export RCLONE_CONFIG_SRC_SECRET_ACCESS_KEY={shlex.quote(src_key['secretAccessKey'])}",
        f"export RCLONE_CONFIG_DST_ACCESS_KEY_ID={shlex.quote(dst_key['accessKeyId'])}",
        f"export RCLONE_CONFIG_DST_SECRET_ACCESS_KEY={shlex.quote(dst_key['secretAccessKey'])}",
        f"BUCKETS={shlex.quote(names)}",
    ]
    env_path.write_text("\n".join(lines) + "\n")
    propagate = float(os.environ.get("GARAGE_KEY_PROPAGATE_SECONDS", "3"))
    if propagate > 0:
        time.sleep(propagate)
    print(f"prepared migration keys for {len(src_buckets)} bucket(s): {names}")


def wait_stopped():
    """Wait until the staging Garage pod is fully gone (404) so no two pods
    open the same local-path LMDB volume concurrently."""
    pod_name = os.environ.get("WAIT_POD_NAME", "garage-storage-0")
    poll = float(os.environ.get("WAIT_POLL_SECONDS", "2"))
    timeout = float(os.environ.get("WAIT_TIMEOUT_SECONDS", "180"))
    deadline = time.monotonic() + timeout
    path = f"/api/v1/namespaces/{NAMESPACE}/pods/{pod_name}"
    while True:
        if k8s("GET", path) is None:
            print(f"{NAMESPACE}/{pod_name} is gone")
            return
        if time.monotonic() > deadline:
            raise SystemExit(f"{NAMESPACE}/{pod_name} still exists after {timeout}s")
        print(f"waiting for {NAMESPACE}/{pod_name} to terminate")
        time.sleep(poll)


if __name__ == "__main__":
    {
        "secrets": ensure_secrets,
        "bootstrap": bootstrap,
        "migrate-keys": migrate_keys,
        "wait-stopped": wait_stopped,
    }[sys.argv[1]]()
