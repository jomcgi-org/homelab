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


def enabled_pods():
    docs = render_trips("--set", "workloadsEnabled=true,image.digest=sha256:fixture")
    job = docs["CronJob", "trips-export"]["spec"]["jobTemplate"]["spec"]
    return docs, {
        "ingest": docs["Deployment", "trips-ingest"]["spec"]["template"]["spec"],
        "export": job["template"]["spec"],
    }


def size(quantity):
    quantity = quantity.removesuffix("B")
    return int(quantity[:-2]) * {"Mi": 2**20, "Gi": 2**30}[quantity[-2:]]


def test_pods_can_pull_the_private_image():
    docs, pods = enabled_pods()
    item = docs["OnePasswordItem", "ghcr-imagepull-secret"]
    assert item["type"] == "kubernetes.io/dockerconfigjson"
    assert item["spec"]["itemPath"].split("/") == [
        "vaults",
        "k8s-homelab",
        "items",
        "ghcr-read-permissions",
    ]
    assert int(item["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"]) < 0
    for pod in pods.values():
        assert pod["containers"][0]["image"].startswith("ghcr.io/jomcgi/")
        assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]


def test_pods_hold_only_the_access_they_need():
    _, pods = enabled_pods()
    for pod in pods.values():
        assert pod["automountServiceAccountToken"] is False
        assert pod["securityContext"] == {
            "runAsNonRoot": True,
            "runAsUser": 65532,
            "fsGroup": 65532,
            "seccompProfile": {"type": "RuntimeDefault"},
        }
        assert len(pod["containers"]) == 1
        assert pod["containers"][0]["securityContext"] == {
            "allowPrivilegeEscalation": False,
            "readOnlyRootFilesystem": True,
            "capabilities": {"drop": ["ALL"]},
        }
    mounts = {
        (name, mount["mountPath"]): mount.get("readOnly", False)
        for name, pod in pods.items()
        for mount in pod["containers"][0]["volumeMounts"]
    }
    assert mounts == {
        ("ingest", "/originals"): False,
        ("ingest", "/tmp"): False,
        ("export", "/originals"): True,
        ("export", "/tmp"): False,
    }
    env = {e["name"]: e.get("value") for e in pods["export"]["containers"][0]["env"]}
    assert env["HOME"] == "/tmp"


def test_export_ends_before_the_next_one_starts():
    docs, _ = enabled_pods()
    export = docs["CronJob", "trips-export"]["spec"]
    assert export["schedule"] == "0 3 * * *"
    assert export["concurrencyPolicy"] == "Forbid"
    job = export["jobTemplate"]["spec"]
    assert 0 < job["activeDeadlineSeconds"] < 24 * 60 * 60
    assert job["backoffLimit"] == 3


def test_pods_have_memory_for_the_largest_photo():
    docs, pods = enabled_pods()
    limits = {
        name: size(pod["containers"][0]["resources"]["limits"]["memory"])
        for name, pod in pods.items()
    }
    # The ingest service decodes one raster of 100 megapixels at a time. A
    # progressive photo with four components needs 24 bytes for each pixel.
    assert limits["ingest"] > 100_000_000 * 24
    assert sum(limits.values()) < size(
        docs["ResourceQuota", "trips"]["spec"]["hard"]["limits.memory"]
    )
    # ImageMagick keeps 16 bytes for each pixel in memory up to its limit, then in
    # /tmp. A codec needs up to 1 GiB more. The exporter also has the derivatives of
    # 100 photos in /tmp.
    for name, derivatives in {"ingest": 0, "export": 4 * 2**30}.items():
        container = pods[name]["containers"][0]
        env = {e["name"]: e.get("value") for e in container["env"]}
        assert size(env["MAGICK_MEMORY_LIMIT"]) + 5 * 2**28 <= limits[name]
        assert container["resources"]["requests"].keys() == {"cpu", "memory"}
        (scratch,) = [v["emptyDir"] for v in pods[name]["volumes"] if "emptyDir" in v]
        assert size(scratch["sizeLimit"]) > 100_000_000 * 16 + derivatives


def test_ingest_gets_traffic_only_when_it_answers():
    _, pods = enabled_pods()
    container = pods["ingest"]["containers"][0]
    assert container["ports"] == [{"containerPort": 8080}]
    assert container["readinessProbe"] == {"httpGet": {"path": "/", "port": 8080}}
