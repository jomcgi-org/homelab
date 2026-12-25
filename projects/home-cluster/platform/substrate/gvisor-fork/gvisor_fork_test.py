"""Validate the gVisor sandbox-fork slice 1: the SandboxConfig pins the fork
build, and the staging Job and its script check what they fetch. The slice is
wired with one idle worker; the wired resources' own test
(../resources/resources_test.py) lists the objects it applies and checks the
wiring (the conformance Job runs once, ForkSeed is on with no fork template)."""

from __future__ import annotations

import copy
import functools
import hashlib
import http.server
import importlib.util
import io
import json
import os
import re
import socket
import subprocess
import sys
import tarfile
import threading
from pathlib import Path

import pytest
import yaml

_HERE = Path(__file__).resolve().parent
_ASSETS = json.loads((_HERE / "assets" / "assets.json").read_text())
_STAGE = _HERE / "assets" / "stage.py"
_GVISOR_DEFAULT_ANNOTATION = "sandboxconfig.ate.dev/is-class-default"
_SHA256 = "[0-9a-f]{64}"
_FORK_COMMIT = "0ecbc03b2"
_V1_TAR_SHA256 = "e4372aa444b22a8569d4fd94166da5cc282060e3ea8db9ec7a9833cbc104687c"
_V2_TAR_SHA256 = "291648a46185a1b4eb14150f571f70a9acd412f6b01e6e6b25b0f7d792f19218"
_V3_TAR_SHA256 = "d98a32946bd3cf3962b71232868f0a758c22508e03cacd2de6c14902dd98795c"
_V4_TAR_SHA256 = "9f1c0cd34a80b1048ce66af078d64359c27849782003212647ba9f286e86e9f4"


@functools.cache
def _kustomize_cached(path: Path) -> tuple[dict, ...]:
    out = subprocess.run(
        [os.environ["KUSTOMIZE_BIN"], "build", str(path)],
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    return tuple(d for d in yaml.safe_load_all(out) if d)


def _kustomize(path: Path) -> list[dict]:
    return copy.deepcopy(list(_kustomize_cached(path)))


def _docs() -> list[dict]:
    return _kustomize(_HERE)


def _one(docs: list[dict], kind: str, name: str, namespace: str | None = None) -> dict:
    (found,) = [
        d
        for d in docs
        if d["kind"] == kind
        and d["metadata"]["name"] == name
        and (namespace is None or d["metadata"].get("namespace") == namespace)
    ]
    return found


def _job(docs: list[dict]) -> dict:
    return _one(docs, "Job", "gvisor-fork-assets-init")


def _containers(job: dict) -> list[dict]:
    pod = job["spec"]["template"]["spec"]
    return pod["initContainers"] + pod["containers"]


def test_sandboxconfig_pins_the_fork_build_and_is_not_the_class_default() -> None:
    config = _one(_docs(), "SandboxConfig", "gvisor-fork")
    assert config["spec"]["sandboxClass"] == "gvisor"
    # gvisor-default keeps the annotation: existing pools still resolve it.
    assert _GVISOR_DEFAULT_ANNOTATION not in config["metadata"].get("annotations", {})
    assert config["spec"]["defaultVersion"] == "v5"
    v1, v2, v3, v4, version = config["spec"]["versions"]
    assert version["name"] == "v5"
    assert version["state"] == "Enabled"
    assert list(version["assets"]) == ["amd64"]
    # The admission policy wants exactly the "gvisor" release tarball asset.
    assert list(version["assets"]["amd64"]) == ["gvisor"]
    asset = version["assets"]["amd64"]["gvisor"]
    pinned = _ASSETS["assets"]["gvisor"]
    assert asset["sha256"] == pinned["sha256"]
    assert asset["url"] == (
        f"s3://{_ASSETS['bucket']}/{_ASSETS['prefix']}/{_ASSETS['arch']}/"
        f"{pinned['sha256']}{pinned['suffix']}"
    )
    # Keep previous versions enabled so running seeds stay intact across bumps.
    for other, name, sha in (
        (v1, "v1", _V1_TAR_SHA256),
        (v2, "v2", _V2_TAR_SHA256),
        (v3, "v3", _V3_TAR_SHA256),
        (v4, "v4", _V4_TAR_SHA256),
    ):
        assert other["name"] == name
        assert other["state"] == "Enabled"
        assert list(other["assets"]) == ["amd64"]
        assert list(other["assets"]["amd64"]) == ["gvisor"]
        other_asset = other["assets"]["amd64"]["gvisor"]
        assert other_asset["sha256"] == sha
        assert other_asset["url"] == asset["url"].replace(pinned["sha256"], sha)
    # atelet reads the archive format from the suffix, and refuses to serve
    # the snapshot prefix as an asset.
    assert asset["url"].endswith(".tar")
    assert "/atespaces/" not in asset["url"]


def test_assets_pin_the_fork_build_and_its_helpers() -> None:
    source = _ASSETS["source"]
    assert source["url"].startswith(
        "https://github.com/jomcgi-org/gvisor/releases/download/"
    )
    assert _FORK_COMMIT in source["url"]
    assert source["strip"] == "release/"
    members = _ASSETS["members"]
    # runsc and the fork's forkd helper sit beside the other helpers.
    assert {"runsc", "gvisor-bin/forkd", "gvisor-bin/gvisor_sentry"} <= set(members)
    for sha in [
        source["sha256"],
        *members.values(),
        _ASSETS["assets"]["gvisor"]["sha256"],
    ]:
        assert len(sha) == 64 and set(sha) <= set("0123456789abcdef")


def test_asset_job_is_a_wave_1_sync_hook_with_pinned_images() -> None:
    job = _job(_docs())
    annotations = job["metadata"]["annotations"]
    assert annotations["argocd.argoproj.io/hook"] == "Sync"
    assert annotations["argocd.argoproj.io/sync-wave"] == "1"
    assert annotations["argocd.argoproj.io/hook-delete-policy"] == "BeforeHookCreation"
    for container in _containers(job):
        assert "@sha256:" in container["image"], container["name"]
        assert not container["image"].endswith(":latest")


def test_asset_job_is_bounded_and_locked_down() -> None:
    pod = _job(_docs())["spec"]["template"]["spec"]
    assert pod["automountServiceAccountToken"] is False
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    for container in pod["initContainers"] + pod["containers"]:
        name = container["name"]
        limits = container["resources"]["limits"]
        assert "memory" in limits and "ephemeral-storage" in limits, name
        assert container["resources"]["requests"]["ephemeral-storage"], name
        context = container["securityContext"]
        assert context["allowPrivilegeEscalation"] is False, name
        assert context["capabilities"] == {"drop": ["ALL"]}, name
    (work,) = [v for v in pod["volumes"] if v["name"] == "work"]
    assert "sizeLimit" in work["emptyDir"]


def test_asset_job_mounts_its_generated_config_and_matches_the_pins() -> None:
    docs = _docs()
    job = _job(docs)
    (volume,) = [
        v for v in job["spec"]["template"]["spec"]["volumes"] if v["name"] == "config"
    ]
    config = _one(docs, "ConfigMap", volume["configMap"]["name"])
    assert set(config["data"]) == {"assets.json", "stage.py"}
    assert json.loads(config["data"]["assets.json"]) == _ASSETS
    assert config["data"]["stage.py"] == _STAGE.read_text()
    for container in _containers(job):
        env = {e["name"]: e["value"] for e in container.get("env", []) if "value" in e}
        if "BUCKET" in env:
            assert env["BUCKET"] == _ASSETS["bucket"]
            assert env["PREFIX"] == _ASSETS["prefix"]
            assert env["ARCH"] == _ASSETS["arch"]


def test_asset_job_reaches_only_garage_and_github_releases() -> None:
    docs = _docs()
    policy = _one(docs, "CiliumNetworkPolicy", "gvisor-fork-assets-init")["spec"]
    assert policy["endpointSelector"]["matchLabels"] == {
        "app": "gvisor-fork-assets-init"
    }
    assert "ingress" not in policy
    dns, garage, github = policy["egress"]
    assert dns == {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "kube-system",
                    "k8s:k8s-app": "kube-dns",
                }
            }
        ],
        "toPorts": [
            {
                "ports": [{"port": "53", "protocol": "ANY"}],
                "rules": {"dns": github["toFQDNs"]},
            }
        ],
    }
    assert garage["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "garage-snapshots",
                "app.kubernetes.io/name": "garage",
            }
        }
    ]
    assert garage["toPorts"] == [{"ports": [{"port": "3900", "protocol": "TCP"}]}]
    assert {f["matchName"] for f in github["toFQDNs"]} == {
        "github.com",
        "release-assets.githubusercontent.com",
        "objects.githubusercontent.com",
    }
    assert github["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]
    pod_labels = _job(docs)["spec"]["template"]["metadata"]["labels"]
    assert pod_labels == {"app": "gvisor-fork-assets-init"}


# stage.py against a synthetic build archive.

_FILES = {
    "runsc": b"runsc-bytes",
    "gvisor-bin/forkd": b"forkd-bytes",
    "gvisor-bin/gvisor_sentry": b"sentry-bytes",
}


def _release(path: Path, files: dict[str, bytes], extra=()) -> None:
    with tarfile.open(path, "w:gz") as out:
        root = tarfile.TarInfo("release")
        root.type = tarfile.DIRTYPE
        root.mode = 0o755
        out.addfile(root)
        sub = tarfile.TarInfo("release/gvisor-bin")
        sub.type = tarfile.DIRTYPE
        sub.mode = 0o755
        out.addfile(sub)
        for name, data in {**files, **dict(extra)}.items():
            info = tarfile.TarInfo(f"release/{name}")
            info.mode = 0o555
            info.size = len(data)
            info.mtime = 1234567
            info.uid = 1001
            out.addfile(info, io.BytesIO(data))


def _sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


# The fixtures run isolated interpreters from the same toolchain as pytest.
_PYTHON_RUNTIME_ENV = {
    key: os.environ[key] for key in ("LD_LIBRARY_PATH",) if key in os.environ
}


def _stage(tmp_path: Path, files=None, extra=(), pin_wrong=False, existing=()):
    files = files or _FILES
    archive = tmp_path / "build.tar.gz"
    _release(archive, files, extra)
    work = tmp_path / "work"
    work.mkdir(exist_ok=True)
    (work / "existing.txt").write_text("".join(f"{k}\n" for k in existing))
    cfg = {
        "prefix": "p",
        "arch": "amd64",
        "source": {
            "url": archive.as_uri(),
            "sha256": _sha(archive.read_bytes()),
            "strip": "release/",
        },
        "assets": {"gvisor": {"sha256": "0" * 64, "suffix": ".tar"}},
        "members": {n: _sha(d) for n, d in _FILES.items()},
    }
    config = tmp_path / "assets.json"

    def run() -> subprocess.CompletedProcess:
        config.write_text(json.dumps(cfg))
        return subprocess.run(
            [sys.executable, "-I", str(_STAGE)],
            env={
                **_PYTHON_RUNTIME_ENV,
                "ASSETS_CONFIG": str(config),
                "WORK_DIR": str(work),
            },
            capture_output=True,
            text=True,
        )

    # First run finds the repacked sha256; the pin is then set to it.
    first = run()
    assert first.returncode != 0 and "repacked tar: sha256" in first.stderr
    repacked = first.stderr.split("repacked tar: sha256 ")[1].split(",")[0]
    cfg["assets"]["gvisor"]["sha256"] = "1" * 64 if pin_wrong else repacked
    return run, work, repacked, cfg, config


def test_stage_script_repacks_the_build_deterministically(tmp_path: Path) -> None:
    run, work, repacked, _, _ = _stage(tmp_path)
    done = run()
    assert done.returncode == 0, done.stderr
    (out,) = (work / "assets").glob("*.tar")
    assert out.name == f"{repacked}.tar"
    assert _sha(out.read_bytes()) == repacked
    assert (work / "expected.txt").read_text() == f"p/amd64/{repacked}.tar\n"
    with tarfile.open(out) as tar:
        # No release/ prefix, runsc at the top, helpers under gvisor-bin/.
        names = [m.name for m in tar.getmembers()]
        assert names == sorted(names)
        assert names == [
            "gvisor-bin",
            "gvisor-bin/forkd",
            "gvisor-bin/gvisor_sentry",
            "runsc",
        ]
        for member in tar.getmembers():
            assert (member.uid, member.gid, member.mtime) == (0, 0, 0)
            assert member.uname == member.gname == ""
        assert tar.extractfile("gvisor-bin/forkd").read() == b"forkd-bytes"
    # A second run elsewhere gives the same bytes.
    again = run()
    assert again.returncode == 0, again.stderr
    assert _sha(out.read_bytes()) == repacked


def test_stage_script_skips_a_key_that_is_already_in_the_bucket(
    tmp_path: Path,
) -> None:
    run, work, repacked, _, _ = _stage(tmp_path)
    (work / "existing.txt").write_text(f"p/amd64/{repacked}.tar\n")
    done = run()
    assert done.returncode == 0, done.stderr
    assert "already in the bucket" in done.stdout
    assert list((work / "assets").iterdir()) == []


def test_stage_script_refuses_a_repacked_tar_that_is_not_the_pin(
    tmp_path: Path,
) -> None:
    run, work, _, _, _ = _stage(tmp_path, pin_wrong=True)
    done = run()
    assert done.returncode != 0
    assert "pinned " + "1" * 64 in done.stderr
    assert list((work / "assets").iterdir()) == []


def test_stage_script_refuses_a_changed_member(tmp_path: Path) -> None:
    run, work, _, _, _ = _stage(tmp_path)
    changed = {**_FILES, "gvisor-bin/forkd": b"other"}
    archive = tmp_path / "build.tar.gz"
    _release(archive, changed)
    cfg = json.loads((tmp_path / "assets.json").read_text())
    cfg["source"]["sha256"] = _sha(archive.read_bytes())
    (tmp_path / "assets.json").write_text(json.dumps(cfg))
    done = subprocess.run(
        [sys.executable, "-I", str(_STAGE)],
        env={
            **_PYTHON_RUNTIME_ENV,
            "ASSETS_CONFIG": str(tmp_path / "assets.json"),
            "WORK_DIR": str(work),
        },
        capture_output=True,
        text=True,
    )
    assert done.returncode != 0
    assert "gvisor-bin/forkd: sha256" in done.stderr


@pytest.mark.parametrize(
    "files, extra, message",
    [
        (None, {"gvisor-bin/extra": b"x"}, "member not in the pinned list"),
        (
            {"runsc": _FILES["runsc"], "gvisor-bin/forkd": _FILES["gvisor-bin/forkd"]},
            {},
            "pinned members missing",
        ),
    ],
)
def test_stage_script_refuses_an_extra_or_missing_member(
    tmp_path: Path, files, extra, message: str
) -> None:
    archive = tmp_path / "build.tar.gz"
    _release(archive, files or _FILES, extra)
    work = tmp_path / "work"
    work.mkdir()
    (work / "existing.txt").write_text("")
    config = tmp_path / "assets.json"
    config.write_text(
        json.dumps(
            {
                "prefix": "p",
                "arch": "amd64",
                "source": {
                    "url": archive.as_uri(),
                    "sha256": _sha(archive.read_bytes()),
                    "strip": "release/",
                },
                "assets": {"gvisor": {"sha256": "0" * 64, "suffix": ".tar"}},
                "members": {n: _sha(d) for n, d in _FILES.items()},
            }
        )
    )
    done = subprocess.run(
        [sys.executable, "-I", str(_STAGE)],
        env={
            **_PYTHON_RUNTIME_ENV,
            "ASSETS_CONFIG": str(config),
            "WORK_DIR": str(work),
        },
        capture_output=True,
        text=True,
    )
    assert done.returncode != 0
    assert message in done.stderr


def test_stage_script_refuses_a_build_archive_with_the_wrong_hash(
    tmp_path: Path,
) -> None:
    run, work, _, cfg, config = _stage(tmp_path)
    cfg["source"]["sha256"] = "2" * 64
    config.write_text(json.dumps(cfg))
    done = subprocess.run(
        [sys.executable, "-I", str(_STAGE)],
        env={
            **_PYTHON_RUNTIME_ENV,
            "ASSETS_CONFIG": str(config),
            "WORK_DIR": str(work),
        },
        capture_output=True,
        text=True,
    )
    assert done.returncode != 0
    assert "build archive: sha256" in done.stderr


# The kvm pool.

_NS = "substrate-gvisor-fork"
_FORK_IMAGES = "ghcr.io/jomcgi-org/homelab/substrate-fork/"


def _pool() -> dict:
    return _one(_docs(), "WorkerPool", "gvisor-fork")


def test_kvm_pool_has_one_worker_and_uses_the_fork_config() -> None:
    pool = _pool()
    assert pool["metadata"]["namespace"] == _NS
    # Step 6 of the enable steps: one worker. The pool has no autoscaler, so
    # the count is fixed.
    assert pool["spec"]["replicas"] == 1
    (klass,) = pool["spec"]["sandboxClasses"]
    assert klass == {
        "name": "gvisor",
        "platform": "kvm",
        "configRef": {"name": "gvisor-fork"},
    }
    # Dedicated: no other pool or SandboxConfig is named, and gvisor-default
    # is not this pool's config.
    assert klass["configRef"]["name"] != "gvisor-default"


def test_kvm_pool_template_sets_only_the_account_the_placement_and_the_resources() -> (
    None
):
    # No tolerations, hard node selector, volumes, host namespaces or security
    # context: the controller shapes the pod, and a new field is a review item.
    template = _pool()["spec"]["template"]
    assert set(template) == {
        "annotations",
        "serviceAccountName",
        "nodeAffinity",
        "resources",
    }
    # The restart handle: the controller copies template annotations into the
    # Deployment's pod template, so changing the value replaces the worker pod
    # (README, step 8, "The atespace pin"). The CRD refuses keys under ate.dev.
    assert set(template["annotations"]) == {"factory.jomcgi.dev/worker-restart"}
    assert all(
        v.strip() and not k.startswith("ate.dev/") and ".ate.dev/" not in k
        for k, v in template["annotations"].items()
    )
    # Agent nodes only, where the atelet runs (projects/home-cluster/README.md,
    # "Agent nodes").
    assert template["nodeAffinity"] == {
        "requiredDuringSchedulingIgnoredDuringExecution": {
            "nodeSelectorTerms": [
                {
                    "matchExpressions": [
                        {
                            "key": "factory.jomcgi.dev/agents",
                            "operator": "In",
                            "values": ["true"],
                        }
                    ]
                }
            ]
        }
    }


def test_kvm_pool_with_workers_has_a_real_worker_image_digest() -> None:
    # An all-zero digest names no image: a pool that starts workers must not
    # carry one.
    pool = _pool()
    if pool["spec"]["replicas"] > 0:
        digest = pool["spec"]["workerImage"].split("@sha256:")[1]
        assert set(digest) != {"0"}
        assert len(digest) == 64


def test_kvm_pool_runs_the_fork_worker_image_by_digest() -> None:
    image = _pool()["spec"]["workerImage"]
    assert image.startswith(_FORK_IMAGES + "ateworker-gvisor:")
    # Never one of the production names the cluster runs.
    assert "ghcr.io/agent-substrate/" not in image
    assert "@sha256:" in image


def test_kvm_pool_requests_640mi_and_limits_for_a_seed_and_8_children() -> None:
    resources = _pool()["spec"]["template"]["resources"]
    # A scheduling reservation of 640Mi and 100m CPU (egress-scan/ARCHITECTURE.md,
    # "Capacity"). Memory: the pod's measured peak is 592 MiB over 9 h. CPU:
    # the 7-day p95 with a floor; the scan engine that needed 4 cores of shares
    # is gone, and the pool used under 20m at peak to 2026-12-04 (HOME-1653).
    assert resources["requests"] == {"cpu": "100m", "memory": "640Mi"}
    # The seed (1000m, 512 MiB cap) and 8 children (1000m, 128 MiB + 16 MiB of
    # overhead each) are booked against the limits.
    assert resources["limits"] == {"cpu": "9", "memory": "2Gi"}
    cpu_m = int(resources["limits"]["cpu"]) * 1000
    mem_mi = int(resources["limits"]["memory"].removesuffix("Gi")) * 1024
    assert cpu_m >= 1000 + 8 * 1000
    assert mem_mi >= 512 + 8 * (128 + 16)
    assert int(resources["requests"]["cpu"].removesuffix("m")) <= cpu_m
    assert "ate.dev/kvm" not in resources["limits"]  # the controller adds it
    assert _pool()["spec"]["template"]["serviceAccountName"] == "fork-worker"


def test_kvm_pool_namespace_allows_only_the_router_and_the_gateway() -> None:
    docs = _docs()
    namespace = _one(docs, "Namespace", _NS)
    assert namespace["metadata"]["labels"] == {
        "factory.jomcgi.dev/substrate-workers": "true",
        # The cluster default is baseline; a gVisor worker cannot meet it.
        "pod-security.kubernetes.io/enforce": "privileged",
    }
    account = _one(docs, "ServiceAccount", "fork-worker", namespace=_NS)
    assert account["automountServiceAccountToken"] is False
    policy = _one(docs, "CiliumNetworkPolicy", "substrate-workers", namespace=_NS)[
        "spec"
    ]
    assert policy["endpointSelector"]["matchExpressions"] == [
        {"key": "ate.dev/worker-pool", "operator": "Exists"}
    ]
    (ingress,) = policy["ingress"]
    assert ingress["fromEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "ate-system",
                "app": "atenet-router",
            }
        }
    ]
    (egress,) = policy["egress"]
    assert egress["toEndpoints"] == [
        {
            "matchLabels": {
                "k8s:io.kubernetes.pod.namespace": "ate-system",
                "app": "atenet-egress",
            }
        }
    ]
    for rule in (ingress, egress):
        assert rule["toPorts"] == [{"ports": [{"port": "8443", "protocol": "TCP"}]}]


# The conformance Job and its script.

_CONFORMANCE = _HERE / "conformance" / "conformance.py"
_TEMPLATE = _HERE / "conformance" / "template.yaml"


def _conformance_job() -> dict:
    return _one(_docs(), "Job", "gvisor-fork-conformance-9")


def test_conformance_job_runs_once_as_ate_client() -> None:
    job = _conformance_job()
    # Step 8 of the enable steps: it runs. One pod, no retry.
    assert job["spec"]["suspend"] is False
    assert job["spec"]["backoffLimit"] == 0
    assert job["spec"]["activeDeadlineSeconds"] <= 3600
    pod = job["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "ate-client"
    assert pod["restartPolicy"] == "Never"
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    # The only credential is the audience-bound token for the ate API.
    (token,) = [v for v in pod["volumes"] if v["name"] == "ate-token"]
    (source,) = token["projected"]["sources"]
    assert source["serviceAccountToken"]["audience"] == "api.ate-system.svc"
    (container,) = pod["containers"]
    assert "@sha256:" in container["image"]
    assert not [e for e in container["env"] if "valueFrom" in e]
    context = container["securityContext"]
    assert context["allowPrivilegeEscalation"] is False
    assert context["readOnlyRootFilesystem"] is True
    assert context["capabilities"] == {"drop": ["ALL"]}
    assert {"memory", "ephemeral-storage"} <= set(container["resources"]["limits"])


def test_conformance_job_has_time_to_clean_up_on_sigterm() -> None:
    pod = _conformance_job()["spec"]["template"]["spec"]
    # Cleanup waits up to STATE_WAIT_SECONDS (120) for the seed to go.
    assert pod["terminationGracePeriodSeconds"] >= 240


def test_conformance_job_takes_the_cli_from_the_fork_image_by_digest() -> None:
    pod = _conformance_job()["spec"]["template"]["spec"]
    (cli,) = [v for v in pod["volumes"] if v["name"] == "cli"]
    reference = cli["image"]["reference"]
    assert reference.startswith(_FORK_IMAGES + "kubectl-ate:")
    assert "@sha256:" in reference
    (container,) = pod["containers"]
    (mount,) = [m for m in container["volumeMounts"] if m["name"] == "cli"]
    assert mount["readOnly"] is True
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]


def test_conformance_job_reaches_only_the_ate_api_and_the_kube_api() -> None:
    docs = _docs()
    policy = _one(docs, "CiliumNetworkPolicy", "gvisor-fork-conformance")["spec"]
    assert policy["endpointSelector"]["matchLabels"] == {
        "app": "gvisor-fork-conformance"
    }
    assert "ingress" not in policy
    kube, api = policy["egress"]
    assert kube["toEntities"] == ["kube-apiserver"]
    assert kube["toPorts"] == [{"ports": [{"port": "6443", "protocol": "TCP"}]}]
    assert api["toEndpoints"] == [{"matchLabels": {"app": "ate-api-server"}}]
    assert api["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]
    admit = _one(docs, "CiliumNetworkPolicy", "ate-api-server-gvisor-fork-conformance")
    (rule,) = admit["spec"]["ingress"]
    assert rule["fromEndpoints"] == [
        {"matchLabels": {"app": "gvisor-fork-conformance"}}
    ]
    labels = _conformance_job()["spec"]["template"]["metadata"]["labels"]
    assert labels == {"app": "gvisor-fork-conformance"}


def test_code_runner_pool_is_sized_for_both_seeds_and_seven_children() -> None:
    docs = _docs()
    ns = "substrate-code-runner"
    namespace = _one(docs, "Namespace", ns)
    assert namespace["metadata"]["labels"] == {
        "factory.jomcgi.dev/substrate-workers": "true",
        "pod-security.kubernetes.io/enforce": "privileged",
    }
    pool = _one(docs, "WorkerPool", "code-runner", ns)
    assert pool["metadata"]["labels"] == {"workload": "code-runner"}
    assert pool["spec"]["replicas"] == 2
    assert pool["spec"]["workerImage"] == _pool()["spec"]["workerImage"]
    assert pool["spec"]["sandboxClasses"] == [
        {"name": "gvisor", "platform": "kvm", "configRef": {"name": "gvisor-fork"}}
    ]
    resources = pool["spec"]["template"]["resources"]
    assert resources["requests"] == {"cpu": "100m", "memory": "640Mi"}
    assert resources["limits"] == {"cpu": "9", "memory": "6Gi"}
    provision = _HERE / "code-runner" / "provision"
    templates = [
        json.loads((provision / name).read_text())
        for name in ("template.json", "legacy-template.json")
    ]
    seeds = sum(
        t["forkConfig"]["seedResources"]["limits"]["memoryBytes"] for t in templates
    )
    child = max(t["resources"]["limits"]["memoryBytes"] for t in templates)
    pool_bytes = int(resources["limits"]["memory"].removesuffix("Gi")) * 1024**3
    assert seeds + 7 * (child + 16 * 1024**2) <= pool_bytes
    account = _one(docs, "ServiceAccount", "fork-worker", ns)
    assert account["automountServiceAccountToken"] is False


@pytest.mark.parametrize(
    ("name", "namespace", "replicas", "requests", "limits"),
    [
        (
            "coder-v2",
            "substrate-coder-v2",
            1,
            {"cpu": "200m", "memory": "1Gi"},
            {"cpu": "6", "memory": "10Gi"},
        ),
        (
            "reviewer-v2",
            "substrate-reviewer-v2",
            1,
            {"cpu": "100m", "memory": "640Mi"},
            {"cpu": "4", "memory": "6Gi"},
        ),
    ],
)
def test_pilot_v2_kvm_pools_use_fork_config_and_dedicated_namespaces(
    name: str, namespace: str, replicas: int, requests: dict, limits: dict
) -> None:
    docs = _docs()
    ns = _one(docs, "Namespace", namespace)
    assert ns["metadata"]["labels"] == {
        "factory.jomcgi.dev/substrate-workers": "true",
        "pod-security.kubernetes.io/enforce": "privileged",
    }
    pool = _one(docs, "WorkerPool", name, namespace)
    assert pool["metadata"]["labels"] == {"workload": name}
    assert pool["spec"]["replicas"] == replicas
    assert pool["spec"]["workerImage"] == _pool()["spec"]["workerImage"]
    assert pool["spec"]["sandboxClasses"] == [
        {"name": "gvisor", "platform": "kvm", "configRef": {"name": "gvisor-fork"}}
    ]
    template = pool["spec"]["template"]
    assert template["serviceAccountName"] == "fork-worker"
    assert template["resources"] == {"requests": requests, "limits": limits}
    account = _one(docs, "ServiceAccount", "fork-worker", namespace)
    assert account["automountServiceAccountToken"] is False
    policy = _one(docs, "CiliumNetworkPolicy", "substrate-workers", namespace)["spec"]
    assert policy["endpointSelector"]["matchExpressions"] == [
        {"key": "ate.dev/worker-pool", "operator": "Exists"}
    ]


def test_bazel_rbe_pool_uses_systrap_gvisor_default() -> None:
    docs = _docs()
    ns = _one(docs, "Namespace", "substrate-bazel-rbe")
    assert ns["metadata"]["labels"] == {
        "factory.jomcgi.dev/substrate-workers": "true",
        "pod-security.kubernetes.io/enforce": "privileged",
    }
    pool = _one(docs, "WorkerPool", "bazel-rbe", "substrate-bazel-rbe")
    assert pool["metadata"]["labels"] == {"workload": "bazel-rbe"}
    assert pool["spec"]["replicas"] == 4
    assert pool["spec"]["workerImage"].startswith(
        "ghcr.io/agent-substrate/substrate/ateworker-gvisor:v1.1.0@sha256:"
    )
    assert pool["spec"]["sandboxClasses"] == [
        {"name": "gvisor", "configRef": {"name": "gvisor-default"}}
    ]
    template = pool["spec"]["template"]
    assert template["serviceAccountName"] == "systrap-worker"
    assert template["nodeAffinity"] == {
        "requiredDuringSchedulingIgnoredDuringExecution": {
            "nodeSelectorTerms": [
                {
                    "matchExpressions": [
                        {
                            "key": "factory.jomcgi.dev/agents",
                            "operator": "In",
                            "values": ["true"],
                        },
                        {
                            "key": "factory.jomcgi.dev/bazel-rbe",
                            "operator": "In",
                            "values": ["true"],
                        },
                    ]
                }
            ]
        }
    }
    assert template["resources"] == {
        "requests": {"cpu": "1200m", "memory": "7Gi"},
        "limits": {"cpu": "6", "memory": "12Gi"},
    }
    account = _one(docs, "ServiceAccount", "systrap-worker", "substrate-bazel-rbe")
    assert account["automountServiceAccountToken"] is False
    policy = _one(
        docs, "CiliumNetworkPolicy", "substrate-workers", "substrate-bazel-rbe"
    )["spec"]
    assert policy["endpointSelector"]["matchExpressions"] == [
        {"key": "ate.dev/worker-pool", "operator": "Exists"}
    ]
    hpa = _one(docs, "HorizontalPodAutoscaler", "bazel-rbe", "substrate-bazel-rbe")
    assert hpa["apiVersion"] == "autoscaling/v2"
    spec = hpa["spec"]
    assert spec["scaleTargetRef"] == {
        "apiVersion": "ate.dev/v1",
        "kind": "WorkerPool",
        "name": "bazel-rbe",
    }
    assert spec["minReplicas"] == 4
    assert spec["maxReplicas"] == 7
    (metric,) = spec["metrics"]
    assert metric == {
        "type": "External",
        "external": {
            "metric": {
                "name": "factory_worker_pool_workers_wanted",
                "selector": {
                    "matchLabels": {
                        "pool_namespace": "substrate-bazel-rbe",
                        "pool": "bazel-rbe",
                    }
                },
            },
            "target": {"type": "AverageValue", "averageValue": "1"},
        },
    }


def test_pilot_v2_kvm_pools_fit_their_provisioned_seeds_and_active_child() -> None:
    docs = _docs()
    provision = _HERE / "factory-v2-provision"
    coder_pool = _one(docs, "WorkerPool", "coder-v2", "substrate-coder-v2")
    coder_templates = [
        json.loads((provision / name).read_text())
        for name in ("coder-v2.json", "coder-v2-claude.json")
    ]
    coder_limits = coder_pool["spec"]["template"]["resources"]["limits"]
    coder_seeds_mem = sum(
        t["forkConfig"]["seedResources"]["limits"]["memoryBytes"]
        for t in coder_templates
    )
    coder_child_mem = max(
        t["resources"]["limits"]["memoryBytes"] for t in coder_templates
    )
    assert (
        coder_seeds_mem + coder_child_mem + 16 * 1024**2
        <= int(coder_limits["memory"].removesuffix("Gi")) * 1024**3
    )
    coder_seeds_cpu = sum(
        t["forkConfig"]["seedResources"]["limits"]["cpuMillicores"]
        for t in coder_templates
    )
    coder_child_cpu = max(
        t["resources"]["limits"]["cpuMillicores"] for t in coder_templates
    )
    assert coder_seeds_cpu + coder_child_cpu <= int(coder_limits["cpu"]) * 1000

    reviewer_pool = _one(docs, "WorkerPool", "reviewer-v2", "substrate-reviewer-v2")
    reviewer_templates = [
        json.loads((provision / name).read_text())
        for name in ("reviewer-v2.json", "reviewer-v2-claude.json")
    ]
    rev_limits = reviewer_pool["spec"]["template"]["resources"]["limits"]
    rev_seeds_mem = sum(
        t["forkConfig"]["seedResources"]["limits"]["memoryBytes"]
        for t in reviewer_templates
    )
    rev_child_mem = max(
        t["resources"]["limits"]["memoryBytes"] for t in reviewer_templates
    )
    assert (
        rev_seeds_mem + rev_child_mem + 16 * 1024**2
        <= int(rev_limits["memory"].removesuffix("Gi")) * 1024**3
    )
    rev_seeds_cpu = sum(
        t["forkConfig"]["seedResources"]["limits"]["cpuMillicores"]
        for t in reviewer_templates
    )
    rev_child_cpu = max(
        t["resources"]["limits"]["cpuMillicores"] for t in reviewer_templates
    )
    assert rev_seeds_cpu + rev_child_cpu <= int(rev_limits["cpu"]) * 1000


def test_pilot_systrap_pool_scales_to_zero_on_workers_wanted() -> None:
    docs = _docs()
    ns = "substrate-pilot-systrap"
    namespace = _one(docs, "Namespace", ns)
    assert namespace["metadata"]["labels"] == {
        "factory.jomcgi.dev/substrate-workers": "true",
        "pod-security.kubernetes.io/enforce": "privileged",
    }
    pool = _one(docs, "WorkerPool", "pilot-systrap", ns)
    assert pool["metadata"]["labels"] == {"workload": "pilot-systrap"}
    # Starts at 1 so HPAScaleToZero scales it down to 0 (ScaledToZero=True)
    # instead of treating a target born at 0 as manually paused.
    assert pool["spec"]["replicas"] == 1
    assert pool["spec"]["workerImage"].startswith(
        "ghcr.io/agent-substrate/substrate/ateworker-gvisor:v1.1.0@sha256:"
    )
    assert pool["spec"]["sandboxClasses"] == [
        {"name": "gvisor", "configRef": {"name": "gvisor-default"}}
    ]
    assert pool["spec"]["template"]["serviceAccountName"] == "systrap-worker"
    account = _one(docs, "ServiceAccount", "systrap-worker", ns)
    assert account["automountServiceAccountToken"] is False
    hpa = _one(docs, "HorizontalPodAutoscaler", "pilot-systrap", ns)
    assert hpa["apiVersion"] == "autoscaling/v2"
    spec = hpa["spec"]
    assert spec["scaleTargetRef"] == {
        "apiVersion": "ate.dev/v1",
        "kind": "WorkerPool",
        "name": "pilot-systrap",
    }
    assert spec["minReplicas"] == 0
    assert spec["maxReplicas"] == 1
    (metric,) = spec["metrics"]
    assert metric == {
        "type": "External",
        "external": {
            "metric": {
                "name": "factory_worker_pool_workers_wanted",
                "selector": {
                    "matchLabels": {
                        "pool_namespace": ns,
                        "pool": "pilot-systrap",
                    }
                },
            },
            "target": {"type": "AverageValue", "averageValue": "1"},
        },
    }


@pytest.mark.parametrize(
    ("pool_name", "max_replicas"),
    [
        ("planner-v2", 2),
        ("intsec-v2", 2),
        ("fable-v2", 1),
        ("arbiter-v2", 1),
        ("memory-audit-v2", 1),
        ("storyboard-agent-v2", 1),
    ],
)
def test_v2_scheduled_systrap_pools_scale_to_zero_on_workers_wanted(
    pool_name: str, max_replicas: int
) -> None:
    docs = _docs()
    ns = f"substrate-{pool_name}"
    namespace = _one(docs, "Namespace", ns)
    assert namespace["metadata"]["labels"] == {
        "factory.jomcgi.dev/substrate-workers": "true",
        "pod-security.kubernetes.io/enforce": "privileged",
    }
    pool = _one(docs, "WorkerPool", pool_name, ns)
    assert pool["metadata"]["labels"] == {"workload": pool_name}
    assert pool["spec"]["replicas"] == 1
    assert pool["spec"]["workerImage"].startswith(
        "ghcr.io/agent-substrate/substrate/ateworker-gvisor:v1.1.0@sha256:"
    )
    assert pool["spec"]["sandboxClasses"] == [
        {"name": "gvisor", "configRef": {"name": "gvisor-default"}}
    ]
    assert pool["spec"]["template"]["serviceAccountName"] == "systrap-worker"
    account = _one(docs, "ServiceAccount", "systrap-worker", ns)
    assert account["automountServiceAccountToken"] is False
    hpa = _one(docs, "HorizontalPodAutoscaler", pool_name, ns)
    spec = hpa["spec"]
    assert spec["scaleTargetRef"] == {
        "apiVersion": "ate.dev/v1",
        "kind": "WorkerPool",
        "name": pool_name,
    }
    assert spec["minReplicas"] == 0
    assert spec["maxReplicas"] == max_replicas
    assert spec["behavior"]["scaleDown"]["stabilizationWindowSeconds"] == 600
    (metric,) = spec["metrics"]
    assert metric == {
        "type": "External",
        "external": {
            "metric": {
                "name": "factory_worker_pool_workers_wanted",
                "selector": {
                    "matchLabels": {
                        "pool_namespace": ns,
                        "pool": pool_name,
                    }
                },
            },
            "target": {"type": "AverageValue", "averageValue": "1"},
        },
    }


def test_conformance_job_grants_nothing_new() -> None:
    kinds = {d["kind"] for d in _docs()}
    assert not kinds & {"Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding"}


def test_conformance_job_mounts_its_generated_config() -> None:
    docs = _docs()
    pod = _conformance_job()["spec"]["template"]["spec"]
    (volume,) = [v for v in pod["volumes"] if v["name"] == "config"]
    config = _one(docs, "ConfigMap", volume["configMap"]["name"])
    assert config["data"] == {
        "conformance.py": _CONFORMANCE.read_text(),
        "template.yaml": _TEMPLATE.read_text(),
    }


def test_conformance_template_is_a_fork_template_with_no_egress_and_no_env() -> None:
    template = yaml.safe_load(_TEMPLATE.read_text())
    fork = template["forkConfig"]
    assert fork["mode"] == "FORK_MODE_SEED_AND_FORK"
    assert fork["singleUse"] is True
    assert fork["egress"] == "FORK_EGRESS_NONE"
    assert 1 <= fork["maxLifetimeSeconds"] <= 3600
    (container,) = template["containers"]
    assert "env" not in container
    assert "@sha256:" in container["image"]
    assert container["wakeupProbe"]["httpGet"]["path"] == "/healthz"
    assert template["workerSelector"] == {"matchLabels": {"workload": "gvisor-fork"}}
    # The pool the template selects is the one kvm-pool.yaml defines.
    assert _pool()["metadata"]["labels"] == {"workload": "gvisor-fork"}
    # A forked actor's private limit fits the seed's.
    private = template["resources"]["limits"]["memoryBytes"]
    assert private < fork["seedResources"]["limits"]["memoryBytes"]


# The rules a template with fork_config must satisfy, read from the fork source
# (jomcgi-org/substrate 1e7a877d0ca3): api/ateapi/v1/ateapi.proto (the
# k8s:required, minimum, maximum and format tags of ActorTemplate, Container,
# WakeupProbe, HttpGetAction, ResourceRequirements, SnapshotConfig,
# GoldenSnapshotConfig and ForkConfig), cmd/ateapi/internal/apivalidation/
# fork.go (validateForkTemplate, ValidateCustom_ForkConfig_SeedResources),
# actor_template.go (the cross-field rules, ValidateCustom_ActorTemplate_Resources)
# and internal/resources/validate.go (ValidatePinnedImage, ValidateHTTPGetPath).
# The error strings are the API's field paths, so a test can say which rule a
# template breaks. A real run found the golden snapshot rule one run too late:
# this checks them all offline. The server also applies defaults first
# (defaults.go: golden mode ENABLED, preferred fidelity MEMORY, probe path "/"
# and timeout 30), so only the golden mode needs to be set here.
_FORK_KEYS = {
    "": {
        "metadata",
        "workerSelector",
        "containers",
        "volumes",
        "snapshotConfig",
        "resources",
        "goldenEgressPolicy",
        "forkConfig",
        "status",
    },
    "metadata": {"atespace", "name"},
    "container": {
        "name",
        "image",
        "command",
        "args",
        "env",
        "wakeupProbe",
        "volumeMounts",
        "securityContext",
        "resources",
    },
    "snapshotConfig": {"storageLocation", "preferredFidelity", "goldenSnapshotConfig"},
    "forkConfig": {
        "mode",
        "seedResources",
        "singleUse",
        "maxLifetimeSeconds",
        "pidsLimit",
        "logBytesLimit",
        "egress",
    },
}
_DNS_LABEL = re.compile(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")
_LABEL_VALUE = re.compile(r"^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$")
_HTTP_PATH = re.compile(r"^/[A-Za-z0-9\-._~!$&'()*+,;=:@%/]*$")
_SECRET_MARKERS = ("TOKEN", "KEY", "SECRET", "PASSWORD")


def _fork_template_errors(tmpl: dict) -> list[str]:
    errs: list[str] = []

    def need(ok: bool, path: str) -> None:
        if not ok:
            errs.append(path)

    def limits_ok(res: object, path: str) -> None:
        limits = (res or {}).get("limits") or {}
        need(
            0 < int(limits.get("cpuMillicores") or 0) <= 999999,
            path + ".limits.cpu_millicores",
        )
        need(int(limits.get("memoryBytes") or 0) > 0, path + ".limits.memory_bytes")

    for key in tmpl:
        need(key in _FORK_KEYS[""], "unknown field " + key)
    meta = tmpl.get("metadata") or {}
    for key in meta:
        need(key in _FORK_KEYS["metadata"], "unknown field metadata." + key)
    need(bool(meta.get("atespace")), "metadata.atespace")
    need(bool(_DNS_LABEL.match(str(meta.get("name", "")))), "metadata.name")
    labels = (tmpl.get("workerSelector") or {}).get("matchLabels") or {}
    need(not labels or len(labels) <= 10, "worker_selector.match_labels")
    for k, v in labels.items():
        need(
            bool(_LABEL_VALUE.match(k)) and bool(_LABEL_VALUE.match(v)),
            "worker_selector.match_labels",
        )
    containers = tmpl.get("containers") or []
    need(1 <= len(containers) <= 10, "containers")
    limits_ok(tmpl.get("resources"), "resources")
    need(not tmpl.get("volumes"), "volumes")
    need(not tmpl.get("goldenEgressPolicy"), "golden_egress_policy")
    snap = tmpl.get("snapshotConfig") or {}
    for key in snap:
        need(key in _FORK_KEYS["snapshotConfig"], "unknown field snapshotConfig." + key)
    need(not snap.get("storageLocation"), "snapshot_config.storage_location")
    golden = (snap.get("goldenSnapshotConfig") or {}).get("mode")
    need(
        golden == "GOLDEN_SNAPSHOT_MODE_DISABLED",
        "snapshot_config.golden_snapshot_config.mode",
    )

    fork = tmpl.get("forkConfig")
    need(fork is not None, "fork_config")
    fork = fork or {}
    for key in fork:
        need(key in _FORK_KEYS["forkConfig"], "unknown field forkConfig." + key)
    need(fork.get("mode") == "FORK_MODE_SEED_AND_FORK", "fork_config.mode")
    limits_ok(fork.get("seedResources"), "fork_config.seed_resources")
    need(fork.get("singleUse") is True, "fork_config.single_use")
    need(
        1 <= int(fork.get("maxLifetimeSeconds") or 0) <= 3600,
        "fork_config.max_lifetime_seconds",
    )
    need(32 <= int(fork.get("pidsLimit") or 0) <= 4096, "fork_config.pids_limit")
    need(
        1024 <= int(fork.get("logBytesLimit") or 0) <= 1 << 30,
        "fork_config.log_bytes_limit",
    )
    need(
        fork.get("egress", "FORK_EGRESS_UNSPECIFIED")
        in ("FORK_EGRESS_UNSPECIFIED", "FORK_EGRESS_NONE", "FORK_EGRESS_GATEWAY"),
        "fork_config.egress",
    )

    need(len(containers) == 1, "containers")
    for i, ctr in enumerate(containers):
        at = f"containers[{i}]"
        for key in ctr:
            need(key in _FORK_KEYS["container"], f"unknown field {at}.{key}")
        need(bool(_DNS_LABEL.match(str(ctr.get("name", "")))), at + ".name")
        image = str(ctr.get("image", ""))
        need(
            0 < len(image) <= 512 and bool(re.search(r"@sha256:[0-9a-f]{64}$", image)),
            at + ".image",
        )
        for field in ("command", "args"):
            items = ctr.get(field) or []
            need(
                len(items) <= 64 and all(len(s) <= 4096 for s in items), f"{at}.{field}"
            )
        env = ctr.get("env") or []
        need(len(env) <= 32, at + ".env")
        for j, var in enumerate(env):
            name = str(var.get("name", ""))
            need(
                0 < len(name) <= 256
                and "=" not in name
                and name.isprintable()
                and name.isascii(),
                f"{at}.env[{j}].name",
            )
            need(
                any(m in name.upper() for m in _SECRET_MARKERS) is False,
                f"{at}.env[{j}].name",
            )
        probe = ctr.get("wakeupProbe")
        need(probe is not None, at + ".wakeup_probe")
        http = (probe or {}).get("httpGet") or {}
        need(
            bool(_HTTP_PATH.match(str(http.get("path", "/"))))
            and len(str(http.get("path", "/"))) <= 1024,
            at + ".wakeup_probe.http_get.path",
        )
        need(
            1 <= int(http.get("port") or 0) <= 65535, at + ".wakeup_probe.http_get.port"
        )
        need(
            1 <= int((probe or {}).get("timeoutSeconds", 30)) <= 3600,
            at + ".wakeup_probe.timeout_seconds",
        )
        caps = ((ctr.get("securityContext") or {}).get("capabilities") or {}).get(
            "add"
        ) or []
        need(not caps, at + ".security_context.capabilities.add")
        need(not ctr.get("volumeMounts"), at + ".volume_mounts")
    return errs


def _conformance_module():
    import importlib.util

    spec = importlib.util.spec_from_file_location(
        "conformance_under_test", _CONFORMANCE
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.mark.parametrize("path", [_TEMPLATE, _HERE / "latency" / "template.yaml"])
def test_fork_templates_satisfy_every_api_fork_rule(path: Path) -> None:
    assert _fork_template_errors(yaml.safe_load(path.read_text())) == []


def test_a_template_without_the_golden_snapshot_setting_is_refused() -> None:
    # What the first real run hit: the API requires the setting, so the
    # conformance template must carry it.
    template = yaml.safe_load(_TEMPLATE.read_text())
    assert template["snapshotConfig"] == {
        "goldenSnapshotConfig": {"mode": "GOLDEN_SNAPSHOT_MODE_DISABLED"}
    }
    del template["snapshotConfig"]
    assert _fork_template_errors(template) == [
        "snapshot_config.golden_snapshot_config.mode"
    ]


def test_each_conformance_variant_breaks_exactly_its_own_rule() -> None:
    module = _conformance_module()
    expected = {
        "secret_env": "containers[0].env[0].name",
        "single_use_false": "fork_config.single_use",
    }
    variants = module.variants(_TEMPLATE.read_text())
    assert set(variants) == set(expected)
    for name, body in variants.items():
        got = _fork_template_errors(yaml.safe_load(body))
        assert got == [expected[name]], name
        # The reason the Job requires in the API's refusal names that rule.
        assert re.search(module.VARIANT_REASON[name], expected[name]), name


# conformance.py against a fake kubectl-ate that answers in the API's JSON shapes:
# Actor {metadata, actorTemplate, status: {state, fork: {role}}} and
# WorkerSeed {seedActor: {atespace, name}, seedActorUid, templateUid, workerEpoch}.

_FAKE = """\
import json, os, re, sys
S = os.environ["FAKE_STATE"]
st = json.load(open(S)) if os.path.exists(S) else {
    "atespaces": [], "templates": {}, "actors": {}, "listed": {}, "calls": [],
    "next": 0}
a = sys.argv[1:]
preview = False
while a and a[0] in ("--endpoint", "--token-file", "--preview"):
    if a[0] == "--preview":
        preview, a = True, a[1:]
    else:
        a = a[2:]
st["calls"].append(("preview " if preview else "") + " ".join(a))
def save(): json.dump(st, open(S, "w"))
def flag(name):
    return a[a.index(name) + 1] if name in a else None
def fail(msg):
    save(); print(msg, file=sys.stderr); sys.exit(1)
def out(obj):
    save(); print(json.dumps(obj)); sys.exit(0)
env = os.environ.get
def seed_rows():
    if env("FAKE_FOREIGN_SEED"):
        return [{"seedActor": {"atespace": "elsewhere", "name": "seed-x"},
                 "seedActorUid": "u-seed", "templateUid": "u-other", "workerEpoch": 1}]
    return [{"seedActor": {"atespace": t["ns"], "name": "seed-" + t["name"]},
             "seedActorUid": "u-seed-" + t["name"], "templateUid": t["uid"],
             "workerEpoch": 1} for t in st["templates"].values()]
def template_json(t):
    return {"metadata": {"atespace": t["ns"], "name": t["name"], "uid": t["uid"]},
            "containers": [{"name": "engine"}]}
verb = a[:2]
if verb == ["get", "workers"]:
    state = env("FAKE_WORKER_STATE", "WORKER_STATE_ACTIVE")
    out({"workers": [
        {"workerPool": "other", "status": {"state": "WORKER_STATE_ACTIVE"}},
        {"workerPool": os.environ.get("FAKE_POOL", "gvisor-fork"), "status": {"state": state, "seeds": seed_rows()}}]})
if verb == ["create", "atespace"]:
    st["atespaces"].append(a[2]); out({})
if verb == ["create", "actor-template"]:
    text = open(a[3]).read()
    bad = ("API_TOKEN" in text or "singleUse: false" in text
           or ("FORK_EGRESS_GATEWAY" in text and not env("FAKE_GATEWAY_SUPPORTED")))
    # apivalidation/fork.go: a template with fork_config must disable golden
    # snapshots. The real API refused the first conformance run for this.
    golden = ("GOLDEN_SNAPSHOT_MODE_DISABLED" in text
              and re.search(r"(?m)^    mode: GOLDEN_SNAPSHOT_MODE_DISABLED$", text))
    golden_error = ("rpc error: code = InvalidArgument desc = actor_template."
                    "snapshot_config.golden_snapshot_config.mode: Required value: "
                    "a template with fork_config must disable golden snapshots")
    if not golden:
        fail("failed to create actor template: " + golden_error)
    if bad and env("FAKE_INFRA_REFUSAL"):
        fail("rpc error: code = Unavailable desc = connection refused")
    if bad and env("FAKE_WRONG_REASON"):
        fail("failed to create actor template: " + golden_error)
    if bad and not env("FAKE_ACCEPT_BAD"):
        if "API_TOKEN" in text:
            why = ("actor_template.containers[0].env[0].name: Forbidden: the template "
                   "environment is visible to every forked actor and must hold no secret")
        elif "singleUse: false" in text:
            why = "actor_template.fork_config.single_use: Required value"
        else:
            why = ('actor_template.fork_config.egress: Unsupported value: '
                   '"FORK_EGRESS_GATEWAY": supported values: "FORK_EGRESS_UNSPECIFIED"')
        fail("failed to create actor template: rpc error: code = InvalidArgument desc = " + why)
    ns = re.search(r"(?m)^  atespace: (.*)$", text).group(1)
    name = re.search(r"(?m)^  name: (.*)$", text).group(1)
    st["next"] += 1
    st["templates"][ns + "/" + name] = {"ns": ns, "name": name, "uid": "u-t%d" % st["next"]}
    out({})
if verb == ["get", "actor-template"]:
    ns = flag("-a")
    rows = [template_json(t) for t in st["templates"].values() if t["ns"] == ns]
    if len(a) > 2 and not a[2].startswith("-"):
        rows = [r for r in rows if r["metadata"]["name"] == a[2]]
        if not rows:
            fail("rpc error: code = NotFound")
        out(rows[0])
    out({"actorTemplates": rows})
if verb == ["create", "actor"]:
    ns, template = flag("-a"), flag("--template")
    if not preview:
        fail("rpc error: code = FailedPrecondition desc = ActorTemplate uses fork_config, "
             "which needs the ForkSeed preview gate to be enabled on the server and "
             "the client to opt in to preview features")
    if "/" in template and template.split("/")[0] != ns and env("FAKE_OTHER_REASON"):
        fail("rpc error: code = FailedPrecondition desc = some other refusal")
    if "/" in template and template.split("/")[0] != ns and not env("FAKE_ALLOW_CROSS"):
        fail("rpc error: code = PermissionDenied desc = ActorTemplate " + template +
             " uses fork_config, so only Actors in atespace '" + template.split("/")[0] +
             "' may use it")
    st["actors"][ns + "/" + a[2]] = {"name": a[2], "ns": ns, "state": "ACTOR_STATE_SUSPENDED"}
    out({})
if verb == ["resume", "actor"]:
    actor = st["actors"][flag("-a") + "/" + a[2]]
    # workflow_resume.go: a RUNNING actor is the router's hot path and stays a
    # no-op that returns the actor. Only a CRASHED or exited one is refused.
    if actor["state"] == "ACTOR_STATE_RUNNING":
        if env("FAKE_RESUME_CRASHES"):
            actor["state"] = "ACTOR_STATE_CRASHED"
        out({})
    if actor["state"] != "ACTOR_STATE_SUSPENDED":
        fail("rpc error: code = FailedPrecondition desc = a forked actor starts only once")
    actor["state"] = "ACTOR_STATE_RUNNING"; out({})
if verb == ["suspend", "actor"]:
    if not env("FAKE_ALLOW_SUSPEND"):
        fail("rpc error: code = FailedPrecondition desc = a forked actor cannot suspend")
    out({})
if verb == ["get", "actors"]:
    ns = flag("-a")
    if ns not in st["atespaces"]:
        fail("rpc error: code = NotFound desc = atespace")
    rows = []
    for key, actor in list(st["actors"].items()):
        if actor["ns"] != ns:
            continue
        st["listed"][key] = st["listed"].get(key, 0) + 1
        if st["listed"][key] > 4 and not env("FAKE_NO_EXPIRE"):
            del st["actors"][key]  # the lifetime passed
            continue
        rows.append({"metadata": {"atespace": ns, "name": actor["name"]},
                     "actorTemplate": {"atespace": ns, "name": "engine"},
                     "status": {"state": actor["state"],
                                "fork": {"role": "FORK_ROLE_FORK"}}})
    for t in st["templates"].values():
        if t["ns"] == ns:
            rows.append({"metadata": {"atespace": ns, "name": "seed-" + t["name"]},
                         "status": {"state": "ACTOR_STATE_RUNNING",
                                    "fork": {"role": "FORK_ROLE_SEED"}}})
    out({"actors": rows})
if verb == ["delete", "actor"]:
    st["actors"].pop(flag("-a") + "/" + a[2], None); out({})
if verb == ["delete", "actor-template"]:
    st["templates"].pop(flag("-a") + "/" + a[2], None); out({})
if verb == ["delete", "atespace"]:
    ns = a[2]
    left = [k for k in list(st["actors"]) + list(st["templates"]) if k.startswith(ns + "/")]
    if left:
        fail("rpc error: code = FailedPrecondition desc = atespace is not empty: " + left[0])
    st["atespaces"].remove(ns); out({})
fail("fake: unknown " + " ".join(a))
"""


def _conformance(tmp_path: Path, template=None, **env):
    fake = tmp_path / "kubectl-ate"
    fake.write_text(f"#!{sys.executable}\n" + _FAKE)
    fake.chmod(0o755)
    text = _TEMPLATE.read_text() if template is None else template
    path = tmp_path / "template.yaml"
    path.write_text(text)
    work = tmp_path / "work"
    work.mkdir(exist_ok=True)
    state = tmp_path / "state.json"
    run = subprocess.run(
        [sys.executable, "-I", str(_CONFORMANCE)],
        env={
            **_PYTHON_RUNTIME_ENV,
            "ATE_BIN": str(fake),
            "FAKE_STATE": str(state),
            "TEMPLATE_FILE": str(path),
            "WORK_DIR": str(work),
            "POLL_SECONDS": "0.01",
            "WORKER_WAIT_SECONDS": "0.5",
            "SEED_WAIT_SECONDS": "0.5",
            "STATE_WAIT_SECONDS": "1",
            "LIFETIME_WAIT_SECONDS": "2",
            "FORKS": "3",
            **env,
        },
        capture_output=True,
        text=True,
    )
    final = json.loads(state.read_text()) if state.exists() else None
    return run, final


def _engine_template() -> str:
    return _TEMPLATE.read_text()


def _placeholder_template() -> str:
    # The all-zero digest that stood in before the engine image existed.
    return re.sub(r"@sha256:[0-9a-f]{64}", "@sha256:" + "0" * 64, _TEMPLATE.read_text())


def _nothing_left(state: dict) -> bool:
    return not (state["atespaces"] or state["templates"] or state["actors"])


def test_conformance_passes_all_eight_checks(tmp_path: Path) -> None:
    run, state = _conformance(tmp_path, _engine_template())
    assert run.returncode == 0, run.stdout + run.stderr
    for check in ("C1", "C3", "C4", "C5", "C7", "C8"):
        assert f"check={check} result=pass" in run.stdout, check
    assert run.stdout.count("check=C2 result=pass") == 2
    assert run.stdout.count("check=C6 result=pass") == 2
    # The log carries the API's reason for each refusal.
    assert "InvalidArgument" in run.stdout and "PermissionDenied" in run.stdout
    assert "event=summary result=ok" in run.stdout
    assert (
        "preview create actor fork-3 -a fork-conformance --template engine"
        in state["calls"]
    )
    # Every call carries --preview: the API refuses fork actors without it.
    assert all(c.startswith("preview ") for c in state["calls"])
    # Both atespaces went, so no actor or template was left to refuse it.
    assert _nothing_left(state)


def test_code_runner_fork_conformance(tmp_path: Path) -> None:
    source = (_HERE / "code-runner/template.yaml.in").read_text()
    template = source.replace("IMAGE_REF", "example.invalid/runner@sha256:" + "a" * 64)
    assert _fork_template_errors(yaml.safe_load(template)) == []
    assert yaml.safe_load(template)["workerSelector"]["matchLabels"] == {
        "workload": "code-runner-conformance"
    }
    run, state = _conformance(
        tmp_path,
        template,
        POOL="code-runner-conformance",
        FAKE_POOL="code-runner-conformance",
        FORKS="4",
        TEMPLATE="code-runner",
        ATESPACE="code-runner-conformance",
        OTHER_ATESPACE="code-runner-conformance-other",
        FAKE_GATEWAY_SUPPORTED="1",
    )
    assert run.returncode == 0, run.stdout + run.stderr
    assert "event=summary result=ok" in run.stdout
    assert _nothing_left(state)


def test_conformance_matches_the_seed_by_atespace_and_template_uid(
    tmp_path: Path,
) -> None:
    # The worker lists a seed, but of another atespace and template.
    run, state = _conformance(tmp_path, _engine_template(), FAKE_FOREIGN_SEED="1")
    assert run.returncode == 1
    assert "a ready seed: not ready" in run.stdout
    assert _nothing_left(state)


def test_conformance_refuses_a_placeholder_engine_image_before_any_api_call(
    tmp_path: Path,
) -> None:
    run, state = _conformance(tmp_path, _placeholder_template())
    assert run.returncode == 1
    assert "no real sha256 digest" in run.stdout
    assert state is None  # the fake CLI never ran


@pytest.mark.parametrize(
    "image",
    ["python:3.14", "x@sha256:abc", "x@sha256:" + "G" * 64],
)
def test_conformance_refuses_an_unpinned_engine_image(
    tmp_path: Path, image: str
) -> None:
    text = re.sub(r"(?m)^(    image: ).*$", rf"\g<1>{image}", _TEMPLATE.read_text())
    run, state = _conformance(tmp_path, text)
    assert run.returncode == 1
    assert state is None


@pytest.mark.parametrize(
    "env, message",
    [
        ({"FAKE_ACCEPT_BAD": "1"}, "C2: the API accepted a template with secret_env"),
        ({"FAKE_INFRA_REFUSAL": "1"}, "failed, but not as a refusal"),
        ({"FAKE_ALLOW_CROSS": "1"}, "C5: the API accepted an actor of another"),
        (
            {"FAKE_OTHER_REASON": "1"},
            "C5: an actor of another atespace using the template was refused for another reason",
        ),
        ({"FAKE_ALLOW_SUSPEND": "1"}, "C6: the API accepted a suspend"),
        ({"FAKE_RESUME_CRASHES": "1"}, "C6: after a second resume"),
        (
            {"FAKE_WRONG_REASON": "1"},
            "C2: a template with secret_env was refused for another reason",
        ),
        ({"FAKE_NO_EXPIRE": "1"}, "forks deleted by their lifetime: not ready"),
        ({"FAKE_WORKER_STATE": "WORKER_STATE_UNAVAILABLE"}, "an ACTIVE gvisor-fork"),
    ],
)
def test_conformance_fails_on_each_broken_guarantee_and_leaves_nothing(
    tmp_path: Path, env: dict, message: str
) -> None:
    run, state = _conformance(tmp_path, _engine_template(), **env)
    assert run.returncode == 1
    assert message in run.stdout
    assert "event=summary result=fail" in run.stdout
    # Cleanup deleted the forks, the templates (the engine and any accepted
    # bad one) and then the atespaces, which the API refuses while they hold
    # a child.
    assert _nothing_left(state)


def test_conformance_refuses_a_template_it_cannot_edit(tmp_path: Path) -> None:
    run, state = _conformance(
        tmp_path, _engine_template().replace("singleUse: true", "singleUse: yes")
    )
    assert run.returncode == 1
    assert "has no 'singleUse: true' to edit" in run.stdout
    assert _nothing_left(state)


def test_staged_images_name_the_published_fork_digests() -> None:
    # The references the substrate-fork-images and substrate-fork-engine
    # workflows published (their run summaries). The test compares strings: it
    # does not pull the images.
    template = yaml.safe_load(_TEMPLATE.read_text())
    (container,) = template["containers"]
    pod = _conformance_job()["spec"]["template"]["spec"]
    (cli,) = [v for v in pod["volumes"] if v["name"] == "cli"]
    images = {
        "engine": container["image"],
        "cli": cli["image"]["reference"],
        "worker": _pool()["spec"]["workerImage"],
    }
    assert images == {
        "engine": _FORK_IMAGES
        + "engine-oss:1.186.0-946d07e5597c@sha256:"
        + "dbffb4d73f072b2a71a05356a657a595bd147357bc85a538139f2634be47b238",
        "cli": _FORK_IMAGES
        + "kubectl-ate:fork-c7f37a993862@sha256:"
        + "7e9c7b9d285a5c3bfd897da797acf88521c526ed478af618d5d8958c3241e7a6",
        "worker": _FORK_IMAGES
        + "ateworker-gvisor:fork-d2077e5332da@sha256:"
        + "416914606bc0c54c530bc842b58167cb161ced7f79a082f5f4e04b5afbb7e6d1",
    }


# The latency Jobs and their script.

_LATENCY = _HERE / "latency" / "latency.py"
_LATENCY_TEMPLATE = _HERE / "latency" / "template.yaml"
_LATENCY_JOBS = {
    "gvisor-fork-latency-1": ("gvisor-fork-latency", "control"),
    "gvisor-fork-latency-data-1": ("gvisor-fork-latency-data", "all"),
}


def _latency_docs() -> list[dict]:
    return _kustomize(_HERE / "latency")


def _latency_job(name: str) -> dict:
    return _one(_latency_docs(), "Job", name)


def _env(container: dict) -> dict:
    return {e["name"]: e.get("value") for e in container["env"]}


def test_latency_directory_is_staged_and_not_listed_by_the_parent() -> None:
    parent = yaml.safe_load((_HERE / "kustomization.yaml").read_text())
    assert not [r for r in parent["resources"] if "latency" in r]
    assert "gvisor-fork-latency" not in {
        d["metadata"]["name"] for d in _docs() if d["kind"] in ("Job", "ConfigMap")
    }
    # Both Jobs are suspended: wired, they would hold the Application in health
    # Suspended, so the change that runs them lists the directory.
    for name in _LATENCY_JOBS:
        assert _latency_job(name)["spec"]["suspend"] is True


@pytest.mark.parametrize("name", list(_LATENCY_JOBS))
def test_latency_jobs_are_suspended_and_run_as_ate_client(name: str) -> None:
    label, mode = _LATENCY_JOBS[name]
    job = _latency_job(name)
    assert job["spec"]["suspend"] is True
    assert job["spec"]["backoffLimit"] == 0
    assert job["spec"]["activeDeadlineSeconds"] <= 3600
    pod = job["spec"]["template"]["spec"]
    assert job["spec"]["template"]["metadata"]["labels"] == {"app": label}
    assert pod["serviceAccountName"] == "ate-client"
    assert pod["restartPolicy"] == "Never"
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    # SIGTERM cleanup waits up to STATE_WAIT_SECONDS (120) for the seed to go.
    assert pod["terminationGracePeriodSeconds"] >= 240
    (container,) = pod["containers"]
    assert "@sha256:" in container["image"]
    assert not [e for e in container["env"] if "valueFrom" in e]
    assert _env(container)["MODE"] == mode
    context = container["securityContext"]
    assert context["allowPrivilegeEscalation"] is False
    assert context["readOnlyRootFilesystem"] is True
    assert context["capabilities"] == {"drop": ["ALL"]}
    assert {"memory", "ephemeral-storage"} <= set(container["resources"]["limits"])
    # The only API credential is the audience-bound token, as in conformance.
    (token,) = [v for v in pod["volumes"] if v["name"] == "ate-token"]
    (source,) = token["projected"]["sources"]
    assert source["serviceAccountToken"]["audience"] == "api.ate-system.svc"


def test_latency_jobs_grant_nothing_new() -> None:
    kinds = {d["kind"] for d in _latency_docs()}
    assert not kinds & {"Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding"}


def test_latency_jobs_use_the_conformance_cli_by_digest() -> None:
    reference = {}
    for name in [*_LATENCY_JOBS, "gvisor-fork-conformance-9"]:
        pod = (_latency_job(name) if name in _LATENCY_JOBS else _conformance_job())[
            "spec"
        ]["template"]["spec"]
        (cli,) = [v for v in pod["volumes"] if v["name"] == "cli"]
        reference[name] = cli["image"]["reference"]
        assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert len(set(reference.values())) == 1


def test_only_the_data_job_holds_a_router_identity() -> None:
    control = _latency_job("gvisor-fork-latency-1")["spec"]["template"]["spec"]
    assert {v["name"] for v in control["volumes"]} == {
        "tmp",
        "config",
        "cli",
        "ate-token",
    }
    data = _latency_job("gvisor-fork-latency-data-1")["spec"]["template"]["spec"]
    volumes = {v["name"]: v for v in data["volumes"]}
    (cert,) = volumes["router"]["projected"]["sources"]
    # The client certificate the router checks, from the signer the router's
    # own manifest names for pod identity.
    assert cert["podCertificate"]["signerName"] == (
        "podidentity.podcert.ate.dev/identity"
    )
    (ca,) = volumes["router-ca"]["projected"]["sources"]
    assert ca["clusterTrustBundle"]["signerName"] == (
        "servicedns.podcert.ate.dev/identity"
    )
    (container,) = data["containers"]
    paths = {m["name"]: m["mountPath"] for m in container["volumeMounts"]}
    # The script's default paths are the mounts the Job makes.
    latency = _load_latency()
    assert latency.ROUTER_CERT == paths["router"] + "/credential-bundle.pem"
    assert latency.ROUTER_CA == paths["router-ca"] + "/trust-bundle.pem"
    assert latency.ROUTER_URL == "https://atenet-router.ate-system.svc:443"
    assert paths["router"] == "/var/run/router"
    assert paths["router-ca"] == "/var/run/router-ca"


def test_latency_jobs_reach_only_the_api_and_the_data_job_the_router() -> None:
    docs = _latency_docs()
    control = _one(docs, "CiliumNetworkPolicy", "gvisor-fork-latency")["spec"]
    data = _one(docs, "CiliumNetworkPolicy", "gvisor-fork-latency-data")["spec"]
    assert control["endpointSelector"]["matchLabels"] == {"app": "gvisor-fork-latency"}
    assert data["endpointSelector"]["matchLabels"] == {
        "app": "gvisor-fork-latency-data"
    }
    assert "ingress" not in control and "ingress" not in data
    kube, api = control["egress"]
    assert kube["toEntities"] == ["kube-apiserver"]
    assert api["toEndpoints"] == [{"matchLabels": {"app": "ate-api-server"}}]
    assert api["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]
    assert data["egress"][:2] == control["egress"]
    (router,) = data["egress"][2:]
    assert router["toEndpoints"] == [{"matchLabels": {"app": "atenet-router"}}]
    assert router["toPorts"] == [{"ports": [{"port": "8443", "protocol": "TCP"}]}]
    admit = _one(docs, "CiliumNetworkPolicy", "ate-api-server-gvisor-fork-latency")
    (rule,) = admit["spec"]["ingress"]
    assert rule["fromEndpoints"] == [
        {"matchLabels": {"app": "gvisor-fork-latency"}},
        {"matchLabels": {"app": "gvisor-fork-latency-data"}},
    ]


def test_latency_jobs_mount_their_generated_config() -> None:
    docs = _latency_docs()
    for name in _LATENCY_JOBS:
        pod = _latency_job(name)["spec"]["template"]["spec"]
        (volume,) = [v for v in pod["volumes"] if v["name"] == "config"]
        config = _one(docs, "ConfigMap", volume["configMap"]["name"])
        assert config["data"] == {
            "latency.py": _LATENCY.read_text(),
            "template.yaml": _LATENCY_TEMPLATE.read_text(),
        }


def test_latency_template_is_a_fork_template_with_no_egress_and_no_env() -> None:
    template = yaml.safe_load(_LATENCY_TEMPLATE.read_text())
    fork = template["forkConfig"]
    assert fork["mode"] == "FORK_MODE_SEED_AND_FORK"
    assert fork["singleUse"] is True
    assert fork["egress"] == "FORK_EGRESS_NONE"
    # A pool child waits for its request: the lifetime must cover the wait.
    assert 60 <= fork["maxLifetimeSeconds"] <= 3600
    (container,) = template["containers"]
    assert "env" not in container
    # The same public engine image the conformance Job forks.
    conformance = yaml.safe_load(_TEMPLATE.read_text())
    assert container["image"] == conformance["containers"][0]["image"]
    assert template["workerSelector"] == conformance["workerSelector"]
    # The router sends a request to port 80 unless the client names another.
    assert container["command"][-1] == "0.0.0.0:80"
    assert container["wakeupProbe"]["httpGet"] == {"path": "/healthz", "port": 80}
    assert template["metadata"]["atespace"] == "fork-latency"
    assert template["metadata"]["atespace"] != conformance["metadata"]["atespace"]
    assert (
        template["resources"]["limits"]["memoryBytes"]
        < (fork["seedResources"]["limits"]["memoryBytes"])
    )


def _load_latency():
    spec = importlib.util.spec_from_file_location("latency_under_test", _LATENCY)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_percentiles_are_nearest_rank() -> None:
    latency = _load_latency()
    values = [float(i) for i in range(1, 101)]
    assert [latency.percentile(values, q) for q in (0.5, 0.95, 0.99)] == [50, 95, 99]
    # With fewer than 100 samples p99 is the maximum.
    twenty = [float(i) for i in range(1, 21)]
    assert latency.percentile(twenty, 0.99) == 20
    assert latency.percentile(twenty, 0.95) == 19
    assert latency.percentile([7.0], 0.5) == 7.0


def test_request_body_has_the_exact_size_and_one_fake_secret() -> None:
    latency = _load_latency()
    for size in (1024, 16384, 524288):
        body = latency.body_of(size)
        assert len(body) == size
        assert body.count(b"AKIAIOSFODNN7EXAMPLE") == 1
        body.decode("utf-8")


# latency.py against a fake kubectl-ate and a fake router. The fake CLI keeps
# its state in a file under a lock, because the script calls it from threads.

_LATENCY_FAKE = """\
import fcntl, json, os, re, sys
S = os.environ["FAKE_STATE"]
lock = open(S + ".lock", "w")
fcntl.flock(lock, fcntl.LOCK_EX)
st = json.load(open(S)) if os.path.exists(S) else {
    "atespaces": [], "templates": {}, "actors": {}, "calls": [], "next": 0}
a = sys.argv[1:]
preview = False
while a and a[0] in ("--endpoint", "--token-file", "--preview"):
    if a[0] == "--preview":
        preview, a = True, a[1:]
    else:
        a = a[2:]
st["calls"].append(("preview " if preview else "") + " ".join(a))
def save(): json.dump(st, open(S, "w"))
def flag(name):
    return a[a.index(name) + 1] if name in a else None
def fail(msg):
    save(); print(msg, file=sys.stderr); sys.exit(1)
def out(obj):
    save(); print(json.dumps(obj)); sys.exit(0)
consumed = set()
if os.path.exists(S + ".consumed"):
    consumed = set(open(S + ".consumed").read().split())
# A child exits after its one request and the API deletes its actor.
for gone in consumed:
    st["actors"].pop(gone, None)
verb = a[:2]
if verb == ["get", "workers"]:
    seeds = [{"seedActor": {"atespace": t["ns"], "name": "seed-" + t["name"]},
              "seedActorUid": "u-seed", "templateUid": t["uid"], "workerEpoch": 1}
             for t in st["templates"].values()]
    status = {"state": "WORKER_STATE_ACTIVE", "seeds": seeds}
    if os.environ.get("FAKE_CAP_CPU"):
        # protojson writes an int64 as a string.
        status["capacity"] = {"cpuMillicores": os.environ["FAKE_CAP_CPU"],
                              "memoryBytes": os.environ["FAKE_CAP_MEM"]}
        status["allocated"] = {"cpuMillicores": "1000", "memoryBytes": "268435456"}
    out({"workers": [{"workerPool": "gvisor-fork", "status": status}]})
if verb == ["create", "atespace"]:
    st["atespaces"].append(a[2]); out({})
if verb == ["create", "actor-template"]:
    text = open(a[3]).read()
    ns = re.search(r"(?m)^  atespace: (.*)$", text).group(1)
    name = re.search(r"(?m)^  name: (.*)$", text).group(1)
    st["next"] += 1
    st["templates"][ns + "/" + name] = {"ns": ns, "name": name, "uid": "u-t%d" % st["next"]}
    out({})
if verb == ["get", "actor-template"]:
    rows = [{"metadata": {"atespace": t["ns"], "name": t["name"], "uid": t["uid"]}}
            for t in st["templates"].values() if t["ns"] == flag("-a")]
    out(rows[0] if len(a) > 2 and not a[2].startswith("-") else {"actorTemplates": rows})
if verb == ["create", "actor"]:
    if not preview:
        fail("rpc error: code = FailedPrecondition desc = needs the ForkSeed preview gate")
    st["actors"][a[2]] = {"name": a[2], "state": "ACTOR_STATE_SUSPENDED"}
    st["peak"] = max(st.get("peak", 0), len(st["actors"]))
    out({})
if verb == ["resume", "actor"]:
    st["actors"][a[2]]["state"] = "ACTOR_STATE_RUNNING"; out({})
if verb == ["get", "actors"]:
    if flag("-a") not in st["atespaces"]:
        fail("rpc error: code = NotFound desc = atespace")
    rows = [{"metadata": {"atespace": flag("-a"), "name": x["name"]},
             "status": {"state": x["state"], "fork": {"role": "FORK_ROLE_FORK"}}}
            for x in st["actors"].values() if x["name"] not in consumed]
    for t in st["templates"].values():
        rows.append({"metadata": {"atespace": t["ns"], "name": "seed-" + t["name"]},
                     "status": {"state": "ACTOR_STATE_RUNNING",
                                "fork": {"role": "FORK_ROLE_SEED"}}})
    out({"actors": rows})
if verb == ["delete", "actor"]:
    st["actors"].pop(a[2], None); out({})
if verb == ["delete", "actor-template"]:
    st["templates"].pop(flag("-a") + "/" + a[2], None); out({})
if verb == ["delete", "atespace"]:
    if st["actors"]:
        fail("rpc error: code = FailedPrecondition desc = atespace is not empty")
    st["atespaces"].remove(a[2]); out({})
fail("fake: unknown " + " ".join(a))
"""


class _Router:
    """A router that answers like the engine and records what it was sent."""

    def __init__(self, state: Path, status: int = 200) -> None:
        self.requests: list[tuple[str, int]] = []
        router = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self) -> None:
                length = int(self.headers["Content-Length"])
                self.rfile.read(length)
                actor = self.headers["ate-target-actor"]
                router.requests.append((actor, length))
                with open(str(state) + ".consumed", "a") as consumed:
                    consumed.write(actor.split("/")[1] + "\n")
                payload = b'.\n{"results": [{"check_id": "x"}], "errors": []}'
                self.send_response(status)
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

            def log_message(self, *args) -> None:
                pass

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self) -> None:
        self.server.shutdown()
        self.server.server_close()


def _latency(tmp_path: Path, template=None, router_status=200, **env):
    fake = tmp_path / "kubectl-ate"
    fake.write_text(f"#!{sys.executable}\n" + _LATENCY_FAKE)
    fake.chmod(0o755)
    path = tmp_path / "template.yaml"
    path.write_text(_LATENCY_TEMPLATE.read_text() if template is None else template)
    state = tmp_path / "state.json"
    router = _Router(state, router_status)
    try:
        run = subprocess.run(
            [sys.executable, "-I", str(_LATENCY)],
            env={
                **_PYTHON_RUNTIME_ENV,
                "ATE_BIN": str(fake),
                "FAKE_STATE": str(state),
                "TEMPLATE_FILE": str(path),
                "ROUTER_URL": router.url,
                "POLL_SECONDS": "0.01",
                "WORKER_WAIT_SECONDS": "2",
                "SEED_WAIT_SECONDS": "2",
                "STATE_WAIT_SECONDS": "5",
                "REQUEST_TIMEOUT_SECONDS": "5",
                "SEQUENTIAL": "3",
                "CONCURRENCY": "2,3",
                "BODY_BYTES": "1024,4096",
                "LARGE_SAMPLES": "2",
                "FLOOR_SAMPLES": "2",
                "ROUNDS": "2",
                **env,
            },
            capture_output=True,
            text=True,
            timeout=120,
        )
    finally:
        router.close()
    final = json.loads(state.read_text()) if state.exists() else None
    return run, final, router


def _stats(stdout: str) -> dict[tuple[str, str, str], dict[str, str]]:
    """Map (phase, mode, metric) to the key=value pairs of its stats line."""
    found = {}
    for line in stdout.splitlines():
        if line.startswith("LATENCY ") and "event=stats" in line:
            pairs = dict(p.split("=", 1) for p in line.split()[1:])
            found[(pairs["phase"], pairs["mode"], pairs["metric"])] = pairs
    return found


def _left(state: dict) -> bool:
    return bool(state["atespaces"] or state["templates"] or state["actors"])


def test_latency_control_mode_reports_the_api_path_and_skips_requests(
    tmp_path: Path,
) -> None:
    run, state, router = _latency(tmp_path, MODE="control")
    assert run.returncode == 0, run.stdout + run.stderr
    found = _stats(run.stdout)
    for metric in ("create_ms", "resume_ms", "create_to_ready_ms", "delete_ms"):
        row = found[("control_seq", "control", metric)]
        assert row["n"] == "3" and row["unit"] == "ms"
        assert {"p50", "p95", "p99", "max"} <= set(row)
    # A burst of 3 repeats twice: the stats pool 6 samples, so p95 is not the max
    # of one burst.
    assert found[("control_k3", "control", "create_to_ready_ms")]["n"] == "6"
    assert found[("control_k2", "control", "create_to_ready_ms")]["n"] == "4"
    assert ("floor", "api", "cli_floor_ms") in found
    assert "event=burst k=2" in run.stdout and "per_second=" in run.stdout
    assert "event=data_phase result=skipped reason=MODE=control" in run.stdout
    assert "event=summary result=ok" in run.stdout
    assert router.requests == []
    assert not _left(state)


def test_latency_all_mode_measures_pool_ondemand_and_cold_requests(
    tmp_path: Path,
) -> None:
    run, state, router = _latency(tmp_path, MODE="all")
    assert run.returncode == 0, run.stdout + run.stderr
    found = _stats(run.stdout)
    # The pool: a request to a child that already waits, for both body sizes.
    pool = found[("pool_seq", "pool", "send_to_result_ms")]
    assert pool["n"] in ("2", "3") and pool["body"] in ("1024", "4096")
    assert ("pool_k3", "pool", "send_to_result_ms") in found
    assert ("pool_seq", "pool", "connect_ms") in found
    # On demand: the three numbers the design compares.
    for metric in ("create_to_ready_ms", "send_to_result_ms", "total_ms"):
        assert ("ondemand_k1", "ondemand", metric) in found
        assert ("ondemand_k2", "ondemand", metric) in found
    # Cold: the router resumes the actor, so only the total is meaningful.
    assert ("cold_k1", "cold", "total_ms") in found
    assert ("cold_k3", "cold", "total_ms") in found
    assert ("cold_k1", "cold", "create_to_ready_ms") not in found
    # The request names the actor in the template's atespace and carries the body.
    assert router.requests
    assert all(a.startswith("fork-latency/lat-") for a, _ in router.requests)
    assert {n for _, n in router.requests} == {1024, 4096}
    # Every actor got one request: single use.
    names = [a for a, _ in router.requests]
    assert len(names) == len(set(names))
    assert "event=summary result=ok" in run.stdout
    assert not _left(state)
    # Every API call carries --preview, as the API requires for a fork template.
    assert all(c.startswith("preview ") for c in state["calls"])


def test_latency_refuses_a_placeholder_engine_image_before_any_api_call(
    tmp_path: Path,
) -> None:
    text = re.sub(
        r"@sha256:[0-9a-f]{64}", "@sha256:" + "0" * 64, _LATENCY_TEMPLATE.read_text()
    )
    run, state, _ = _latency(tmp_path, template=text)
    assert run.returncode == 1
    assert "no real sha256 digest" in run.stdout
    assert state is None  # the fake CLI never ran


def test_latency_fails_on_a_router_error_and_leaves_nothing(tmp_path: Path) -> None:
    run, state, _ = _latency(tmp_path, router_status=503, MODE="all")
    assert run.returncode == 1
    assert "HTTP 503" in run.stdout
    assert "event=summary result=fail" in run.stdout
    assert not _left(state)


def test_latency_child_booking_is_the_template_limits_plus_the_overhead() -> None:
    latency = _load_latency()
    cpu, memory = latency.child_booking(_LATENCY_TEMPLATE.read_text())
    template = yaml.safe_load(_LATENCY_TEMPLATE.read_text())
    assert cpu == template["resources"]["limits"]["cpuMillicores"]
    assert memory == template["resources"]["limits"]["memoryBytes"] + (16 << 20)


def test_latency_stops_early_when_the_pool_cannot_book_the_burst(
    tmp_path: Path,
) -> None:
    # 2 CPU is the staged pool: the seed (1000m is allocated) and one child.
    run, state, router = _latency(
        tmp_path, MODE="control", FAKE_CAP_CPU="2000", FAKE_CAP_MEM=str(1280 << 20)
    )
    assert run.returncode == 1
    assert "capacity: 5 children book 5000m CPU" in run.stdout
    assert "event=capacity children=5" in run.stdout
    assert "event=summary result=fail" in run.stdout
    # It stopped before any phase created an actor, and cleaned up.
    assert not [c for c in state["calls"] if c.startswith("preview create actor ")]
    assert not _left(state)


def test_latency_runs_when_the_pool_books_the_burst_and_keeps_a_batch_small(
    tmp_path: Path,
) -> None:
    # Seed 1000m allocated, 9 CPU in all: 8 free covers 3 children of headroom.
    run, state, router = _latency(
        tmp_path,
        MODE="all",
        CONCURRENCY="2",
        POOL_BATCH="2",
        FAKE_CAP_CPU="9000",
        FAKE_CAP_MEM=str(2048 << 20),
    )
    assert run.returncode == 0, run.stdout + run.stderr
    assert "event=capacity children=3" in run.stdout
    # No phase held more actors than the batch or the burst.
    assert state["peak"] <= 2


def test_latency_skips_the_capacity_check_when_the_worker_reports_none(
    tmp_path: Path,
) -> None:
    run, state, _ = _latency(tmp_path, MODE="control")
    assert run.returncode == 0, run.stdout + run.stderr
    assert "event=capacity result=unknown" in run.stdout


def test_latency_pools_the_rounds_of_a_concurrent_burst(tmp_path: Path) -> None:
    run, state, router = _latency(tmp_path, MODE="all", ROUNDS="3", CONCURRENCY="2")
    assert run.returncode == 0, run.stdout + run.stderr
    found = _stats(run.stdout)
    assert found[("pool_k2", "pool", "send_to_result_ms")]["n"] == "6"
    assert found[("ondemand_k2", "ondemand", "total_ms")]["n"] == "6"
    assert found[("cold_k2", "cold", "total_ms")]["n"] == "6"
    assert run.stdout.count("event=burst k=2 round=") == 3
    assert not _left(state)


# Gate X5 (x5/): fork children with gateway egress, through the router.

_X5 = _HERE / "x5"


def _x5_module():
    spec = importlib.util.spec_from_file_location("x5", _X5 / "x5.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_x5_template_forks_with_gateway_egress_and_a_pinned_image() -> None:
    template = yaml.safe_load(
        _x5_module().template_text(
            "print(1)\n",
            (_X5 / "template.yaml").read_text(),
            ["192.0.2.1", "192.0.2.2"],
        )
    )
    fork = template["forkConfig"]
    assert fork["egress"] == "FORK_EGRESS_GATEWAY"
    assert fork["singleUse"] is True and fork["mode"] == "FORK_MODE_SEED_AND_FORK"
    (container,) = template["containers"]
    assert container["command"] == ["python3", "-I", "-c", "print(1)"]
    assert container["args"] == ["192.0.2.1", "192.0.2.2"]
    assert "@sha256:" in container["image"]
    assert not container.get("env"), "template env is public: every child inherits it"
    assert _fork_template_errors(template) == []


def test_x5_policy_admits_only_mcp_grafana() -> None:
    policy = yaml.safe_load((_X5 / "policy.yaml").read_text())
    assert policy == {
        "rules": [
            {
                "http": {
                    "hostnames": ["mcp-grafana.grafana.svc.cluster.local"],
                    "ports": {"numbers": [8000]},
                }
            }
        ]
    }


def test_x5_probe_checkpoints_before_it_binds() -> None:
    source = (_X5 / "probe.py").read_text()
    main = source[source.index("def main()") :]
    assert main.index("checkpoint()") < main.index("HTTPServer(")
    # The denied host must not be one the policy admits.
    assert "hindsight-api.hindsight.svc.cluster.local:8888" in source


def test_x5_child_posts_to_resolved_addresses_with_service_hosts(monkeypatch) -> None:
    spec = importlib.util.spec_from_file_location("probe", _X5 / "probe.py")
    probe = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(probe)
    received = []

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_POST(self):
            received.append(
                (self.server.server_address, self.path, self.headers["Host"])
            )
            self.send_response(401)
            self.end_headers()

    addresses = ["127.0.0.1", "127.0.0.2"]
    monkeypatch.setattr(sys, "argv", ["probe", *addresses])
    monkeypatch.setattr(probe, "resolve", lambda name: {})
    with (
        http.server.HTTPServer((addresses[0], 0), Handler) as allowed,
        http.server.HTTPServer((addresses[1], 0), Handler) as denied,
    ):
        allowed_host = f"mcp.invalid:{allowed.server_port}"
        denied_host = f"other.invalid:{denied.server_port}"
        monkeypatch.setattr(probe, "ALLOWED_URL", f"http://{allowed_host}/mcp")
        monkeypatch.setattr(probe, "DENIED_URL", f"http://{denied_host}/")
        threads = []
        for server in (allowed, denied):
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            threads.append(thread)
        try:
            probe.run_checks()
        finally:
            for server in (allowed, denied):
                server.shutdown()
            for thread in threads:
                thread.join()
        assert received == [
            (allowed.server_address, "/mcp", allowed_host),
            (denied.server_address, "/", denied_host),
        ]


def test_x5_child_exits_only_after_the_router_reads_the_answer(monkeypatch) -> None:
    # Run -4 lost od-3's answer: the child exited straight after the write,
    # before the router read the body. The child must say Connection: close
    # and exit only after the client closes its side.
    spec = importlib.util.spec_from_file_location("probe", _X5 / "probe.py")
    probe = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(probe)
    checks = {"allowed": {"status": 401}, "denied": {"status": 403}, "dns": {}}
    monkeypatch.setattr(probe, "run_checks", lambda: checks)
    exited = threading.Event()
    monkeypatch.setattr(probe.os, "_exit", lambda code: exited.set())
    with http.server.HTTPServer(("127.0.0.1", 0), probe.Handler) as server:
        thread = threading.Thread(target=server.handle_request)
        thread.start()
        # A raw socket, so the test, not http.client, decides when to close.
        conn = socket.create_connection(("127.0.0.1", server.server_port), timeout=10)
        conn.sendall(b"POST /run HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{}")
        raw = b""
        while chunk := conn.recv(4096):  # ends at the child's FIN
            raw += chunk
        assert not exited.wait(0.2), "the child exited before the client closed"
        conn.close()
        assert exited.wait(probe.LINGER)
        thread.join()
    head, _, body = raw.partition(b"\r\n\r\n")
    assert b"\r\nConnection: close" in head
    assert json.loads(body) == checks


def test_x5_verdict() -> None:
    verdict = _x5_module().verdict
    good = {
        "allowed": {"status": 401},
        "denied": {"status": 403},
        "dns": {"error": "gaierror"},
    }
    assert verdict(good) == {"allowed": True, "denied": True, "dns": True}
    assert verdict({**good, "denied": {"error": "ConnectionResetError"}})["denied"]
    for status in (404, 403, 502, 503, 504):
        assert not verdict({**good, "allowed": {"status": status}})["allowed"]
    assert not verdict({**good, "allowed": {"error": "timeout"}})["allowed"]
    assert not verdict({**good, "denied": {"status": 401}})["denied"]
    assert not verdict({**good, "dns": {"addresses": ["93.184.215.14"]}})["dns"]


def test_x5_job_runs_once_as_ate_client_with_the_fork_cli() -> None:
    docs = list(yaml.safe_load_all((_X5 / "job.yaml").read_text()))
    (job,) = [d for d in docs if d["kind"] == "Job"]
    assert job["metadata"]["name"] == "gvisor-fork-x5-6"
    assert job["spec"]["suspend"] is False and job["spec"]["backoffLimit"] == 0
    pod = job["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "ate-client"
    (cli,) = [v for v in pod["volumes"] if v["name"] == "cli"]
    assert (
        cli["image"]["reference"]
        == _conformance_job()["spec"]["template"]["spec"]["volumes"][
            [
                v["name"]
                for v in _conformance_job()["spec"]["template"]["spec"]["volumes"]
            ].index("cli")
        ]["image"]["reference"]
    )


def test_x5_probe_fits_one_container_argument() -> None:
    # The API refuses a container argument over 4096 characters (run -1 failed
    # on it), so the template carries probe.py as code only.
    module = _x5_module()
    code = module.compact((_X5 / "probe.py").read_text())
    assert len(code) <= module.ARG_LIMIT == 4096
    assert code.index("checkpoint()\n") < code.index("HTTPServer(")
    compile(code, "probe.py", "exec")


# The PreSync drain before Agent Substrate v1.1.0 (v110-drain-job.yaml).


def _drain_job() -> dict:
    return _one(_docs(), "Job", "substrate-v110-fork-drain")


def test_drain_job_is_a_presync_hook_that_can_stop_the_sync() -> None:
    job = _drain_job()
    assert job["metadata"]["namespace"] == "ate-system"
    # No ignore-healthcheck: a failed drain must stop the sync before wave 0.
    assert job["metadata"]["annotations"] == {
        "argocd.argoproj.io/hook": "PreSync",
        "argocd.argoproj.io/hook-delete-policy": "BeforeHookCreation",
    }
    assert job["spec"]["backoffLimit"] == 1
    assert job["spec"]["activeDeadlineSeconds"] == 600
    # The label of the provisioning Job, whose network policies are already live.
    assert job["spec"]["template"]["metadata"]["labels"] == {
        "app": "factory-v2-fork-provision"
    }


def test_drain_job_needs_nothing_from_the_sync_it_precedes() -> None:
    pod = _drain_job()["spec"]["template"]["spec"]
    volumes = {v["name"]: v for v in pod["volumes"]}
    assert set(volumes) == {"tmp", "cli-old", "cli-new", "ate-token"}
    assert not [v for v in volumes.values() if "configMap" in v or "secret" in v]
    (container,) = pod["containers"]
    assert container["command"][:3] == ["python3", "-I", "-c"]
    assert len(container["command"]) == 4
    # Kubernetes expands $(VAR) in a command.
    assert "$(" not in container["command"][3]
    assert "envFrom" not in container
    assert not [e for e in container["env"] if "valueFrom" in e]
    assert volumes["cli-old"]["image"]["reference"] == (
        _FORK_IMAGES + "kubectl-ate:fork-005fcb5ff18b"
        "@sha256:7e31e0932db1420dfb1edc35e094fdc427ebdeea88ba6f7f7d108c4770bbd028"
    )
    assert volumes["cli-new"]["image"]["reference"] == (
        _FORK_IMAGES + "kubectl-ate:fork-d2077e5332da"
        "@sha256:735263772a150509ff31bfbe805d337c764ef860eaf416efec6782946aa93b75"
    )
    (token,) = volumes["ate-token"]["projected"]["sources"]
    assert token["serviceAccountToken"] == {
        "audience": "api.ate-system.svc",
        "expirationSeconds": 3600,
        "path": "token",
    }
    mounts = {m["name"]: m for m in container["volumeMounts"]}
    assert set(mounts) == set(volumes)
    for name in ("cli-old", "cli-new", "ate-token"):
        assert mounts[name]["readOnly"] is True


def test_drain_job_is_bounded_and_locked_down() -> None:
    pod = _drain_job()["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "ate-client"
    assert pod["restartPolicy"] == "Never"
    assert pod["automountServiceAccountToken"] is True
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]
    assert pod["securityContext"] == {
        "runAsNonRoot": True,
        "runAsUser": 65534,
        "runAsGroup": 65534,
        "fsGroup": 65534,
        "seccompProfile": {"type": "RuntimeDefault"},
    }
    (container,) = pod["containers"]
    assert "@sha256:" in container["image"]
    assert container["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    assert container["resources"] == {
        "requests": {"cpu": "50m", "memory": "64Mi", "ephemeral-storage": "64Mi"},
        "limits": {"memory": "256Mi", "ephemeral-storage": "64Mi"},
    }
    (tmp,) = [v for v in pod["volumes"] if v["name"] == "tmp"]
    assert tmp["emptyDir"] == {"sizeLimit": "64Mi"}


# A kubectl-ate stand-in over a JSON state file. It answers as protojson does:
# an empty list is left out of the answer.
_FAKE_ATE = r"""
import json, os, sys
from pathlib import Path

root = Path(os.environ["FAKE_STATE"])
which, args = sys.argv[1], sys.argv[2:]
assert args[:4] == [
    "--endpoint", "api.ate-system.svc:443", "--token-file", "/var/run/ate/token",
]
args = args[4:]
preview = args[:1] == ["--preview"]
args = args[preview:]
with (root / "calls").open("a") as out:
    out.write(which + " " + " ".join(args) + "\n")
state = json.loads((root / "state.json").read_text())


def fail(text):
    sys.stderr.write("Error: " + text + "\n")
    sys.exit(1)


def show(key, found):
    print(json.dumps({key: found} if found else {}))


if which == "new":
    assert args == ["get", "external-volumes", "-A", "-o", "json"]
    if state["probe"]:
        fail(state["probe"])
    print("{}")
    sys.exit(0)
if args == ["get", "atespaces", "-o", "json"]:
    show("atespaces", [{"metadata": {"name": n}} for n in state["atespaces"]])
    sys.exit(0)
assert preview, args
if args[0] == "get":
    kind = {"actor-templates": "actorTemplates", "actors": "actors"}[args[1]]
    assert args[2] == "-a" and args[4:] == ["-o", "json"]
    # The seeds of a deleted template go after some listings.
    for actor in list(state["actors"]):
        if kind == "actors" and "going" in actor:
            actor["going"] -= 1
            if actor["going"] < 0:
                state["actors"].remove(actor)
    (root / "state.json").write_text(json.dumps(state))
    show(kind, [o for o in state[kind] if o["metadata"]["atespace"] == args[3]])
    sys.exit(0)
assert args[0] == "delete" and args[3] == "-a", args
_, kind, name, _, space = args
key = {"actor": "actors", "actor-template": "actorTemplates"}[kind]
found = [o for o in state[key] if o["metadata"] == {"atespace": space, "name": name}]
if not found:
    fail("rpc error: code = NotFound desc = " + name + " not found")
fork = (found[0].get("status") or {}).get("fork") or {}
if fork.get("role") == "FORK_ROLE_SEED":
    fail("rpc error: code = FailedPrecondition desc = a seed is a system actor")
if name == state["stuck"]:
    fail("rpc error: code = Aborted desc = another operation is in progress")
state[key].remove(found[0])
if kind == "actor-template":
    for actor in state["actors"]:
        ref = actor["actorTemplate"]
        if (ref["atespace"], ref["name"]) == (space, name):
            actor["going"] = 3
(root / "state.json").write_text(json.dumps(state))
if state["raced"] == name:
    fail("rpc error: code = NotFound desc = " + name + " not found")
print("deleted")
"""


def _drain_state(**extra) -> dict:
    def template(space: str, name: str, **fields) -> dict:
        return {"metadata": {"atespace": space, "name": name}, **fields}

    def actor(space: str, name: str, tmpl: str, role: str | None = None) -> dict:
        status: dict = {"state": "ACTOR_STATE_RUNNING"}
        if role:
            status["fork"] = {"role": role}
        return {
            "metadata": {"atespace": space, "name": name},
            "actorTemplate": {"atespace": space, "name": tmpl},
            "status": status,
        }

    return {
        "probe": "failed to list external volumes: rpc error: code = Unimplemented "
        "desc = unknown method ListExternalVolumes",
        "stuck": "",
        "raced": "",
        "atespaces": ["code-runner", "review", "bosun"],
        "actorTemplates": [
            template("code-runner", "runner", forkConfig={"maxForks": 7}),
            # protojson prints an empty message as {}.
            template("review", "reviewer", forkConfig={}),
            template("review", "plain"),
            template("bosun", "bosun"),
            # The name of a fork template, in an atespace where it is no fork.
            template("bosun", "runner"),
        ],
        "actors": [
            actor("code-runner", "seed-1", "runner", "FORK_ROLE_SEED"),
            actor("code-runner", "child-1", "runner", "FORK_ROLE_FORK"),
            actor("review", "seed-2", "reviewer", "FORK_ROLE_SEED"),
            # The golden actor has no fork state. Its template matches.
            actor("review", "golden", "reviewer"),
            # A fork actor whose template is already gone.
            actor("review", "orphan", "removed", "FORK_ROLE_FORK"),
            actor("review", "plain-1", "plain"),
            actor("bosun", "bosun-1", "bosun"),
            actor("bosun", "runner-1", "runner"),
        ],
        **extra,
    }


def _run_drain(tmp_path: Path, state: dict, wait: str = "30"):
    (tmp_path / "fake.py").write_text(_FAKE_ATE)
    (tmp_path / "state.json").write_text(json.dumps(state))
    (tmp_path / "calls").write_text("")
    bins = {}
    for which in ("old", "new"):
        path = tmp_path / f"kubectl-ate-{which}"
        path.write_text(
            f'#!/bin/sh\nexec "{sys.executable}" -I "{tmp_path}/fake.py" {which} "$@"\n'
        )
        path.chmod(0o755)
        bins[which] = str(path)
    (container,) = _drain_job()["spec"]["template"]["spec"]["containers"]
    done = subprocess.run(
        [sys.executable, *container["command"][1:]],
        env={
            **_PYTHON_RUNTIME_ENV,
            "ATE_OLD_BIN": bins["old"],
            "ATE_NEW_BIN": bins["new"],
            "FAKE_STATE": str(tmp_path),
            "DRAIN_WAIT_SECONDS": wait,
            "POLL_SECONDS": "0.01",
        },
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert done.stderr == ""
    assert all(line.startswith("DRAIN ") for line in done.stdout.splitlines())
    calls = (tmp_path / "calls").read_text().splitlines()
    return done, calls, json.loads((tmp_path / "state.json").read_text())


def test_drain_does_nothing_on_v110(tmp_path: Path) -> None:
    done, calls, state = _run_drain(tmp_path, _drain_state(probe=""))
    assert done.returncode == 0, done.stdout
    assert done.stdout == "DRAIN event=skip reason=already_v110 result=ok\n"
    assert calls == ["new get external-volumes -A -o json"]
    assert state == _drain_state(probe="")


@pytest.mark.parametrize(
    "probe",
    [
        "rpc error: code = Unavailable desc = connection refused",
        "rpc error: code = Unauthenticated desc = invalid bearer token",
        "rpc error: code = PermissionDenied desc = not a viewer",
    ],
)
def test_drain_fails_closed_when_the_probe_is_unclear(
    tmp_path: Path, probe: str
) -> None:
    done, calls, state = _run_drain(tmp_path, _drain_state(probe=probe))
    assert done.returncode == 1
    assert "event=error" in done.stdout and probe in done.stdout
    assert calls == ["new get external-volumes -A -o json"]
    assert state == _drain_state(probe=probe)


def test_drain_removes_every_fork_object_and_nothing_else(tmp_path: Path) -> None:
    done, calls, state = _run_drain(tmp_path, _drain_state())
    assert done.returncode == 0, done.stdout
    deletes = [c.removeprefix("old delete ") for c in calls if " delete " in c]
    # Actors first, then their templates. Never a seed: the API refuses that.
    assert deletes == [
        "actor child-1 -a code-runner",
        "actor golden -a review",
        "actor orphan -a review",
        "actor-template runner -a code-runner",
        "actor-template reviewer -a review",
    ]
    # It listed again until the seeds were gone.
    assert calls.count("old get atespaces -o json") > 2
    assert [t["metadata"]["name"] for t in state["actorTemplates"]] == [
        "plain",
        "bosun",
        "runner",
    ]
    assert [a["metadata"]["name"] for a in state["actors"]] == [
        "plain-1",
        "bosun-1",
        "runner-1",
    ]
    assert done.stdout.splitlines()[-1] == (
        "DRAIN event=summary drained_templates=2 drained_actors=5 "
        "orphaned_seeds_for_postgres=0 result=ok"
    )


def _seed(name: str, state: str) -> dict:
    return {
        "metadata": {"atespace": "review", "name": name},
        "actorTemplate": {"atespace": "review", "name": "removed"},
        "status": {"state": state, "fork": {"role": "FORK_ROLE_SEED"}},
    }


@pytest.mark.parametrize(
    ("name", "state"),
    [
        ("seed-0123456789abcdef", "ACTOR_STATE_RUNNING"),
        ("seed-0123456789abcdef", "ACTOR_STATE_RESUMING"),
        ("seed-0123456789abcdef0", "ACTOR_STATE_CRASHED"),
    ],
)
def test_drain_blocks_active_or_unexpected_seeds(
    tmp_path: Path, name: str, state: str
) -> None:
    initial = _drain_state(actorTemplates=[], actors=[_seed(name, state)])
    done, calls, _ = _run_drain(tmp_path, initial, wait="1")
    assert done.returncode == 1, done.stdout
    assert "not drained" in done.stdout and name in done.stdout
    assert not any(" delete " in call for call in calls)


def test_drain_hands_off_only_remaining_orphans(tmp_path: Path) -> None:
    initial = _drain_state()
    seeds = [
        _seed(f"seed-{i:016x}", f"ACTOR_STATE_{state}")
        for i, state in enumerate(["CRASHED", "SUSPENDED", "DELETING"])
    ]
    initial["actors"].extend(seeds)
    done, _, final = _run_drain(tmp_path, initial)
    assert done.returncode == 0, done.stdout
    assert final["actors"][-3:] == seeds
    assert done.stdout.splitlines()[-1] == (
        "DRAIN event=summary drained_templates=2 drained_actors=5 "
        "orphaned_seeds_for_postgres=3 result=ok"
    )


def test_drain_ignores_an_object_that_is_already_gone(tmp_path: Path) -> None:
    done, _, _ = _run_drain(tmp_path, _drain_state(raced="child-1"))
    assert done.returncode == 0, done.stdout
    assert "name=child-1 result=absent" in done.stdout


def test_drain_fails_and_names_what_is_left(tmp_path: Path) -> None:
    done, calls, _ = _run_drain(tmp_path, _drain_state(stuck="runner"), wait="2")
    assert done.returncode == 1
    last = done.stdout.splitlines()[-1]
    assert "event=error" in last and "result=fail" in last
    assert "not drained after 2s" in last
    assert "runner" in last and "seed-1" in last
    # A refused delete is tried again.
    assert calls.count("old delete actor-template runner -a code-runner") > 1
    assert "event=summary" not in done.stdout
