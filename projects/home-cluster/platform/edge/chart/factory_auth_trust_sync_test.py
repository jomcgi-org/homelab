"""Unit tests for the factory-auth-trust-sync Job script."""

import base64
import importlib.util
import os
from pathlib import Path

import pytest


def _load_module():
    path = Path(
        os.environ.get(
            "SYNC_SCRIPT",
            Path(__file__).resolve().parent / "files/factory_auth_trust_sync.py",
        )
    )
    spec = importlib.util.spec_from_file_location("factory_auth_trust_sync", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


SYNC = _load_module()
SAMPLE_CA = "-----BEGIN CERTIFICATE-----\nMIIBFAKECERT==\n-----END CERTIFICATE-----\n"
UPDATED_CA = "-----BEGIN CERTIFICATE-----\nMIIBNEWCERT==\n-----END CERTIFICATE-----\n"


class FakeClient:
    def __init__(self, responses):
        self._responses = list(responses)
        self.calls = []

    def request(self, method, path, body=None, allow_statuses=()):
        self.calls.append((method, path, body, allow_statuses))
        status, payload = self._responses.pop(0)
        if status >= 400 and status not in allow_statuses:
            raise SystemExit(f"{method} {path}: {status}")
        return status, payload


class FakeClock:
    def __init__(self):
        self.now = 0.0
        self.sleeps = []

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.sleeps.append(seconds)
        self.now += seconds


def _b64(text):
    return base64.b64encode(text.encode("utf-8")).decode("ascii")


def test_wait_for_ca_cert_polls_until_pem_present():
    clock = FakeClock()
    client = FakeClient(
        [
            (404, None),
            (200, {"metadata": {"name": "factory-auth-internal-ca"}, "data": {}}),
            (
                200,
                {
                    "metadata": {"name": "factory-auth-internal-ca"},
                    "data": {"ca.crt": _b64("not-a-cert")},
                },
            ),
            (
                200,
                {
                    "metadata": {"name": "factory-auth-internal-ca"},
                    "data": {"ca.crt": _b64(SAMPLE_CA)},
                },
            ),
        ]
    )
    got = SYNC.wait_for_ca_cert(
        client,
        "edge",
        timeout=60.0,
        poll_interval=5.0,
        monotonic=clock.monotonic,
        sleep=clock.sleep,
    )
    assert got == SAMPLE_CA
    assert clock.sleeps == [5.0, 5.0, 5.0]
    assert all(
        method == "GET"
        and path == "/api/v1/namespaces/edge/secrets/factory-auth-internal-ca"
        for method, path, _, _ in client.calls
    )


def test_wait_for_ca_cert_times_out():
    clock = FakeClock()
    client = FakeClient([(404, None), (404, None), (404, None)])
    with pytest.raises(
        SystemExit, match="timed out waiting for edge/factory-auth-internal-ca"
    ):
        SYNC.wait_for_ca_cert(
            client,
            "edge",
            timeout=10.0,
            poll_interval=5.0,
            monotonic=clock.monotonic,
            sleep=clock.sleep,
        )
    assert clock.sleeps == [5.0, 5.0]


def test_sync_configmap_updates_when_stale_and_skips_when_current():
    cm_path = "/api/v1/namespaces/edge/configmaps/factory-auth-internal-ca"
    client = FakeClient(
        [
            (
                200,
                {
                    "metadata": {
                        "name": "factory-auth-internal-ca",
                        "resourceVersion": "7",
                    }
                },
            ),
            (
                200,
                {
                    "metadata": {
                        "name": "factory-auth-internal-ca",
                        "resourceVersion": "8",
                    }
                },
            ),
        ]
    )
    assert SYNC.sync_configmap(client, "edge", SAMPLE_CA) is True
    assert client.calls == [
        ("GET", cm_path, None, ()),
        (
            "PUT",
            cm_path,
            {
                "metadata": {
                    "name": "factory-auth-internal-ca",
                    "resourceVersion": "7",
                },
                "data": {"ca.crt": SAMPLE_CA},
            },
            (),
        ),
    ]

    noop_client = FakeClient(
        [
            (
                200,
                {
                    "metadata": {
                        "name": "factory-auth-internal-ca",
                        "resourceVersion": "8",
                    },
                    "data": {"ca.crt": SAMPLE_CA},
                },
            )
        ]
    )
    assert SYNC.sync_configmap(noop_client, "edge", SAMPLE_CA) is False
    assert len(noop_client.calls) == 1


def test_sync_cluster_trust_bundle_creates_on_404():
    collection = "/apis/certificates.k8s.io/v1/clustertrustbundles"
    item = f"{collection}/factory-auth-internal"
    client = FakeClient(
        [(404, None), (201, {"metadata": {"name": "factory-auth-internal"}})]
    )
    assert SYNC.sync_cluster_trust_bundle(client, SAMPLE_CA) is True
    assert client.calls == [
        ("GET", item, None, (404,)),
        (
            "POST",
            collection,
            {
                "apiVersion": "certificates.k8s.io/v1",
                "kind": "ClusterTrustBundle",
                "metadata": {"name": "factory-auth-internal"},
                "spec": {"trustBundle": SAMPLE_CA},
            },
            (409,),
        ),
    ]


def test_sync_cluster_trust_bundle_handles_create_conflict_and_updates():
    collection = "/apis/certificates.k8s.io/v1/clustertrustbundles"
    item = f"{collection}/factory-auth-internal"
    client = FakeClient(
        [
            (404, None),
            (409, None),
            (
                200,
                {
                    "apiVersion": "certificates.k8s.io/v1",
                    "kind": "ClusterTrustBundle",
                    "metadata": {
                        "name": "factory-auth-internal",
                        "resourceVersion": "3",
                    },
                    "spec": {"trustBundle": SAMPLE_CA},
                },
            ),
            (
                200,
                {"metadata": {"name": "factory-auth-internal", "resourceVersion": "4"}},
            ),
        ]
    )
    assert SYNC.sync_cluster_trust_bundle(client, UPDATED_CA) is True
    assert client.calls[-1] == (
        "PUT",
        item,
        {
            "apiVersion": "certificates.k8s.io/v1",
            "kind": "ClusterTrustBundle",
            "metadata": {"name": "factory-auth-internal", "resourceVersion": "3"},
            "spec": {"trustBundle": UPDATED_CA},
        },
        (),
    )


def test_sync_cluster_trust_bundle_noop_when_current():
    item = "/apis/certificates.k8s.io/v1/clustertrustbundles/factory-auth-internal"
    client = FakeClient(
        [
            (
                200,
                {
                    "apiVersion": "certificates.k8s.io/v1",
                    "kind": "ClusterTrustBundle",
                    "metadata": {
                        "name": "factory-auth-internal",
                        "resourceVersion": "4",
                    },
                    "spec": {"trustBundle": SAMPLE_CA},
                },
            )
        ]
    )
    assert SYNC.sync_cluster_trust_bundle(client, SAMPLE_CA) is False
    assert client.calls == [("GET", item, None, (404,))]


@pytest.mark.parametrize(
    "served,bundle",
    [
        ((404, None), SAMPLE_CA),
        ((200, {"data": {}}), SAMPLE_CA),
        ((200, {"data": {"ca.crt": _b64(SAMPLE_CA)}}), SAMPLE_CA),
        # A new CA. The served certificate still has the signature of the old one.
        ((200, {"data": {"ca.crt": _b64(UPDATED_CA)}}), SAMPLE_CA + UPDATED_CA),
    ],
    ids=["no Secret", "no certificate", "one CA", "two CAs"],
)
def test_sync_trust_end_to_end(served, bundle):
    clock = FakeClock()
    client = FakeClient(
        [
            (
                200,
                {
                    "metadata": {"name": "factory-auth-internal-ca"},
                    "data": {"ca.crt": _b64(SAMPLE_CA)},
                },
            ),
            served,
            (200, {"metadata": {"name": "factory-auth-internal-ca"}}),
            (200, {"metadata": {"name": "factory-auth-internal-ca"}}),
            (404, None),
            (201, {"metadata": {"name": "factory-auth-internal"}}),
        ]
    )
    assert (
        SYNC.sync_trust(client, "edge", monotonic=clock.monotonic, sleep=clock.sleep)
        == bundle
    )
    _, configmap, _, trust_bundle = client.calls[2:]
    assert configmap[2]["data"] == {"ca.crt": bundle}
    assert trust_bundle[2]["spec"] == {"trustBundle": bundle}
    assert [(m, p) for m, p, _, _ in client.calls] == [
        ("GET", "/api/v1/namespaces/edge/secrets/factory-auth-internal-ca"),
        ("GET", "/api/v1/namespaces/edge/secrets/factory-auth-internal-tls"),
        ("GET", "/api/v1/namespaces/edge/configmaps/factory-auth-internal-ca"),
        ("PUT", "/api/v1/namespaces/edge/configmaps/factory-auth-internal-ca"),
        (
            "GET",
            "/apis/certificates.k8s.io/v1/clustertrustbundles/factory-auth-internal",
        ),
        ("POST", "/apis/certificates.k8s.io/v1/clustertrustbundles"),
    ]
