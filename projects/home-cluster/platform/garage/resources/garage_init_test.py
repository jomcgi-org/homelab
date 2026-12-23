"""Exercise discovery and reconciliation without cluster credentials."""

import copy
import importlib.util
from pathlib import Path
import urllib.parse

import pytest

SPEC = importlib.util.spec_from_file_location(
    "garage_init", Path(__file__).with_name("garage_init.py")
)
INIT = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(INIT)


def authorization():
    return {
        "metadata": {
            "namespace": "garage",
            "name": INIT.claim_name("factory-public", "mirror-s3"),
            "labels": {INIT.CLAIM_LABEL: "true"},
        },
        "data": {
            "namespace": "factory-public",
            "secretName": "mirror-s3",
            "bucket": "factory-public",
            "access": "read",
        },
    }


def test_discovery_reads_only_protected_authorizations_and_paginates(monkeypatch):
    calls = []

    def k8s(method, path, body=None, metadata_only=False):
        assert method == "GET" and body is None and not metadata_only
        url = urllib.parse.urlsplit(path)
        query = urllib.parse.parse_qs(url.query)
        calls.append((url.path, query))
        assert query["limit"] == ["100"]
        assert query["labelSelector"] == [INIT.CLAIM_LABEL + "=true"]
        # A consumer ConfigMap, including one with forged bucket/access labels,
        # is never an authorization input and is not even listed.
        assert url.path == "/api/v1/namespaces/garage/configmaps"
        if "continue" not in query:
            return {"metadata": {"continue": "claim-page"}, "items": []}
        assert query["continue"] == ["claim-page"]
        return {"items": [authorization()]}

    monkeypatch.setattr(INIT, "k8s", k8s)
    assert list(INIT.discover_grants()) == [
        ("factory-public", "factory-public", "mirror-s3", "read")
    ]
    assert len(calls) == 2


@pytest.mark.parametrize(
    "field,value",
    [
        ("namespace", "factory-db"),
        ("secretName", "factory-db-s3"),
        ("bucket", "../factory-db-backups"),
        ("access", "owner"),
        ("extra", "unrecognized"),
    ],
)
def test_invalid_authorization_cannot_reach_grant(monkeypatch, field, value):
    claim = authorization()
    claim["data"][field] = value
    monkeypatch.setattr(INIT, "k8s", lambda *args: {"items": [claim]})
    monkeypatch.setattr(INIT, "BUCKETS", [])
    monkeypatch.setattr(INIT, "GRANTS", [])
    monkeypatch.setattr(INIT, "wait_for_nodes", lambda: [])
    monkeypatch.setattr(INIT, "ensure_layout", lambda _: None)
    monkeypatch.setattr(INIT, "ensure_bucket", lambda _: pytest.fail("no bucket write"))
    monkeypatch.setattr(INIT, "ensure_grant", lambda *args: pytest.fail("no grant"))
    monkeypatch.setattr(
        INIT,
        "garage",
        lambda *args: {
            "status": "healthy",
            "storageNodesUp": 3,
            "storageNodes": 3,
            "partitionsAllOk": 1,
            "partitions": 1,
        },
    )
    with pytest.raises(SystemExit, match="claim discovery"):
        INIT.bootstrap()


def test_consumer_namespace_or_old_labels_cannot_authorize(monkeypatch):
    claim = authorization()
    claim["metadata"]["namespace"] = "factory-public"
    monkeypatch.setattr(INIT, "k8s", lambda *args: {"items": [claim]})
    with pytest.raises(ValueError, match="invalid Garage authorization"):
        list(INIT.discover_grants())
    claim["metadata"]["namespace"] = "garage"
    claim["metadata"]["labels"].update(
        {
            "factory.jomcgi.dev/garage-bucket": "factory-db-backups",
            "factory.jomcgi.dev/garage-access": "readwrite",
        }
    )
    assert list(INIT.discover_grants()) == [
        ("factory-public", "factory-public", "mirror-s3", "read")
    ]


@pytest.mark.parametrize("access", ["read", "write", "readwrite"])
@pytest.mark.parametrize("existing", [False, True])
def test_grant_is_stable_and_revokes_unwanted_permissions(
    monkeypatch, access, existing
):
    original = {
        "metadata": {"resourceVersion": "1"},
        "data": {"other": INIT.b64("preserve")},
    }
    if existing:
        original["data"].update(
            AWS_ACCESS_KEY_ID=INIT.b64("GK-existing"),
            AWS_SECRET_ACCESS_KEY=INIT.b64("existing-secret"),
        )
    state = copy.deepcopy(original)
    calls = []
    imported = None

    def k8s(method, path, body=None):
        assert path == INIT.secret_path("consumer", "bucket-s3")
        if method == "PUT":
            assert body["metadata"]["resourceVersion"] == "1"
            state.update(copy.deepcopy(body))
        else:
            assert method == "GET"
        return copy.deepcopy(state)

    def garage(method, endpoint, body=None, **kwargs):
        nonlocal imported
        calls.append((method, endpoint, body))
        if endpoint == "GetKeyInfo":
            if imported:
                return imported
            if existing:
                return {
                    "secretAccessKey": "existing-secret",
                    "buckets": [{"id": "old-bucket"}],
                }
            return None
        if endpoint == "ImportKey":
            # Persistence must precede Garage creation for crash recovery.
            assert INIT.unb64(state["data"]["AWS_ACCESS_KEY_ID"]) == body["accessKeyId"]
            imported = {"secretAccessKey": body["secretAccessKey"]}
        return {}

    monkeypatch.setattr(INIT, "k8s", k8s)
    monkeypatch.setattr(INIT, "garage", garage)
    INIT.ensure_grant("bucket-id", "factory-public", "consumer", "bucket-s3", access)
    first = copy.deepcopy(state)
    INIT.ensure_grant("bucket-id", "factory-public", "consumer", "bucket-s3", access)
    assert state == first
    assert state["data"]["other"] == original["data"]["other"]
    if existing:
        assert (
            state["data"]["AWS_ACCESS_KEY_ID"] == original["data"]["AWS_ACCESS_KEY_ID"]
        )
        assert not any(call[1] == "ImportKey" for call in calls)
        assert any(
            endpoint == "DenyBucketKey"
            and body["bucketId"] == "old-bucket"
            and body["permissions"] == {"read": True, "write": True, "owner": True}
            for _, endpoint, body in calls
        )
    else:
        assert sum(endpoint == "ImportKey" for _, endpoint, _ in calls) == 1
    grants = [body for _, endpoint, body in calls if endpoint == "AllowBucketKey"]
    expected = {
        "read": access in ("read", "readwrite"),
        "write": access in ("write", "readwrite"),
        "owner": False,
    }
    assert all(grant["permissions"] == expected for grant in grants)
    denies = [
        body
        for _, endpoint, body in calls
        if endpoint == "DenyBucketKey" and body["bucketId"] == "bucket-id"
    ]
    assert all(
        deny["permissions"] == {key: not value for key, value in expected.items()}
        for deny in denies
    )


def test_partial_credentials_never_rotate(monkeypatch):
    monkeypatch.setattr(
        INIT, "k8s", lambda *args: {"data": {"AWS_ACCESS_KEY_ID": INIT.b64("existing")}}
    )
    monkeypatch.setattr(
        INIT, "garage", lambda *args, **kwargs: pytest.fail("no Garage write")
    )
    with pytest.raises(RuntimeError, match="incomplete key pair"):
        INIT.ensure_grant(
            "bucket-id", "factory-public", "consumer", "bucket-s3", "read"
        )


def test_missing_consumer_secret_is_skipped(monkeypatch):
    monkeypatch.setattr(INIT, "k8s", lambda *args: None)
    monkeypatch.setattr(
        INIT, "garage", lambda *args, **kwargs: pytest.fail("no Garage write")
    )
    INIT.ensure_grant("bucket-id", "factory-public", "consumer", "bucket-s3", "read")


def test_authorization_discovery_permission_failure_is_visible(monkeypatch):
    monkeypatch.setattr(INIT, "k8s", lambda *args, **kwargs: None)
    with pytest.raises(
        RuntimeError, match="Garage authorization discovery is not authorized"
    ):
        list(INIT.discover_grants())


def test_discovery_rbac_and_garage_ingress():
    import yaml

    here = Path(__file__).parent
    bootstrap = list(yaml.safe_load_all((here / "bootstrap.yaml").read_text()))
    writers = []
    for doc in bootstrap:
        if doc and doc["kind"] in ("Job", "CronJob"):
            spec = doc["spec"]
            template = spec.get("template") or spec["jobTemplate"]["spec"]["template"]
            if any(
                c["command"][-1] == "bootstrap" for c in template["spec"]["containers"]
            ):
                writers.append((doc["kind"], spec.get("concurrencyPolicy")))
    assert writers == [("CronJob", "Forbid")]
    assert not any(
        doc and doc["kind"] in ("ClusterRole", "ClusterRoleBinding")
        for doc in bootstrap
    )
    role = next(doc for doc in bootstrap if doc and doc["kind"] == "Role")
    assert role["metadata"]["namespace"] == "garage"
    assert role["rules"] == [
        {"apiGroups": [""], "resources": ["configmaps"], "verbs": ["list"]},
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["garage-storage-secrets"],
            "verbs": ["get", "update"],
        },
        {
            "apiGroups": [""],
            "resources": ["pods"],
            "resourceNames": ["garage-s3-0"],
            "verbs": ["delete"],
        },
    ]
    policy = next(
        doc
        for doc in yaml.safe_load_all((here / "network-policy.yaml").read_text())
        if doc["metadata"]["name"] == "garage"
    )
    claims = [
        rule
        for rule in policy["spec"]["ingress"]
        if any(
            endpoint.get("matchLabels", {}).get("factory.jomcgi.dev/garage-client")
            == "true"
            for endpoint in rule.get("fromEndpoints", [])
        )
    ]
    assert len(claims) == 1
    assert claims[0]["toPorts"] == [{"ports": [{"port": "3900", "protocol": "TCP"}]}]
    selector = claims[0]["fromEndpoints"][0]
    assert selector["matchExpressions"] == [
        {"key": "k8s:io.kubernetes.pod.namespace", "operator": "Exists"}
    ]


NO_LIMIT = {"maxSize": None, "maxObjects": None}
# What GetBucketInfo of Garage v2.5.0 always sends for an empty bucket.
EMPTY = {
    "bytes": 0,
    "objects": 0,
    "unfinishedUploads": 0,
    "unfinishedMultipartUploadBytes": 0,
    "quotas": NO_LIMIT,
}


def in_garage(limit):
    """A limit (bytes, objects) as Garage's API takes and sends it."""
    return {"maxSize": limit[0], "maxObjects": limit[1]}


def record_garage(monkeypatch, info):
    calls = []

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        calls.append((method, endpoint, body, query))
        return {**EMPTY, **info}

    monkeypatch.setattr(INIT, "garage", garage)
    return calls


def test_only_listed_buckets_serve_a_website_with_a_quota(monkeypatch):
    assert set(INIT.WEBSITES) == {"bosun-artifacts", "bosun-libs"}
    calls = record_garage(monkeypatch, {"websiteAccess": False, "quotas": {}})
    INIT.ensure_website("id1", "bosun-artifacts")
    max_size, max_objects = INIT.WEBSITES["bosun-artifacts"]
    assert calls[-1] == (
        "POST",
        "UpdateBucket",
        {
            "websiteAccess": {
                "enabled": True,
                "indexDocument": "index.html",
                "errorDocument": None,
            },
            "quotas": {"maxSize": max_size, "maxObjects": max_objects},
        },
        {"id": "id1"},
    )


def test_website_in_place_is_not_rewritten(monkeypatch):
    max_size, max_objects = INIT.WEBSITES["bosun-artifacts"]
    calls = record_garage(
        monkeypatch,
        {
            "websiteAccess": True,
            "websiteConfig": {"indexDocument": "index.html"},
            "quotas": {"maxSize": max_size, "maxObjects": max_objects},
        },
    )
    INIT.ensure_website("id1", "bosun-artifacts")
    assert [c[1] for c in calls] == ["GetBucketInfo"]


def test_website_is_turned_off_on_other_buckets(monkeypatch):
    limit = {"quotas": in_garage(INIT.DEFAULT_LIMIT)}
    calls = record_garage(monkeypatch, {"websiteAccess": True, **limit})
    INIT.ensure_website("id2", "factory-evidence")
    assert calls[-1] == (
        "POST",
        "UpdateBucket",
        {"websiteAccess": {"enabled": False}},
        {"id": "id2"},
    )
    calls = record_garage(monkeypatch, {"websiteAccess": False, **limit})
    INIT.ensure_website("id2", "factory-evidence")
    assert [c[1] for c in calls] == ["GetBucketInfo"]


def limit_set(monkeypatch, name, **info):
    """The limit that a run writes for a bucket in this state, or None."""
    calls = record_garage(monkeypatch, info)
    INIT.ensure_website("id3", name)
    writes = [call for call in calls if call[0] == "POST"]
    if not writes:
        return None
    [(_, endpoint, body, query)] = writes
    assert (endpoint, set(body), query) == ("UpdateBucket", {"quotas"}, {"id": "id3"})
    return body["quotas"]


def test_a_bucket_gets_its_own_limit_or_the_default(monkeypatch, capsys):
    assert limit_set(monkeypatch, "hikes") == in_garage(INIT.DEFAULT_LIMIT)
    own = in_garage(INIT.LIMITS["factory-bundles"])
    assert own["maxSize"] > INIT.DEFAULT_LIMIT[0]
    assert limit_set(monkeypatch, "factory-bundles") == own
    # In place: not written again, also when the bucket fills up.
    full = {"quotas": own, "bytes": own["maxSize"], "objects": own["maxObjects"]}
    assert limit_set(monkeypatch, "factory-bundles", **full) is None
    assert "WARNING" not in capsys.readouterr().out


@pytest.mark.parametrize("used, limit", [("bytes", 0), ("objects", 1)])
def test_a_first_or_lower_limit_leaves_a_healthy_writer_room(
    monkeypatch, capsys, used, limit
):
    want = in_garage(INIT.DEFAULT_LIMIT)
    half = INIT.DEFAULT_LIMIT[limit] // 2
    higher = {key: value * 3 for key, value in want.items()}
    lower = {key: value // 4 for key, value in want.items()}
    for quotas in (NO_LIMIT, higher):
        assert limit_set(monkeypatch, "hikes", quotas=quotas, **{used: half}) == want
        assert "WARNING" not in capsys.readouterr().out
        over = {"quotas": quotas, used: half + 1}
        assert limit_set(monkeypatch, "hikes", **over) is None
        assert "WARNING: bucket hikes" in capsys.readouterr().out
    # A higher limit only gives room.
    assert limit_set(monkeypatch, "hikes", quotas=lower, **{used: half + 1}) == want


def test_no_limit_refuses_a_backup_or_a_snapshot(monkeypatch):
    import json

    owners = json.loads(Path(__file__).with_name("bucket-owners.json").read_text())
    assert set(INIT.BUCKETS) <= set(owners)
    free = {name for name in owners if name.endswith("-backups")} | {"ate-snapshots"}
    assert free == {name for name, limit in INIT.LIMITS.items() if limit is None}
    for name in free:
        assert limit_set(monkeypatch, name, bytes=2**50, objects=10**9) is None
        # A limit that is set by hand goes away.
        by_hand = in_garage(INIT.DEFAULT_LIMIT)
        assert limit_set(monkeypatch, name, quotas=by_hand) == NO_LIMIT
    # The snapshot Garage has one bucket, the same one.
    snapshots = load_profile(monkeypatch, "snapshots")
    assert [snapshots.LIMITS[name] for name in snapshots.BUCKETS] == [None]


def test_a_run_prints_what_a_bucket_holds(monkeypatch, capsys):
    held = {"bytes": 3 * 2**20, "objects": 7, "unfinishedMultipartUploadBytes": 2**19}
    for name in ("bosun-libs", "factory-db-backups", "hikes"):
        record_garage(monkeypatch, held)
        INIT.ensure_website("id3", name)
        assert (
            f"bucket {name}: 3.0 MiB in 7 objects, 0.5 MiB in unfinished uploads"
            in capsys.readouterr().out
        )


def test_the_artifact_share_key_is_read_only(monkeypatch):
    granted = []
    monkeypatch.setattr(INIT, "LIFECYCLE", {})
    monkeypatch.setattr(INIT, "RETIRED", {})
    monkeypatch.setattr(INIT, "wait_for_nodes", lambda: [])
    monkeypatch.setattr(INIT, "ensure_layout", lambda _: None)
    monkeypatch.setattr(INIT, "ensure_bucket", lambda name: "id-" + name)
    monkeypatch.setattr(INIT, "ensure_website", lambda *args: None)
    monkeypatch.setattr(INIT, "discover_grants", lambda: [])
    monkeypatch.setattr(INIT, "ensure_grant", lambda *args: granted.append(args))
    monkeypatch.setattr(INIT, "garage", lambda *args, **kwargs: {**EMPTY, **HEALTH})
    INIT.bootstrap()
    access = {(ns, name): a for _, _, ns, name, a in granted}
    assert access["factory-discord", "bosun-artifacts-share-s3"] == "read"
    assert access["factory-discord", "bosun-artifacts-s3"] == "readwrite"
    # The notes viewer (HOME-920) only reads; Bosun's notes key writes.
    assert access["factory-discord", "bosun-notes-viewer-s3"] == "read"
    assert access["factory-discord", "bosun-notes-s3"] == "readwrite"
    assert {a for a in access.values()} == {"read", "readwrite"}


def test_s3_signature_matches_the_garage_verified_go_signer():
    # projects/factory/discord/artifacts/sigv4_test.go: Garage v2.5.0
    # accepted this request; the Python signer must sign it the same way.
    import datetime

    headers, query = INIT.s3_signed(
        "DELETE",
        "/bosun-artifacts/1501965852042330302/1/a b.html",
        {},
        {},
        b"",
        "GKtest",
        "secret",
        now=datetime.datetime(2026, 11, 27, 12, 0, tzinfo=datetime.timezone.utc),
    )
    assert query == ""
    assert headers["authorization"] == (
        "AWS4-HMAC-SHA256 Credential=GKtest/20261127/garage/s3/aws4_request,"
        "SignedHeaders=host;x-amz-content-sha256;x-amz-date,"
        "Signature=ec987c602592adda8ee1f5b1bac7313c1b0df14d391f69c661e507dc03689fd2"
    )


def test_expiry_uses_a_short_lived_key(monkeypatch):
    calls, puts = [], []

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        calls.append((method, endpoint, body, query))
        if endpoint == "ListKeys":
            return [
                {"id": "GKstale", "name": INIT.LIFECYCLE_KEY},
                {"id": "GKother", "name": "x"},
            ]
        if endpoint == "CreateKey":
            return {"accessKeyId": "GKlife", "secretAccessKey": "s"}
        return {}

    def s3(method, path, query, body, key_id, secret, headers=None):
        puts.append((method, path, query, body, key_id, headers))
        return 200, {}, b""

    monkeypatch.setattr(INIT, "garage", garage)
    monkeypatch.setattr(INIT, "s3", s3)
    INIT.ensure_rule("bid", "factory-reviewer-goal-audit", 14, ["records/", "tasks/"])
    # The key expires on its own if the run dies before deleting it.
    import datetime

    ((create,),) = [(b,) for m, e, b, q in calls if e == "CreateKey"]
    expires = datetime.datetime.strptime(
        create["expiration"], "%Y-%m-%dT%H:%M:%SZ"
    ).replace(tzinfo=datetime.timezone.utc)
    left = expires - datetime.datetime.now(datetime.timezone.utc)
    assert create["name"] == INIT.LIFECYCLE_KEY
    assert datetime.timedelta(minutes=55) < left <= datetime.timedelta(hours=1)
    assert ("POST", "DeleteKey", None, {"id": "GKstale"}) in calls
    assert ("POST", "DeleteKey", None, {"id": "GKother"}) not in calls
    assert (
        "POST",
        "AllowBucketKey",
        {
            "bucketId": "bid",
            "accessKeyId": "GKlife",
            "permissions": {"read": True, "write": True, "owner": True},
        },
        None,
    ) in calls
    assert calls[-1] == ("POST", "DeleteKey", None, {"id": "GKlife"})
    probe, put = puts
    # The key is used only after an S3 call with it succeeds.
    assert probe[:3] == ("GET", "/factory-reviewer-goal-audit", {"location": ""})
    (method, path, query, body, key_id, headers) = put
    assert (method, path, query, key_id) == (
        "PUT",
        "/factory-reviewer-goal-audit",
        {"lifecycle": ""},
        "GKlife",
    )
    assert body == (
        b"<LifecycleConfiguration>"
        b"<Rule><ID>expire-records</ID><Status>Enabled</Status><Filter><Prefix>records/</Prefix></Filter>"
        b"<Expiration><Days>14</Days></Expiration></Rule>"
        b"<Rule><ID>expire-tasks</ID><Status>Enabled</Status><Filter><Prefix>tasks/</Prefix></Filter>"
        b"<Expiration><Days>14</Days></Expiration></Rule>"
        b"</LifecycleConfiguration>"
    )
    assert "Content-MD5" in headers

    # A failed request still deletes the key.
    calls.clear()
    monkeypatch.setattr(
        INIT, "s3", lambda *a, **k: (_ for _ in ()).throw(SystemExit("S3 PUT: 400"))
    )
    with pytest.raises(SystemExit):
        INIT.ensure_rule("bid", "b", 14, ["records/"])
    assert calls[-1] == ("POST", "DeleteKey", None, {"id": "GKlife"})


def test_the_goal_audit_bucket_expires_in_garage_and_init_reaches_s3():
    # HOME-1160: retention that a reviewer chart rollback cannot remove.
    import yaml

    assert INIT.LIFECYCLE["factory-reviewer-goal-audit"] == (
        14,
        ["records/", "tasks/", "invalid/"],
    )
    here = Path(__file__).parent
    docs = list(yaml.safe_load_all((here / "network-policy.yaml").read_text()))
    garage = next(d for d in docs if d["metadata"]["name"] == "garage")
    init = next(d for d in docs if d["metadata"]["name"] == "garage-init")
    admin = next(
        r
        for r in garage["spec"]["ingress"]
        if r["fromEndpoints"]
        == [{"matchLabels": {"app.kubernetes.io/name": "garage-init"}}]
    )
    assert {"port": "3900", "protocol": "TCP"} in admin["toPorts"][0]["ports"]
    out = next(
        r
        for r in init["spec"]["egress"]
        if r.get("toEndpoints")
        == [{"matchLabels": {"app.kubernetes.io/name": "garage"}}]
    )
    assert {"port": "3900", "protocol": "TCP"} in out["toPorts"][0]["ports"]


HEALTH = {
    "status": "healthy",
    "storageNodesUp": 3,
    "storageNodes": 3,
    "partitionsAllOk": 256,
    "partitions": 256,
}


def lifecycle_bootstrap(monkeypatch, claims, buckets, lifecycle_ok, sweep=None):
    granted, rules = [], []
    order = []
    monkeypatch.setattr(INIT, "BUCKETS", [])
    monkeypatch.setattr(INIT, "GRANTS", [])
    monkeypatch.setattr(INIT, "wait_for_nodes", lambda: [])
    monkeypatch.setattr(INIT, "ensure_layout", lambda _: None)
    monkeypatch.setattr(INIT, "ensure_bucket", lambda name: "id-" + name)
    monkeypatch.setattr(INIT, "discover_grants", lambda: claims)
    monkeypatch.setattr(
        INIT,
        "ensure_grant",
        lambda *args: granted.append(args) or order.append("grant"),
    )

    def ensure_rule(bucket_id, name, days, prefixes):
        if not lifecycle_ok:
            raise SystemExit("S3 PUT: 501")
        rules.append(name)
        order.append("rule")

    monkeypatch.setattr(INIT, "ensure_rule", ensure_rule)
    monkeypatch.setattr(
        INIT,
        "sweep",
        sweep or (lambda *args: order.append("sweep")),
    )
    monkeypatch.setattr(INIT, "ORDER", order, raising=False)

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        if endpoint == "GetBucketInfo":
            if "id" in query:
                return EMPTY
            name = query["globalAlias"]
            return {"id": "id-" + name} if name in buckets else None
        return [] if endpoint == "ListKeys" else HEALTH

    monkeypatch.setattr(INIT, "garage", garage)
    monkeypatch.setattr(INIT, "ensure_website", lambda *args: None)
    return granted, rules


def test_no_grant_before_the_expiry_rule(monkeypatch):
    claim = ("factory-reviewer-goal-audit", "factory", "audit-s3", "readwrite")
    granted, rules = lifecycle_bootstrap(monkeypatch, [claim], set(), True)
    INIT.bootstrap()
    assert rules == ["factory-reviewer-goal-audit"] and len(granted) == 1
    # The rule before the grant; the sweep after every grant.
    assert INIT.ORDER == ["rule", "grant", "sweep"]
    granted, _ = lifecycle_bootstrap(monkeypatch, [claim], set(), False)
    with pytest.raises(SystemExit, match="lifecycle factory-reviewer-goal-audit"):
        INIT.bootstrap()
    assert granted == []


def test_expiry_is_kept_after_the_claim_is_removed(monkeypatch):
    # A reviewer chart rollback removes the claim; the bucket and its
    # objects stay, so the rule is still reconciled.
    _, rules = lifecycle_bootstrap(
        monkeypatch, [], {"factory-reviewer-goal-audit"}, True
    )
    INIT.bootstrap()
    assert rules == ["factory-reviewer-goal-audit"]
    # No claim and no bucket: nothing is created.
    _, rules = lifecycle_bootstrap(monkeypatch, [], set(), True)
    INIT.bootstrap()
    assert rules == []


def test_sweep_expires_by_first_receipt_not_upload(monkeypatch):
    import datetime

    now = datetime.datetime(2026, 12, 20, 12, 0, tzinfo=datetime.timezone.utc)
    objects = {
        # Copied today, first received 15 days ago: past retention.
        "records/a/copied.json": (
            "2026-12-20T11:00:00.000Z",
            "2026-12-05T11:00:00.123456789Z",
        ),
        # Received 13 days ago: kept.
        "records/a/young.json": ("2026-12-07T12:00:00.000Z", "2026-12-07T12:00:00Z"),
        # Last written before the cutoff: older still, no metadata read.
        "tasks/goal-old.json": ("2026-12-01T00:00:00.000Z", None),
        # No metadata: left to the lifecycle rule.
        "tasks/goal-bare.json": ("2026-12-19T00:00:00.000Z", None),
    }
    calls = []

    def s3(method, path, query, body, key_id, secret, headers=None):
        calls.append((method, path))
        if method == "GET":
            prefix = query["prefix"]
            if prefix == "records/" and "continuation-token" not in query:
                keys, more = ["records/a/copied.json"], True
            elif prefix == "records/":
                keys, more = ["records/a/young.json"], False
            else:
                keys, more = [k for k in objects if k.startswith(prefix)], False
            items = "".join(
                f"<Contents><Key>{k}</Key><LastModified>{objects[k][0]}</LastModified></Contents>"
                for k in keys
            )
            xml = (
                '<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">'
                f"<IsTruncated>{'true' if more else 'false'}</IsTruncated>"
                + ("<NextContinuationToken>n1</NextContinuationToken>" if more else "")
                + items
                + "</ListBucketResult>"
            )
            return 200, {}, xml.encode()
        key = path.split("/", 2)[2]
        if method == "HEAD":
            created = objects[key][1]
            return 200, {"x-amz-meta-created-at": created} if created else {}, b""
        assert method == "DELETE"
        return 204, {}, b""

    monkeypatch.setattr(INIT, "s3", s3)
    deleted, skipped, complete = INIT.expire_by_receipt(
        "factory-reviewer-goal-audit", 14, ["records/", "tasks/"], "GK", "s", now=now
    )
    assert (deleted, skipped, complete) == (2, 0, True)
    deletes = {p for m, p in calls if m == "DELETE"}
    assert deletes == {
        "/factory-reviewer-goal-audit/records/a/copied.json",
        "/factory-reviewer-goal-audit/tasks/goal-old.json",
    }
    heads = {p for m, p in calls if m == "HEAD"}
    assert "/factory-reviewer-goal-audit/tasks/goal-old.json" not in heads


def test_a_failed_sweep_keeps_the_grant(monkeypatch):
    def sweep(*args):
        raise SystemExit("S3 GET: 503")

    claim = ("factory-reviewer-goal-audit", "factory", "audit-s3", "readwrite")
    granted, _ = lifecycle_bootstrap(monkeypatch, [claim], set(), True, sweep=sweep)
    with pytest.raises(SystemExit, match="expiry sweep factory-reviewer-goal-audit"):
        INIT.bootstrap()
    assert len(granted) == 1


def test_one_odd_object_cannot_fail_the_sweep(monkeypatch):
    import datetime

    now = datetime.datetime(2026, 12, 20, 12, 0, tzinfo=datetime.timezone.utc)
    created = {
        "records/a/naive.json": "2026-12-01T00:00:00",  # No timezone.
        "records/a/bad.json": "yesterday",
        "records/a/old.json": "2026-12-01T00:00:00Z",
    }

    def s3(method, path, query, body, key_id, secret, headers=None):
        if method == "GET":
            items = "".join(
                f"<Contents><Key>{k}</Key><LastModified>2026-12-19T00:00:00Z</LastModified></Contents>"
                for k in created
            )
            xml = f"<ListBucketResult><IsTruncated>false</IsTruncated>{items}</ListBucketResult>"
            return 200, {}, xml.encode()
        key = path.split("/", 2)[2]
        if method == "HEAD":
            return 200, {"x-amz-meta-created-at": created[key]}, b""
        return 204, {}, b""

    monkeypatch.setattr(INIT, "s3", s3)
    assert INIT.expire_by_receipt("b", 14, ["records/"], "GK", "s", now=now) == (
        1,
        2,
        True,
    )


def test_the_sweep_stops_at_its_time_budget(monkeypatch):
    import datetime

    clock = [0.0]
    monkeypatch.setattr(INIT.time, "monotonic", lambda: clock[0])
    calls = []

    def s3(method, path, query, body, key_id, secret, headers=None):
        calls.append(method)
        clock[0] += 10  # A slow but answering Garage.
        if method == "GET":
            items = "".join(
                f"<Contents><Key>records/a/{i}.json</Key><LastModified>2026-12-19T00:00:00Z</LastModified></Contents>"
                for i in range(100)
            )
            return (
                200,
                {},
                f"<ListBucketResult><IsTruncated>false</IsTruncated>{items}</ListBucketResult>".encode(),
            )
        return 200, {"x-amz-meta-created-at": "2026-12-19T00:00:00Z"}, b""

    monkeypatch.setattr(INIT, "s3", s3)
    now = datetime.datetime(2026, 12, 20, 12, 0, tzinfo=datetime.timezone.utc)
    deleted, skipped, complete = INIT.expire_by_receipt(
        "b", 14, ["records/"], "GK", "s", now=now, deadline=INIT.SWEEP_BUDGET
    )
    assert not complete and len(calls) <= INIT.SWEEP_BUDGET // 10 + 1


@pytest.mark.parametrize(
    "hostnames",
    [
        [],
        # An extra peer, or the wrong pod name.
        ["garage-s3-0", "garage-s3-1"],
        ["garage-0"],
    ],
)
def test_first_layout_takes_exactly_the_expected_nodes(monkeypatch, hostnames):
    calls = []

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        calls.append(endpoint)
        if endpoint == "GetClusterLayout":
            return {"roles": [], "version": 0}
        return {}

    monkeypatch.setattr(INIT, "garage", garage)
    nodes = [{"id": f"n{i}", "hostname": name} for i, name in enumerate(hostnames)]
    with pytest.raises(SystemExit, match="no layout yet"):
        INIT.ensure_layout(nodes)
    assert calls == ["GetClusterLayout"]

    calls.clear()
    INIT.ensure_layout(NODES)
    assert calls == ["GetClusterLayout", "UpdateClusterLayout", "ApplyClusterLayout"]


NODES = [
    {"id": "a" * 64, "hostname": "garage-s3-0", "isUp": True},
]
BAD_DBI = (
    "Internal error: DB error: database error: LMDB: MDB_BAD_DBI: "
    "The specified DBI handle was closed/changed unexpectedly"
)


def stats(success, error):
    return {"success": {i * 64: {"freeform": ""} for i in success}, "error": error}


def record_k8s(monkeypatch):
    calls = []
    monkeypatch.setattr(INIT, "k8s", lambda *args, **kwargs: calls.append(args))
    return calls


def test_a_node_with_a_broken_database_is_restarted(monkeypatch):
    calls = record_garage(monkeypatch, stats("", {"a" * 64: BAD_DBI}))
    deleted = record_k8s(monkeypatch)
    assert INIT.restart_broken_node(NODES) == "garage-s3-0"
    assert calls == [("GET", "GetNodeStatistics", None, {"node": "*"})]
    assert deleted == [("DELETE", "/api/v1/namespaces/garage/pods/garage-s3-0")]


@pytest.mark.parametrize(
    "result",
    [
        stats("a", {}),
        # A node that does not answer is not a database failure.
        stats("", {"a" * 64: "Timeout"}),
        # Two broken nodes: refuse to restart.
        stats("", {"a" * 64: BAD_DBI, "b" * 64: BAD_DBI}),
        # An ID that is not a current node has no pod to restart.
        stats("a", {"d" * 64: BAD_DBI}),
    ],
)
def test_no_restart_without_a_safe_single_database_failure(monkeypatch, result):
    record_garage(monkeypatch, result)
    deleted = record_k8s(monkeypatch)
    assert INIT.restart_broken_node(NODES) is None
    assert deleted == []


def test_bootstrap_continues_when_the_node_check_fails(monkeypatch):
    order = []
    monkeypatch.setattr(INIT, "wait_for_nodes", lambda: NODES)

    def broken(nodes):
        order.append("check")
        raise SystemExit("GET GetNodeStatistics: 500")

    monkeypatch.setattr(INIT, "restart_broken_node", broken)

    def layout(nodes):
        order.append("layout")
        raise RuntimeError("stop here")

    monkeypatch.setattr(INIT, "ensure_layout", layout)
    with pytest.raises(RuntimeError):
        INIT.bootstrap()
    assert order == ["check", "layout"]


def test_bootstrap_stops_after_a_restart(monkeypatch):
    monkeypatch.setattr(INIT, "wait_for_nodes", lambda: NODES)
    monkeypatch.setattr(INIT, "restart_broken_node", lambda nodes: "garage-1")

    def layout(nodes):
        raise AssertionError("bootstrap went on after a restart")

    monkeypatch.setattr(INIT, "ensure_layout", layout)
    INIT.bootstrap()


def load_profile(monkeypatch, name):
    monkeypatch.setenv("GARAGE_PROFILE", name)
    spec = importlib.util.spec_from_file_location(
        "garage_init_" + name, Path(__file__).with_name("garage_init.py")
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_the_snapshot_garage_serves_only_ate_snapshots(monkeypatch):
    # HOME-136: one copy, one bucket, one key, and no claim discovery.
    snap = load_profile(monkeypatch, "snapshots")
    assert snap.NAMESPACE == "garage-snapshots"
    assert snap.ADMIN == "http://garage-admin.garage-snapshots.svc:3903"
    assert snap.S3_ENDPOINT == "http://garage.garage-snapshots.svc:3900"
    assert snap.BUCKETS == ["ate-snapshots"]
    assert snap.GRANTS == [("ate-snapshots", "ate-system", "ate-snapshots-rf1-s3")]
    assert snap.WEBSITES == {}
    assert not snap.CLAIMS and not snap.SWEEP
    # The default profile is unchanged.
    assert INIT.NAMESPACE == "garage" and INIT.CLAIMS and INIT.SWEEP
    assert "ate-snapshots" in INIT.BUCKETS


def test_snapshot_expiry_covers_only_the_worker_actor_prefixes(monkeypatch):
    # Never a tag a new actor may be created from, nor the staged assets.
    snap = load_profile(monkeypatch, "snapshots")
    days, prefixes = snap.LIFECYCLE["ate-snapshots"]
    assert days == 1
    assert prefixes == [
        "factory-r-homelab/atespaces/factory-r-homelab/actors/",
        "factory-r-homelab-review/atespaces/factory-r-homelab-review/actors/",
    ]
    body = snap.lifecycle_xml(days, prefixes).decode()
    assert "tags/" not in body and "assets" not in body
    assert body.count("<Days>1</Days>") == 2


def test_the_snapshot_garage_never_discovers_claims_or_sweeps(monkeypatch):
    snap = load_profile(monkeypatch, "snapshots")
    rules, granted = [], []
    monkeypatch.setattr(snap, "wait_for_nodes", lambda: [])
    monkeypatch.setattr(snap, "restart_broken_node", lambda nodes: None)
    monkeypatch.setattr(snap, "ensure_layout", lambda _: None)
    monkeypatch.setattr(snap, "ensure_bucket", lambda name: "id-" + name)
    monkeypatch.setattr(snap, "ensure_website", lambda *args: None)
    monkeypatch.setattr(
        snap, "discover_grants", lambda: pytest.fail("no claim discovery")
    )
    monkeypatch.setattr(snap, "ensure_rule", lambda *args: rules.append(args))
    monkeypatch.setattr(snap, "sweep", lambda *args: pytest.fail("no sweep"))
    monkeypatch.setattr(snap, "ensure_grant", lambda *args: granted.append(args))
    denied, aborted = [], []

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        if endpoint == "GetBucketInfo":
            return {**EMPTY, "unfinishedUploads": 3}
        if endpoint == "CleanupIncompleteUploads":
            aborted.append(body["bucketId"])
            return {"uploadsDeleted": 3}
        if endpoint == "ListKeys":
            return [
                {"id": "GKnow", "name": "ate-system/ate-snapshots-rf1-s3"},
                {"id": "GKold", "name": "ate-system/old-s3"},
            ]
        if endpoint == "GetKeyInfo":
            return {"buckets": [{"id": "id-ate-snapshots"}]}
        if endpoint == "DenyBucketKey":
            denied.append(body["accessKeyId"])
        return HEALTH

    monkeypatch.setattr(snap, "garage", garage)
    snap.bootstrap()
    # Without claims, the static grants are every declaration.
    assert denied == ["GKold"]
    assert aborted == ["id-ate-snapshots"]
    assert [rule[1] for rule in rules] == ["ate-snapshots"]
    assert granted == [
        (
            "id-ate-snapshots",
            "ate-snapshots",
            "ate-system",
            "ate-snapshots-rf1-s3",
            "readwrite",
        )
    ]


def test_the_snapshot_garage_keeps_one_copy_and_its_own_rbac():
    import tomllib

    import yaml

    here = Path(__file__).parent
    config = tomllib.loads((here / "garage-snapshots.toml").read_text())
    assert config["replication_factor"] == 1
    assert config["consistency_mode"] == "consistent"
    assert config["metadata_fsync"] is True
    assert config["rpc_bind_addr"] == "127.0.0.1:3901"
    assert config["rpc_public_addr"] == "127.0.0.1:3901"
    assert "kubernetes_discovery" not in config
    assert "s3_web" not in config
    # Primary Garage is centralized on storage-1 at RF=1 with consistent mode and LMDB fsync.
    main = tomllib.loads((here / "garage.toml").read_text())
    assert main["replication_factor"] == 1
    assert main["consistency_mode"] == "consistent"
    assert main["metadata_fsync"] is True
    assert main["rpc_bind_addr"] == "127.0.0.1:3901"
    assert main["rpc_public_addr"] == "127.0.0.1:3901"
    assert "kubernetes_discovery" not in main
    assert "s3_web" in main
    docs = [
        d for d in yaml.safe_load_all((here / "garage-snapshots.yaml").read_text()) if d
    ]
    assert not any(d["kind"] in ("ClusterRole", "ClusterRoleBinding") for d in docs)
    assert all(
        d["metadata"].get("namespace") == "garage-snapshots"
        for d in docs
        if d["kind"] != "Namespace"
    )
    role = next(
        d
        for d in docs
        if d["kind"] == "Role" and d["metadata"]["name"] == "garage-init"
    )
    assert not any("configmaps" in rule["resources"] for rule in role["rules"])
    profiles = [
        env["value"]
        for d in docs
        if d["kind"] in ("Job", "CronJob")
        for container in (
            d["spec"].get("template") or d["spec"]["jobTemplate"]["spec"]["template"]
        )["spec"]["containers"]
        for env in container.get("env", [])
        if env["name"] == "GARAGE_PROFILE"
    ]
    assert profiles == ["snapshots"] * 3


def test_a_stuck_run_ends():
    import yaml

    here = Path(__file__).parent
    deadlines = {
        (file, doc["kind"], doc["metadata"]["name"]): (
            doc["spec"].get("jobTemplate", doc)["spec"].get("activeDeadlineSeconds")
        )
        for file in ("bootstrap.yaml", "garage-snapshots.yaml")
        for doc in yaml.safe_load_all((here / file).read_text())
        if doc and doc["kind"] in ("Job", "CronJob")
    }
    assert deadlines == {
        ("bootstrap.yaml", "Job", "garage-secret-init"): 1800,
        ("bootstrap.yaml", "CronJob", "garage-bootstrap"): 1800,
        ("garage-snapshots.yaml", "Job", "garage-secret-init"): 1800,
        ("garage-snapshots.yaml", "Job", "garage-bootstrap"): 1800,
        ("garage-snapshots.yaml", "CronJob", "garage-bootstrap"): 1800,
    }


def test_the_snapshot_garage_runs_one_pod_on_each_agent_node(monkeypatch):
    # Centralized on the dedicated storage node (HOME-2588).
    import yaml

    snap = load_profile(monkeypatch, "snapshots")
    docs = [
        d
        for d in yaml.safe_load_all(
            (Path(__file__).parent / "garage-snapshots.yaml").read_text()
        )
        if d
    ]
    sts = next(
        d
        for d in docs
        if d["kind"] == "StatefulSet" and d["metadata"]["name"] == "garage-s3"
    )
    assert sts["spec"]["replicas"] == snap.NODES == 1
    assert snap.QUORUM == 1
    affinity = sts["spec"]["template"]["spec"]["affinity"]
    assert affinity["nodeAffinity"] == {
        "requiredDuringSchedulingIgnoredDuringExecution": {
            "nodeSelectorTerms": [
                {
                    "matchExpressions": [
                        {
                            "key": "factory.jomcgi.dev/storage",
                            "operator": "In",
                            "values": ["true"],
                        }
                    ]
                }
            ]
        }
    }
    # The restart grant names exactly the pods there are.
    role = next(
        d
        for d in docs
        if d["kind"] == "Role" and d["metadata"]["name"] == "garage-init"
    )
    (pods,) = [r for r in role["rules"] if r["resources"] == ["pods"]]
    assert pods["resourceNames"] == [f"garage-s3-{i}" for i in range(snap.NODES)]
    # Primary Garage runs single-node RF=1 on storage-1 too.
    assert (INIT.NODES, INIT.QUORUM) == (1, 1)


def test_the_snapshot_garage_lays_out_both_agent_nodes(monkeypatch):
    snap = load_profile(monkeypatch, "snapshots")
    calls = []

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        calls.append((endpoint, body))
        if endpoint == "GetClusterLayout":
            return {"roles": [], "version": 0}
        return {}

    monkeypatch.setattr(snap, "garage", garage)
    with pytest.raises(SystemExit):
        snap.ensure_layout([{"id": "n0", "hostname": "garage-0"}])
    calls.clear()
    snap.ensure_layout([{"id": "n0", "hostname": "garage-s3-0"}])
    assert [c[0] for c in calls] == [
        "GetClusterLayout",
        "UpdateClusterLayout",
        "ApplyClusterLayout",
    ]
    assert [r["id"] for r in calls[1][1]["roles"]] == ["n0"]


def test_the_snapshot_garage_restarts_a_broken_node_beside_one_healthy(monkeypatch):
    snap = load_profile(monkeypatch, "snapshots")
    one = NODES[:1]
    stats_result = stats("", {"a" * 64: BAD_DBI})
    monkeypatch.setattr(snap, "garage", lambda *args, **kwargs: stats_result)
    deleted = []
    monkeypatch.setattr(snap, "k8s", lambda *args, **kwargs: deleted.append(args))
    assert snap.restart_broken_node(one) == "garage-s3-0"
    assert deleted == [
        ("DELETE", "/api/v1/namespaces/garage-snapshots/pods/garage-s3-0")
    ]


def block_garage(blocks, calls):
    """A fake admin API: blocks maps hash -> (errorCount, refcount, versions)."""

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        calls.append((method, endpoint, body, query))
        if endpoint == "ListBlockErrors":
            assert query == {"node": "*"}
            return {
                "success": {
                    "n1": [
                        {"blockHash": h, "errorCount": c, "refcount": r}
                        for h, (c, r, _) in blocks.items()
                    ]
                },
                "error": {},
            }
        if endpoint == "GetBlockInfo":
            _, refcount, versions = blocks[body["blockHash"]]
            return {
                "success": {query["node"]: {"refcount": refcount, "versions": versions}}
            }
        return {"success": {query["node"]: {}}, "error": {}}

    return garage


def version(ref_deleted=False, version_deleted=True):
    return {
        "versionId": "v",
        "refDeleted": ref_deleted,
        "versionDeleted": version_deleted,
        "garbageCollected": version_deleted,
    }


ON_THE_HOUR = INIT.time.struct_time((2026, 12, 4, 19, 3, 0, 4, 338, 0))
HALF_PAST = INIT.time.struct_time((2026, 12, 4, 19, 33, 0, 4, 338, 0))


def test_stale_block_refs_are_repaired_once_an_hour(monkeypatch):
    calls = []
    blocks = {"orphan": (45, 1, [version()]), "young": (1, 1, [version()])}
    monkeypatch.setattr(INIT, "garage", block_garage(blocks, calls))
    assert INIT.heal_orphan_block_refs(HALF_PAST) == []
    assert not [c for c in calls if c[1] == "LaunchRepairOperation"]
    calls.clear()
    assert INIT.heal_orphan_block_refs(ON_THE_HOUR) == []
    repairs = [c for c in calls if c[1] == "LaunchRepairOperation"]
    assert repairs == [
        ("POST", "LaunchRepairOperation", {"repairType": "blockRefs"}, {"node": "n1"})
    ]
    # A block with few errors is still being resynced, so it is not read.
    assert ("POST", "GetBlockInfo", {"blockHash": "young"}, {"node": "n1"}) not in calls


def test_a_block_with_no_reference_left_is_retried(monkeypatch):
    calls = []
    blocks = {"gone": (45, 0, [version(ref_deleted=True)])}
    monkeypatch.setattr(INIT, "garage", block_garage(blocks, calls))
    INIT.heal_orphan_block_refs(HALF_PAST)
    assert (
        "POST",
        "RetryBlockResync",
        {"blockHashes": ["gone"]},
        {"node": "n1"},
    ) in calls
    assert not [c for c in calls if c[1] == "LaunchRepairOperation"]


def test_a_block_of_a_live_object_is_never_repaired(monkeypatch):
    calls = []
    blocks = {"live": (45, 1, [version(version_deleted=False), version()])}
    monkeypatch.setattr(INIT, "garage", block_garage(blocks, calls))
    assert INIT.heal_orphan_block_refs(ON_THE_HOUR) == ["live"]
    assert [c[1] for c in calls] == ["ListBlockErrors", "GetBlockInfo"]


def test_bootstrap_continues_when_the_block_repair_fails(monkeypatch):
    def broken(now=None):
        raise SystemExit("GET ListBlockErrors: 500")

    health = {
        "status": "healthy",
        "storageNodesUp": 3,
        "storageNodes": 3,
        "partitionsAllOk": 256,
        "partitions": 256,
    }
    called = []
    monkeypatch.setattr(INIT, "heal_orphan_block_refs", broken)
    monkeypatch.setattr(INIT, "LIFECYCLE", {})
    monkeypatch.setattr(
        INIT,
        "garage",
        lambda method, endpoint, *a, **k: (
            called.append(endpoint) or {**EMPTY, **health}
        ),
    )
    monkeypatch.setattr(INIT, "wait_for_nodes", lambda: NODES)
    monkeypatch.setattr(INIT, "restart_broken_node", lambda nodes: None)
    monkeypatch.setattr(INIT, "ensure_layout", lambda nodes: None)
    monkeypatch.setattr(INIT, "ensure_bucket", lambda name: "id-" + name)
    monkeypatch.setattr(INIT, "ensure_website", lambda *args: None)
    monkeypatch.setattr(INIT, "discover_grants", lambda: [])
    monkeypatch.setattr(INIT, "ensure_rule", lambda *a: None)
    monkeypatch.setattr(INIT, "ensure_grant", lambda *a: None)
    monkeypatch.setattr(INIT, "sweep", lambda *a: None)
    INIT.bootstrap()
    assert called[-1] == "GetClusterHealth"


def test_a_node_that_answers_with_an_error_is_skipped(monkeypatch):
    calls = []
    blocks = {"orphan": (45, 1, [version()]), "gone": (45, 0, [])}
    fake = block_garage(blocks, calls)

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        if endpoint == "GetBlockInfo" and body["blockHash"] == "orphan":
            calls.append((method, endpoint, body, query))
            return {"success": {}, "error": {query["node"]: "restarting"}}
        return fake(method, endpoint, body, query, missing_ok)

    monkeypatch.setattr(INIT, "garage", garage)
    assert INIT.heal_orphan_block_refs(ON_THE_HOUR) == []
    assert (
        "POST",
        "RetryBlockResync",
        {"blockHashes": ["gone"]},
        {"node": "n1"},
    ) in calls
    assert not [c for c in calls if c[1] == "LaunchRepairOperation"]


def test_a_new_key_unknown_to_another_node_is_tried_again(monkeypatch):
    calls, probes = [], []
    unknown = {"AllowBucketKey": 2, "DeleteKey": 1}

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        calls.append(endpoint)
        if endpoint == "ListKeys":
            return []
        if endpoint == "CreateKey":
            return {"accessKeyId": "GKlife", "secretAccessKey": "s"}
        if unknown.get(endpoint):
            unknown[endpoint] -= 1
            if missing_ok:
                return None  # the real call answers a 404 so
            raise SystemExit(f"POST {endpoint}: 404")
        return {}

    def s3(method, path, query, body, key_id, secret, headers=None):
        probes.append(method)
        if method == "GET" and probes.count("GET") < 3:
            raise SystemExit(f"S3 GET {path}: 403")
        if method == "PUT" and probes.count("PUT") < 2:
            raise SystemExit(f"S3 PUT {path}: 403")
        return 200, {}, b""

    monkeypatch.setattr(INIT, "garage", garage)
    monkeypatch.setattr(INIT, "s3", s3)
    monkeypatch.setattr(INIT.time, "sleep", lambda s: None)
    INIT.ensure_rule("bid", "b", 14, ["records/"])
    assert calls.count("AllowBucketKey") == 3
    assert probes == ["GET", "GET", "GET", "PUT", "PUT"]
    assert calls.count("DeleteKey") == 2


def test_a_sweep_lists_again_when_a_node_does_not_know_its_key(monkeypatch):
    lists = []

    def s3(method, path, query, body, key_id, secret, headers=None):
        lists.append(method)
        if len(lists) < 3:
            raise SystemExit(f"S3 GET {path}: 403")
        return 200, {}, b"<ListBucketResult></ListBucketResult>"

    monkeypatch.setattr(INIT, "s3", s3)
    monkeypatch.setattr(INIT.time, "sleep", lambda s: None)
    assert INIT.expire_by_receipt("b", 14, ["records/"], "GK", "s") == (0, 0, True)
    assert lists == ["GET"] * 3


def test_a_leftover_key_that_is_already_gone_needs_no_wait(monkeypatch, capsys):
    # A node can list a key for a moment after another node deleted it. Every
    # node then answers DeleteKey with 404.
    deletes = []

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        if endpoint == "ListKeys":
            return [{"id": "GKgone", "name": INIT.LIFECYCLE_KEY}]
        if endpoint == "CreateKey":
            return {"accessKeyId": "GKlife", "secretAccessKey": "s"}
        if endpoint == "DeleteKey":
            deletes.append(query["id"])
            if not missing_ok:
                raise SystemExit("POST DeleteKey: 404")
            return None
        return {}

    monkeypatch.setattr(INIT, "garage", garage)
    monkeypatch.setattr(INIT, "s3", lambda *args, **kwargs: (200, {}, b""))
    monkeypatch.setattr(INIT.time, "sleep", lambda s: pytest.fail("no wait"))
    assert INIT.temp_key("bid", "b")["accessKeyId"] == "GKlife"
    assert deletes == ["GKgone"]
    assert "WARNING" not in capsys.readouterr().out


def test_a_key_that_stays_unknown_fails_the_run_after_bounded_tries(monkeypatch):
    calls = []

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        calls.append(endpoint)
        if endpoint == "ListKeys":
            return []
        if endpoint == "CreateKey":
            return {"accessKeyId": "GKlife", "secretAccessKey": "s"}
        if endpoint == "AllowBucketKey":
            raise SystemExit("POST AllowBucketKey: 404")
        return {}

    monkeypatch.setattr(INIT, "garage", garage)
    monkeypatch.setattr(INIT.time, "sleep", lambda s: None)
    with pytest.raises(SystemExit):
        INIT.ensure_rule("bid", "b", 14, ["records/"])
    assert calls.count("AllowBucketKey") == INIT.KEY_READY_TRIES
    assert calls[-1] == "DeleteKey"


@pytest.mark.parametrize("database", ["factory-db", "temporal-db"])
def test_a_restore_drill_has_only_read_access(database):
    import yaml

    drill = f"{database}-drill"
    assert [grant for grant in INIT.GRANTS if grant[1] == drill] == [
        (f"{database}-backups", drill, f"{database}-recovery-s3", "read")
    ]
    policies = (Path(__file__).parent / "network-policy.yaml").read_text()
    garage, *_ = yaml.safe_load_all(policies)
    sources = [
        endpoint.get("matchLabels")
        for rule in garage["spec"]["ingress"]
        for endpoint in rule.get("fromEndpoints", [])
    ]
    assert {
        "k8s:io.kubernetes.pod.namespace": drill,
        "cnpg.io/cluster": "scratch",
    } in sources


def test_retired_snapshot_prefixes_expire_after_six_hours():
    # HOME-1696: only the coder and reviewer actor prefixes of the old bucket;
    # golden tags and assets stay for a revert of #9373.
    days, prefixes = INIT.RETIRED["ate-snapshots"]
    assert days * 24 == 6
    assert prefixes == [
        "factory-r-homelab/atespaces/factory-r-homelab/actors/",
        "factory-r-homelab-review/atespaces/factory-r-homelab-review/actors/",
    ]
    assert all("tags/" not in p for p in prefixes)


def test_the_snapshot_garage_retires_nothing(monkeypatch):
    snap = load_profile(monkeypatch, "snapshots")
    assert snap.RETIRED == {}


def test_bootstrap_sweeps_retired_prefixes_with_their_age(monkeypatch):
    health = {
        "status": "healthy",
        "storageNodesUp": 3,
        "storageNodes": 3,
        "partitionsAllOk": 256,
        "partitions": 256,
    }
    swept = []
    monkeypatch.setattr(INIT, "LIFECYCLE", {})
    monkeypatch.setattr(INIT, "garage", lambda *a, **k: {**EMPTY, **health})
    monkeypatch.setattr(INIT, "wait_for_nodes", lambda: NODES)
    monkeypatch.setattr(INIT, "restart_broken_node", lambda nodes: None)
    monkeypatch.setattr(INIT, "ensure_layout", lambda nodes: None)
    monkeypatch.setattr(INIT, "ensure_bucket", lambda name: "id-" + name)
    monkeypatch.setattr(INIT, "ensure_website", lambda *args: None)
    monkeypatch.setattr(INIT, "discover_grants", lambda: [])
    monkeypatch.setattr(INIT, "ensure_grant", lambda *a: None)
    monkeypatch.setattr(INIT, "heal_orphan_block_refs", lambda now=None: [])
    monkeypatch.setattr(
        INIT,
        "sweep",
        lambda bid, name, days, prefixes, deadline: swept.append(
            (bid, name, days, prefixes)
        ),
    )
    INIT.bootstrap()
    assert swept == [
        ("id-ate-snapshots", "ate-snapshots", 0.25, INIT.RETIRED["ate-snapshots"][1])
    ]


def test_a_six_hour_age_expires_an_old_snapshot_and_keeps_a_new_one(monkeypatch):
    import datetime

    now = datetime.datetime(2026, 12, 4, 21, 0, tzinfo=datetime.timezone.utc)
    listing = (
        b'<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">'
        b"<Contents><Key>factory-r-homelab/atespaces/factory-r-homelab/actors/a/old</Key>"
        b"<LastModified>2026-12-04T14:00:00.000Z</LastModified></Contents>"
        b"<Contents><Key>factory-r-homelab/atespaces/factory-r-homelab/actors/b/new</Key>"
        b"<LastModified>2026-12-04T20:00:00.000Z</LastModified></Contents>"
        b"<IsTruncated>false</IsTruncated></ListBucketResult>"
    )
    calls = []

    def s3(method, path, query, body, key_id, secret, headers=None):
        calls.append((method, path))
        if method == "GET":
            return 200, {}, listing
        if method == "HEAD":
            return 200, {}, b""
        return 204, {}, b""

    monkeypatch.setattr(INIT, "s3", s3)
    deleted, skipped, complete = INIT.expire_by_receipt(
        "ate-snapshots",
        6 / 24,
        ["factory-r-homelab/atespaces/factory-r-homelab/actors/"],
        "k",
        "s",
        now=now,
    )
    assert (deleted, skipped, complete) == (1, 0, True)
    assert (
        "DELETE",
        "/ate-snapshots/factory-r-homelab/atespaces/factory-r-homelab/actors/a/old",
    ) in calls
    assert not [c for c in calls if c[0] == "DELETE" and c[1].endswith("/new")]


# invariant: PLAT-8
@pytest.mark.parametrize(
    "bucket,access",
    [("hikes-state", "read"), ("factory-public", "write"), ("unknown", "read")],
)
def test_owner_policy_denies_claim(monkeypatch, bucket, access):
    claim = authorization()
    claim["data"].update(bucket=bucket, access=access)
    pages = iter(
        [
            {"items": [claim], "metadata": {"continue": "next"}},
            {"items": [authorization()]},
        ]
    )
    monkeypatch.setattr(INIT, "k8s", lambda *args: next(pages))
    permissions = {"read": True, "write": True, "owner": False}

    def garage(method, endpoint, body=None, query=None):
        if endpoint == "ListKeys":
            return [{"id": "existing", "name": "factory-public/mirror-s3"}]
        if endpoint == "GetKeyInfo":
            assert query == {"id": "existing"}
            return {"buckets": [{"id": "previous-bucket"}]}
        assert (method, endpoint) == ("POST", "DenyBucketKey")
        assert body["bucketId"] == "previous-bucket"
        assert body["accessKeyId"] == "existing"
        for permission, revoke in body["permissions"].items():
            if revoke:
                permissions[permission] = False

    monkeypatch.setattr(INIT, "garage", garage)
    grants = INIT.discover_grants()
    assert next(grants) == ("factory-public", "factory-public", "mirror-s3", "read")
    with pytest.raises(ValueError, match="owner policy denies"):
        next(grants)
    assert not any(permissions.values())


class Store:
    """Garage's keys and buckets, and the cluster's claims and Secrets.

    The answers follow Garage v2.5.0: GetKeyInfo leaves out a bucket on which
    the key has no right, and an unknown key is a 404."""

    def __init__(self):
        self.claims, self.secrets, self.keys = {}, {}, {}
        self.websites, self.locked, self.limits = set(), set(), {}
        self.uploads = {}  # Hours since the start of each unfinished upload.
        self.cut_off = []  # Each key that lost its last right on a bucket.
        self.last_page_fails = False

    def claim(self, name, bucket):
        self.claims[name] = {
            "metadata": {
                "namespace": "garage",
                "name": INIT.claim_name("factory-public", name),
            },
            "data": {
                "namespace": "factory-public",
                "secretName": name,
                "bucket": bucket,
                "access": "read",
            },
        }

    def k8s(self, method, path, body=None):
        url = urllib.parse.urlsplit(path)
        name = url.path.rsplit("/", 1)[1]
        if name != "configmaps":
            if method == "PUT":
                self.secrets[name] = copy.deepcopy(body)
            return copy.deepcopy(self.secrets.get(name, {}))
        # One claim on each page, then an empty last page.
        page = int(urllib.parse.parse_qs(url.query).get("continue", ["0"])[0])
        claims = list(self.claims.values())
        if page < len(claims):
            return {"items": [claims[page]], "metadata": {"continue": str(page + 1)}}
        if self.last_page_fails:
            raise SystemExit(f"GET {url.path}: 410")
        return {"items": []}

    def garage(self, method, endpoint, body=None, query=None, missing_ok=False):
        if endpoint == "GetBucketInfo":
            bucket = query.get("id") or "id-" + query["globalAlias"]
            return {
                **EMPTY,
                "id": bucket,
                "websiteAccess": bucket in self.websites,
                "quotas": self.limits.get(bucket, NO_LIMIT),
                "unfinishedUploads": len(self.uploads.get(bucket, [])),
            }
        if endpoint == "CleanupIncompleteUploads":
            bucket, seconds = body["bucketId"], body["olderThanSecs"]
            if bucket in self.locked:
                raise SystemExit(f"{method} {endpoint}: 500")
            # This call reads every object, so it must have something to do.
            assert (old := self.uploads[bucket])
            self.uploads[bucket] = [age for age in old if age * 3600 <= seconds]
            return {"uploadsDeleted": len(old) - len(self.uploads[bucket])}
        if endpoint == "UpdateBucket":
            if "quotas" in body:
                if query["id"] in self.locked:
                    raise SystemExit(f"{method} {endpoint}: 500")
                self.limits[query["id"]] = body["quotas"]
                return {}
            assert body == {"websiteAccess": {"enabled": False}}
            self.websites.discard(query["id"])
            return {}
        if endpoint == "ListKeys":
            return [{"id": i, "name": key["name"]} for i, key in self.keys.items()]
        if endpoint == "GetKeyInfo":
            key = self.keys.get(query["id"])
            if key is None:
                assert missing_ok
                return None
            held = [{"id": b} for b, rights in key["rights"].items() if rights]
            return {"secretAccessKey": key["secret"], "buckets": held}
        if endpoint == "ImportKey":
            self.keys[body["accessKeyId"]] = {
                "name": body["name"],
                "secret": body["secretAccessKey"],
                "rights": {},
            }
            return {}
        if endpoint in ("AllowBucketKey", "DenyBucketKey"):
            key = self.keys[body["accessKeyId"]]
            if key["name"] in self.locked:
                raise SystemExit(f"{method} {endpoint}: 500")
            rights = key["rights"].setdefault(body["bucketId"], set())
            named = {right for right, on in body["permissions"].items() if on}
            if endpoint == "AllowBucketKey":
                rights |= named
            elif rights and rights <= named:
                self.cut_off.append(key["name"])
                rights.clear()
            else:
                rights -= named
            return {}
        return {"success": {}} if endpoint == "ListBlockErrors" else HEALTH

    def rights(self):
        return {
            key["name"]: {
                b: set(rights) for b, rights in key["rights"].items() if rights
            }
            for key in self.keys.values()
        }


MIRROR, STARS, STATIC = (
    "factory-public/mirror-s3",
    "factory-public/stars-s3",
    "platform/static-s3",
)


@pytest.fixture
def store(monkeypatch):
    """One static grant and two claims, after a first run."""
    store = Store()
    settings = {
        "k8s": store.k8s,
        "garage": store.garage,
        "BUCKETS": ["static"],
        "GRANTS": [("static", "platform", "static-s3")],
        "LIFECYCLE": {},
        "RETIRED": {},
        "wait_for_nodes": lambda: NODES,
        "restart_broken_node": lambda nodes: None,
        "ensure_layout": lambda nodes: None,
    }
    for name, value in settings.items():
        monkeypatch.setattr(INIT, name, value)
    store.claim("mirror-s3", "factory-public")
    store.claim("stars-s3", "stars-forecast")
    INIT.bootstrap()
    assert store.rights() == {
        STATIC: {"id-static": {"read", "write"}},
        MIRROR: {"id-factory-public": {"read"}},
        STARS: {"id-stars-forecast": {"read"}},
    }
    return store


# invariant: HOME-2064-1
def test_a_withdrawn_claim_loses_its_access(store):
    before, credentials = store.rights(), copy.deepcopy(store.secrets)
    claim = store.claims.pop("mirror-s3")
    for _ in range(2):
        INIT.bootstrap()
        assert store.rights() == {**before, MIRROR: {}}
    # The other keys keep their access during a run too.
    assert store.cut_off == [MIRROR]
    # The key and the Secret stay, so a claim that returns gets the same
    # credentials.
    store.claims["mirror-s3"] = claim
    INIT.bootstrap()
    assert store.rights() == before
    assert store.secrets == credentials


# invariant: HOME-2064-1
def test_a_removed_static_grant_loses_its_access(store, monkeypatch):
    before = store.rights()
    monkeypatch.setattr(INIT, "GRANTS", [])
    INIT.bootstrap()
    assert store.rights() == {**before, STATIC: {}}


def test_an_unreadable_claim_list_revokes_nothing(store):
    before = store.rights()
    del store.claims["mirror-s3"]
    store.last_page_fails = True
    with pytest.raises(SystemExit, match="claim discovery"):
        INIT.bootstrap()
    assert store.rights() == before


def test_an_empty_claim_list_revokes_nothing(store, capsys):
    # A wrong label or a failed sync can hide every claim at once.
    before = store.rights()
    store.claims.clear()
    INIT.bootstrap()
    assert store.rights() == before
    assert "WARNING: no bucket claim" in capsys.readouterr().out


def test_a_key_that_garage_init_did_not_name_keeps_its_access(store):
    store.keys["GKmanual"] = {
        "name": "operator",
        "secret": "s",
        "rights": {"id-static": {"read"}},
    }
    INIT.bootstrap()
    assert store.rights()["operator"] == {"id-static": {"read"}}


def test_a_failed_revocation_fails_the_run_after_the_grants(store):
    for name in ("mirror-s3", "stars-s3"):
        del store.claims[name]
    store.claim("summits-s3", "ukv-summits")
    store.locked.add(MIRROR)
    with pytest.raises(SystemExit, match=f"revocation of {MIRROR}"):
        INIT.bootstrap()
    rights = store.rights()
    assert rights[MIRROR] == {"id-factory-public": {"read"}}
    # The other withdrawn key and the new grant do not wait for it.
    assert rights[STARS] == {}
    assert rights["factory-public/summits-s3"] == {"id-ukv-summits": {"read"}}


def test_every_bucket_of_a_run_has_a_limit(store):
    names = ("static", "factory-public", "stars-forecast")
    limits = copy.deepcopy(store.limits)
    assert set(limits) == {"id-" + name for name in names}
    assert all(limit["maxSize"] and limit["maxObjects"] for limit in limits.values())
    # A new claim's bucket too, and a changed limit comes back.
    store.claim("summits-s3", "ukv-summits")
    store.limits["id-static"] = NO_LIMIT
    INIT.bootstrap()
    assert store.limits == {**limits, "id-ukv-summits": limits["id-static"]}


def test_a_failed_limit_fails_the_run_after_the_other_buckets(store):
    store.limits.clear()
    store.locked.add("id-static")
    with pytest.raises(SystemExit, match="static"):
        INIT.bootstrap()
    assert set(store.limits) == {"id-factory-public", "id-stars-forecast"}


def test_a_run_aborts_only_the_uploads_that_their_clients_left(store, capsys):
    store.uploads = {"id-static": [1, 7, 500], "id-stars-forecast": [7]}
    INIT.bootstrap()
    # A client can still finish an upload of the last hour.
    assert store.uploads == {"id-static": [1], "id-stars-forecast": []}
    out = capsys.readouterr().out
    assert "bucket static: aborted the old uploads of 2 objects" in out
    INIT.bootstrap()
    assert store.uploads == {"id-static": [1], "id-stars-forecast": []}
    assert "aborted" not in capsys.readouterr().out


def test_a_failed_abort_fails_the_run_after_the_other_buckets(store):
    store.uploads = {"id-static": [7], "id-stars-forecast": [7]}
    store.locked.add("id-static")
    with pytest.raises(SystemExit, match="bucket static"):
        INIT.bootstrap()
    assert store.uploads == {"id-static": [7], "id-stars-forecast": []}


def test_a_claimed_bucket_serves_no_website(store):
    store.websites.add("id-stars-forecast")
    INIT.bootstrap()
    assert store.websites == set()


@pytest.mark.parametrize(
    "guide",
    [
        "factory/ARCHITECTURE.md",
        "factory/discord/server-agents.md",
        "home-assistant/README.md",
    ],
)
def test_guides_describe_primary_garage_quorum(guide):
    projects = Path(__file__).parents[4]
    path = projects / guide
    text = " ".join(path.read_text().split())
    assert "write quorum 1" not in text.lower()
    assert "one node on `storage-1` holds the single copy of each object" in text
    assert (
        "while `storage-1` is down, s3 reads and writes wait for its return"
        in text.lower()
    )


# invariant: PLAT-8
def test_factory_v2_buckets_are_static_private_grants():
    import json

    import yaml

    here = Path(__file__).parent
    owners = json.loads((here / "bucket-owners.json").read_text())
    expected = [
        ("factory-bundles", "factory", "factory-bundles-s3"),
        ("factory-intsec-bundles", "factory", "factory-intsec-bundles-s3"),
        ("temporal-db-backups", "temporal-db", "temporal-db-s3"),
    ]
    for bucket, namespace, secret in expected:
        assert bucket in INIT.BUCKETS
        assert (bucket, namespace, secret) in INIT.GRANTS
        assert bucket not in INIT.WEBSITES
        # Static platform buckets allow no dynamic ConfigMap claims.
        assert owners[bucket] == {}

    policy = next(
        doc
        for doc in yaml.safe_load_all((here / "network-policy.yaml").read_text())
        if doc["metadata"]["name"] == "garage"
    )
    s3_rule = next(
        rule
        for rule in policy["spec"]["ingress"]
        if rule["toPorts"] == [{"ports": [{"port": "3900", "protocol": "TCP"}]}]
    )
    endpoints = [e.get("matchLabels", {}) for e in s3_rule["fromEndpoints"]]
    assert {
        "k8s:io.kubernetes.pod.namespace": "temporal-db",
        "cnpg.io/cluster": "temporal-db",
    } in endpoints
    assert {
        "k8s:io.kubernetes.pod.namespace": "factory",
        "app.kubernetes.io/name": "factory-artifacts",
    } in endpoints
    assert {
        "k8s:io.kubernetes.pod.namespace": "factory",
        "app.kubernetes.io/name": "factory-artifacts-intsec",
    } in endpoints


def test_storage_staging_profiles_and_manifests(monkeypatch):
    import tomllib

    import yaml

    here = Path(__file__).parent
    for toml_name in (
        "garage-storage.toml",
        "garage-snapshots-storage.toml",
    ):
        cfg = tomllib.loads((here / toml_name).read_text())
        assert cfg["replication_factor"] == 1
        assert cfg["consistency_mode"] == "consistent"
        assert cfg["metadata_fsync"] is True
        assert cfg["rpc_bind_addr"] == "127.0.0.1:3901"
        assert cfg["rpc_public_addr"] == "127.0.0.1:3901"
        assert "kubernetes_discovery" not in cfg
        assert "s3_web" not in cfg

    docs = [
        d for d in yaml.safe_load_all((here / "garage-storage.yaml").read_text()) if d
    ]
    assert not any(d["kind"] in ("ClusterRole", "ClusterRoleBinding") for d in docs)
    statefulsets = [d for d in docs if d["kind"] == "StatefulSet"]
    assert {d["metadata"]["namespace"] for d in statefulsets} == {
        "garage",
        "garage-snapshots",
    }
    for sts in statefulsets:
        assert sts["metadata"]["name"] == "garage-storage"
        assert sts["spec"]["replicas"] == 0
        assert sts["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"] == "-1"
        pod_spec = sts["spec"]["template"]["spec"]
        assert pod_spec["priorityClassName"] == "factory-platform"
        assert pod_spec["automountServiceAccountToken"] is False
        assert pod_spec["affinity"]["nodeAffinity"] == {
            "requiredDuringSchedulingIgnoredDuringExecution": {
                "nodeSelectorTerms": [
                    {
                        "matchExpressions": [
                            {
                                "key": "factory.jomcgi.dev/storage",
                                "operator": "In",
                                "values": ["true"],
                            }
                        ]
                    }
                ]
            }
        }
    for job in (d for d in docs if d["kind"] == "Job"):
        assert job["spec"]["activeDeadlineSeconds"] >= 1800
        if job["metadata"]["name"] == "garage-migrate-copy":
            ann = job["metadata"]["annotations"]
            assert ann["argocd.argoproj.io/hook"] == "Sync"
            assert ann["argocd.argoproj.io/sync-wave"] == "-2"
            pod = job["spec"]["template"]["spec"]
            assert pod["restartPolicy"] == "Never"
            init_env = {
                e["name"]: e.get("value") for e in pod["initContainers"][0]["env"]
            }
            assert "garage-0.garage-headless" in init_env["SOURCE_ADMIN_URL"]
            assert "garage-admin" in init_env["CUTOVER_ADMIN_URL"]
            script = pod["containers"][0]["command"][-1]
            assert "--metadata" in script
            assert "--update" in script
            assert "--bwlimit" in script
        if job["metadata"]["name"] == "garage-storage-wait-stopped":
            ann = job["metadata"]["annotations"]
            assert ann["argocd.argoproj.io/hook"] == "Sync"
            assert ann["argocd.argoproj.io/sync-wave"] == "0"

    storage = load_profile(monkeypatch, "storage")
    assert (storage.NODES, storage.QUORUM, storage.POD_PREFIX) == (
        1,
        1,
        "garage-storage",
    )
    assert storage.READ_ONLY_SECRETS is True
    assert storage.S3_ENDPOINT == "http://garage.garage.svc:3900"
    assert storage.S3_DATA_ENDPOINT == "http://garage-storage.garage.svc:3900"

    snap_storage = load_profile(monkeypatch, "snapshots-storage")
    assert (snap_storage.NODES, snap_storage.QUORUM, snap_storage.POD_PREFIX) == (
        1,
        1,
        "garage-storage",
    )
    assert snap_storage.READ_ONLY_SECRETS is True
    assert snap_storage.S3_ENDPOINT == "http://garage.garage-snapshots.svc:3900"
    assert (
        snap_storage.S3_DATA_ENDPOINT
        == "http://garage-storage.garage-snapshots.svc:3900"
    )


def test_storage_profile_never_mutates_consumer_secrets(monkeypatch):
    storage = load_profile(monkeypatch, "storage")
    imported = []

    def k8s(method, path, body=None, metadata_only=False):
        assert method == "GET", f"staging profile must never mutate {path}"
        if path.endswith("/empty-s3"):
            return {"data": {}}
        return {
            "data": {
                "AWS_ACCESS_KEY_ID": storage.b64("GKexisting0000000000000000"),
                "AWS_SECRET_ACCESS_KEY": storage.b64("a" * 64),
            }
        }

    def garage(method, endpoint, body=None, query=None, missing_ok=False):
        if endpoint == "GetKeyInfo":
            return None
        if endpoint == "ImportKey":
            imported.append(body["name"])
        return {}

    monkeypatch.setattr(storage, "k8s", k8s)
    monkeypatch.setattr(storage, "garage", garage)
    storage.ensure_grant("b1", "factory-bundles", "factory", "empty-s3")
    storage.ensure_grant("b1", "factory-bundles", "factory", "factory-bundles-s3")
    assert imported == ["factory/factory-bundles-s3"]


def test_migrate_keys_mints_scoped_expiring_keys_and_writes_env(monkeypatch, tmp_path):
    env_file = tmp_path / "keys.env"
    monkeypatch.setenv("SOURCE_ADMIN_URL", "http://src:3903")
    monkeypatch.setenv("SOURCE_ADMIN_TOKEN", "src-tok")
    monkeypatch.setenv("TARGET_ADMIN_URL", "http://dst:3903")
    monkeypatch.setenv("TARGET_ADMIN_TOKEN", "dst-tok")
    monkeypatch.setenv("MIGRATE_ENV_PATH", str(env_file))
    monkeypatch.setenv("GARAGE_KEY_PROPAGATE_SECONDS", "0")
    monkeypatch.setattr(
        INIT,
        "k8s",
        lambda method, path, *args, **kwargs: {"spec": {"replicas": 3}},
    )

    calls = []

    def fake_call(
        admin_url, token, method, endpoint, body=None, query=None, missing_ok=False
    ):
        if (
            endpoint == "GetClusterHealth"
            and admin_url == "http://src:3903"
            and token == "dst-tok"
        ):
            raise SystemExit("GET GetClusterHealth: 403")
        calls.append((admin_url, method, endpoint, body, query))
        if endpoint == "ListBuckets":
            return [
                {"id": "src-b1", "globalAliases": ["alpha"]},
                {"id": "src-b2", "globalAliases": ["beta"]},
                {"id": "src-orphan", "globalAliases": []},
            ]
        if endpoint == "ListKeys":
            if admin_url == "http://src:3903":
                return [{"id": "GKold", "name": "garage-migrate-src"}]
            return []
        if endpoint == "CreateKey":
            prefix = "SRC" if admin_url == "http://src:3903" else "DST"
            return {
                "accessKeyId": f"GK{prefix}123",
                "secretAccessKey": f"{prefix}-secret",
            }
        if endpoint == "GetBucketInfo":
            return {"id": "dst-b1"} if query["globalAlias"] == "alpha" else None
        if endpoint == "CreateBucket":
            return {"id": "dst-b2"}
        return {}

    monkeypatch.setattr(INIT, "_garage_call", fake_call)
    INIT.migrate_keys()

    # Leftover key deleted on source.
    assert ("http://src:3903", "POST", "DeleteKey", None, {"id": "GKold"}) in calls
    # Missing target bucket created.
    assert (
        "http://dst:3903",
        "POST",
        "CreateBucket",
        {"globalAlias": "beta"},
        None,
    ) in calls
    # Source key is strictly read-only; target key is readwrite without owner.
    src_allows = [
        c[3] for c in calls if c[0] == "http://src:3903" and c[2] == "AllowBucketKey"
    ]
    dst_allows = [
        c[3] for c in calls if c[0] == "http://dst:3903" and c[2] == "AllowBucketKey"
    ]
    assert all(
        a["permissions"] == {"read": True, "write": False, "owner": False}
        for a in src_allows
    )
    assert all(
        a["permissions"] == {"read": True, "write": True, "owner": False}
        for a in dst_allows
    )
    text = env_file.read_text()
    assert "export RCLONE_CONFIG_SRC_ACCESS_KEY_ID=GKSRC123" in text
    assert "export RCLONE_CONFIG_DST_ACCESS_KEY_ID=GKDST123" in text
    assert "BUCKETS='alpha beta'" in text


def test_migrate_keys_skips_after_cutover(monkeypatch, tmp_path):
    env_file = tmp_path / "keys.env"
    monkeypatch.setenv("CUTOVER_ADMIN_URL", "http://cutover:3903")
    monkeypatch.setenv("SOURCE_ADMIN_URL", "http://src:3903")
    monkeypatch.setenv("SOURCE_ADMIN_TOKEN", "src-tok")
    monkeypatch.setenv("TARGET_ADMIN_URL", "http://dst:3903")
    monkeypatch.setenv("TARGET_ADMIN_TOKEN", "dst-tok")
    monkeypatch.setenv("MIGRATE_ENV_PATH", str(env_file))
    monkeypatch.setattr(
        INIT,
        "k8s",
        lambda method, path, *args, **kwargs: {"spec": {"replicas": 3}},
    )

    def fake_call(
        admin_url, token, method, endpoint, body=None, query=None, missing_ok=False
    ):
        assert (admin_url, token, endpoint) == (
            "http://cutover:3903",
            "dst-tok",
            "GetClusterHealth",
        )
        return {"status": "healthy"}

    monkeypatch.setattr(INIT, "_garage_call", fake_call)
    INIT.migrate_keys()
    assert env_file.read_text() == "SKIP=1\n"


@pytest.mark.parametrize("sts_obj", [None, {"spec": {"replicas": 0}}])
def test_migrate_keys_skips_when_old_statefulset_scaled_to_zero(
    monkeypatch, tmp_path, sts_obj
):
    env_file = tmp_path / "keys.env"
    monkeypatch.setenv("CUTOVER_ADMIN_URL", "http://cutover:3903")
    monkeypatch.setenv("SOURCE_ADMIN_URL", "http://src:3903")
    monkeypatch.setenv("SOURCE_ADMIN_TOKEN", "src-tok")
    monkeypatch.setenv("TARGET_ADMIN_URL", "http://dst:3903")
    monkeypatch.setenv("TARGET_ADMIN_TOKEN", "dst-tok")
    monkeypatch.setenv("MIGRATE_ENV_PATH", str(env_file))
    monkeypatch.setattr(
        INIT,
        "k8s",
        lambda method, path, *args, **kwargs: sts_obj,
    )
    monkeypatch.setattr(
        INIT,
        "_garage_call",
        lambda *args, **kwargs: pytest.fail(
            "must skip without calling source or cutover admin when old StatefulSet is scaled to 0"
        ),
    )
    INIT.migrate_keys()
    assert env_file.read_text() == "SKIP=1\n"


def test_wait_stopped_waits_until_pod_is_gone(monkeypatch):
    monkeypatch.setenv("WAIT_POD_NAME", "garage-storage-0")
    monkeypatch.setenv("WAIT_POLL_SECONDS", "0")
    monkeypatch.setenv("WAIT_TIMEOUT_SECONDS", "5")
    responses = [{"metadata": {"name": "garage-storage-0"}}, None]
    calls = []

    def fake_k8s(method, path, body=None, metadata_only=False):
        calls.append((method, path))
        return responses.pop(0)

    monkeypatch.setattr(INIT, "k8s", fake_k8s)
    INIT.wait_stopped()
    assert calls == [
        ("GET", "/api/v1/namespaces/garage/pods/garage-storage-0"),
        ("GET", "/api/v1/namespaces/garage/pods/garage-storage-0"),
    ]
