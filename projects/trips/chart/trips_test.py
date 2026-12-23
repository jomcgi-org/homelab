"""Private uploads and public publication use separate capabilities."""

import os
from pathlib import Path
import subprocess

import yaml


def render_trips(*args):
    render = subprocess.check_output(
        [
            os.getenv("HELM_BIN", "helm"),
            "template",
            "trips",
            str(Path(__file__).resolve().parent),
            *args,
        ],
        text=True,
    )
    return {
        (d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(render) if d
    }


def test_staged_mirror_references_scoped_r2_credential():
    docs = render_trips()
    assert ("PersistentVolumeClaim", "trips-originals") in docs
    assert docs["CronJob", "trips-trips-public-mirror"]["spec"]["suspend"]
    item = docs["OnePasswordItem", "trips-trips-public-mirror-r2"]
    assert item["spec"]["itemPath"] == "vaults/k8s-homelab/items/trips-public-mirror"
    assert ("Deployment", "trips-ingest") not in docs
    assert ("CronJob", "trips-export") not in docs
    assert not any(kind == "HTTPRoute" for kind, _ in docs)


def test_exporter_can_read_back_its_bucket():
    claims = {
        d["data"]["secretName"]: d["data"]["access"]
        for (kind, name), d in render_trips().items()
        if kind == "ConfigMap" and name.startswith("garage-claim-")
    }
    assert claims == {
        "trips-trips-public-s3": "readwrite",
        "trips-trips-public-mirror-s3": "read",
    }


def test_enabled_workloads_keep_private_and_public_capabilities_separate():
    docs = render_trips("--set", "workloadsEnabled=true,image.digest=sha256:fixture")
    route = docs["HTTPRoute", "trips-ingest"]["spec"]
    assert route["hostnames"] == ["factory-trips.jomcgi.dev"]
    assert route["parentRefs"] == [{"name": "edge", "namespace": "edge"}]
    assert route["rules"][0]["matches"] == [
        {"method": "GET", "path": {"type": "Exact", "value": "/"}},
        {"method": "POST", "path": {"type": "Exact", "value": "/api/trips/ingest"}},
        {"method": "GET", "path": {"type": "Exact", "value": "/oauth2/callback"}},
    ]
    export = docs["CronJob", "trips-export"]["spec"]
    assert (export["schedule"], export["timeZone"], export["suspend"]) == (
        "0 3 * * *",
        "Etc/UTC",
        True,
    )
    assert docs["CronJob", "trips-trips-public-mirror"]["spec"]["suspend"]
    pod = export["jobTemplate"]["spec"]["template"]["spec"]
    assert pod["volumes"][0]["persistentVolumeClaim"]["readOnly"]
    assert pod["containers"][0]["envFrom"] == [
        {"secretRef": {"name": "trips-trips-public-s3"}}
    ]
    ingest = docs["Deployment", "trips-ingest"]["spec"]["template"]["spec"]
    assert "envFrom" not in ingest["containers"][0]


def test_namespace_policy():
    docs = render_trips("--namespace", "trips")
    for kind in ("ResourceQuota", "LimitRange"):
        assert docs[kind, "trips"]["metadata"]["namespace"] == "trips"
