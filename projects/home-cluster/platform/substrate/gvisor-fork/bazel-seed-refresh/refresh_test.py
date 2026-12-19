"""Unit tests for the bazel-seed-refresh CronJob, refresher, and seed entrypoint."""

from __future__ import annotations

import base64
import importlib.util
import json
import os
import re
import subprocess
from pathlib import Path
from types import SimpleNamespace

import pytest
import yaml

_HERE = Path(__file__).resolve().parent
_DIGEST_A = "sha256:" + "a" * 64
_DIGEST_B = "sha256:" + "b" * 64
_DIGEST_RE = re.compile(r"@sha256:[0-9a-f]{64}$")


def _load_module(name: str, filename: str):
    spec = importlib.util.spec_from_file_location(name, _HERE / filename)
    module = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    spec.loader.exec_module(module)
    return module


def _docs() -> list[dict]:
    out = subprocess.check_output(
        [os.environ["KUSTOMIZE_BIN"], "build", str(_HERE)],
        text=True,
    )
    return [d for d in yaml.safe_load_all(out) if d]


def _one(docs: list[dict], kind: str, name: str) -> dict:
    (found,) = [d for d in docs if d["kind"] == kind and d["metadata"]["name"] == name]
    return found


def test_cronjob_is_digest_pinned_restricted_and_uses_ate_client() -> None:
    docs = _docs()
    cj = _one(docs, "CronJob", "bazel-seed-refresh")
    assert cj["metadata"]["namespace"] == "ate-system"
    assert cj["spec"]["schedule"] == "*/15 * * * *"
    assert cj["spec"]["concurrencyPolicy"] == "Forbid"
    job_spec = cj["spec"]["jobTemplate"]["spec"]
    assert job_spec["backoffLimit"] == 0
    assert job_spec["activeDeadlineSeconds"] <= 1800

    pod = job_spec["template"]["spec"]
    assert pod["serviceAccountName"] == "ate-client"
    assert pod["restartPolicy"] == "Never"
    assert pod["securityContext"]["runAsNonRoot"] is True
    assert pod["securityContext"]["seccompProfile"] == {"type": "RuntimeDefault"}
    assert pod["imagePullSecrets"] == [{"name": "ghcr-imagepull-secret"}]

    (container,) = pod["containers"]
    assert _DIGEST_RE.search(container["image"])
    sc = container["securityContext"]
    assert sc["allowPrivilegeEscalation"] is False
    assert sc["readOnlyRootFilesystem"] is True
    assert sc["capabilities"] == {"drop": ["ALL"]}
    assert {"memory", "ephemeral-storage"} <= set(container["resources"]["limits"])

    volumes = {v["name"]: v for v in pod["volumes"]}
    assert _DIGEST_RE.search(volumes["cli"]["image"]["reference"])
    assert "fork-3be0beb25e0e" in volumes["cli"]["image"]["reference"]
    assert volumes["ghcr-pull"]["secret"]["secretName"] == "ghcr-imagepull-secret"
    (token_src,) = volumes["ate-token"]["projected"]["sources"]
    assert token_src["serviceAccountToken"]["audience"] == "api.ate-system.svc"


def test_network_policies_restrict_refresher_to_api_and_ghcr() -> None:
    docs = _docs()
    egress_np = _one(docs, "CiliumNetworkPolicy", "bazel-seed-refresh")["spec"]
    assert egress_np["endpointSelector"]["matchLabels"] == {"app": "bazel-seed-refresh"}
    assert "ingress" not in egress_np
    dns, kube, api, ghcr = egress_np["egress"]
    assert dns["toPorts"][0]["rules"]["dns"] == [{"matchName": "ghcr.io"}]
    assert kube["toEntities"] == ["kube-apiserver"]
    assert kube["toPorts"] == [{"ports": [{"port": "6443", "protocol": "TCP"}]}]
    assert api["toEndpoints"] == [{"matchLabels": {"app": "ate-api-server"}}]
    assert api["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]
    assert ghcr["toFQDNs"] == [{"matchName": "ghcr.io"}]
    assert ghcr["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]

    ingress_np = _one(docs, "CiliumNetworkPolicy", "ate-api-server-bazel-seed-refresh")[
        "spec"
    ]
    assert ingress_np["endpointSelector"]["matchLabels"] == {"app": "ate-api-server"}
    (rule,) = ingress_np["ingress"]
    assert rule["fromEndpoints"] == [{"matchLabels": {"app": "bazel-seed-refresh"}}]
    assert rule["toPorts"] == [{"ports": [{"port": "443", "protocol": "TCP"}]}]


def test_build_template_fits_blue_green_seeds_in_bazel_rbe_pool() -> None:
    refresh = _load_module("refresh", "refresh.py")
    tpl = refresh.build_template(_DIGEST_A)
    assert tpl["metadata"] == {
        "atespace": "bazel-rbe",
        "name": "bazel-rbe-aaaaaaaaaaaa",
    }
    assert tpl["workerSelector"] == {"matchLabels": {"workload": "bazel-rbe"}}
    (container,) = tpl["containers"]
    assert container["image"] == f"ghcr.io/jomcgi-org/homelab/bazel-seed@{_DIGEST_A}"
    env = {e["name"]: e["value"] for e in container["env"]}
    assert env["ATE_FORK_ALLOW_LOOPBACK"] == "1"
    assert int(env["ATE_FORK_ROOT_OVERLAY_BYTES"]) >= 1024**3
    for name in env:
        assert not any(
            k in name.upper() for k in ("TOKEN", "SECRET", "KEY", "PASSWORD")
        )

    fc = tpl["forkConfig"]
    assert fc["mode"] == "FORK_MODE_SEED_AND_FORK"
    assert fc["singleUse"] is True
    assert fc["egress"] == "FORK_EGRESS_GATEWAY"
    assert (
        tpl["snapshotConfig"]["goldenSnapshotConfig"]["mode"]
        == "GOLDEN_SNAPSHOT_MODE_DISABLED"
    )

    pool_docs = [
        d
        for d in yaml.safe_load_all((_HERE.parent / "bazel-rbe-pool.yaml").read_text())
        if d
    ]
    pool = _one(pool_docs, "WorkerPool", "bazel-rbe")
    limits = pool["spec"]["template"]["resources"]["limits"]
    pool_cpu_m = int(limits["cpu"]) * 1000
    pool_mem_b = int(limits["memory"].removesuffix("Gi")) * 1024**3
    seed_cpu_m = fc["seedResources"]["limits"]["cpuMillicores"]
    seed_mem_b = fc["seedResources"]["limits"]["memoryBytes"]
    child_mem_b = tpl["resources"]["limits"]["memoryBytes"]
    # Two seeds fit simultaneously during blue/green rollover.
    assert 2 * seed_cpu_m <= pool_cpu_m
    assert 2 * seed_mem_b <= pool_mem_b
    # One active seed + one active child fit comfortably in memory.
    assert seed_mem_b + child_mem_b <= pool_mem_b


def test_read_ghcr_basic_auth_parses_dockerconfigjson(tmp_path: Path) -> None:
    refresh = _load_module("refresh", "refresh.py")
    cfg = tmp_path / ".dockerconfigjson"
    token = base64.b64encode(b"user:pass").decode("ascii")
    cfg.write_text(json.dumps({"auths": {"ghcr.io": {"auth": token}}}))
    assert refresh.read_ghcr_basic_auth(cfg) == f"Basic {token}"
    assert refresh.read_ghcr_basic_auth(tmp_path / "missing") is None


def test_refresh_noop_when_digest_unchanged_and_seed_running(monkeypatch) -> None:
    refresh = _load_module("refresh", "refresh.py")
    monkeypatch.setattr(refresh, "resolve_image_digest", lambda: _DIGEST_A)
    calls: list[tuple[str, ...]] = []

    def fake_ate(*args: str):
        calls.append(args)
        if args[:2] == ("get", "atespace"):
            return SimpleNamespace(returncode=0, stdout="{}", stderr="")
        if args[:2] == ("get", "actor-templates"):
            out = json.dumps(
                {
                    "actorTemplates": [
                        {"metadata": {"name": "bazel-rbe-aaaaaaaaaaaa", "uid": "u-a"}}
                    ]
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        if args[:2] == ("get", "workers"):
            out = json.dumps(
                {
                    "workers": [
                        {
                            "workerPool": "bazel-rbe",
                            "status": {
                                "state": "WORKER_STATE_ACTIVE",
                                "seeds": [
                                    {
                                        "seedActor": {"atespace": "bazel-rbe"},
                                        "templateUid": "u-a",
                                        "state": "ACTOR_STATE_RUNNING",
                                    }
                                ],
                            },
                        }
                    ]
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        raise AssertionError(f"unexpected call: {args}")

    monkeypatch.setattr(refresh, "ate", fake_ate)
    assert refresh.main() == 0
    assert not any(c[0] in ("create", "delete") for c in calls)


def test_refresh_blue_green_creates_new_seed_then_retires_old(
    tmp_path: Path, monkeypatch
) -> None:
    refresh = _load_module("refresh", "refresh.py")
    monkeypatch.setattr(refresh, "WORK_DIR", tmp_path)
    monkeypatch.setattr(refresh, "POLL", 0.01)
    monkeypatch.setattr(refresh, "resolve_image_digest", lambda: _DIGEST_B)

    created = False
    deleted: list[str] = []

    def fake_ate(*args: str):
        nonlocal created
        if args[:2] == ("get", "atespace"):
            return SimpleNamespace(returncode=0, stdout="{}", stderr="")
        if args[:2] == ("get", "actor-templates"):
            out = json.dumps(
                {
                    "actorTemplates": [
                        {"metadata": {"name": "bazel-rbe-aaaaaaaaaaaa", "uid": "u-a"}}
                    ]
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        if args[:2] == ("create", "actor-template"):
            created = True
            return SimpleNamespace(returncode=0, stdout="{}", stderr="")
        if args[:2] == ("get", "actor-template"):
            assert created
            out = json.dumps(
                {"metadata": {"name": "bazel-rbe-bbbbbbbbbbbb", "uid": "u-b"}}
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        if args[:2] == ("get", "workers"):
            seeds = [
                {
                    "seedActor": {"atespace": "bazel-rbe"},
                    "templateUid": "u-a",
                    "state": "ACTOR_STATE_RUNNING",
                }
            ]
            if created:
                seeds.append(
                    {
                        "seedActor": {"atespace": "bazel-rbe"},
                        "templateUid": "u-b",
                        "state": "ACTOR_STATE_RUNNING",
                    }
                )
            out = json.dumps(
                {
                    "workers": [
                        {
                            "workerPool": "bazel-rbe",
                            "status": {"state": "WORKER_STATE_ACTIVE", "seeds": seeds},
                        }
                    ]
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        if args[:2] == ("delete", "actor-template"):
            deleted.append(args[2])
            return SimpleNamespace(returncode=0, stdout="", stderr="")
        raise AssertionError(f"unexpected call: {args}")

    monkeypatch.setattr(refresh, "ate", fake_ate)
    assert refresh.main() == 0
    assert created is True
    assert deleted == ["bazel-rbe-aaaaaaaaaaaa"]


def test_refresh_skips_cleanly_before_initial_image_push(monkeypatch) -> None:
    refresh = _load_module("refresh", "refresh.py")
    monkeypatch.setattr(refresh, "REQUIRE_IMAGE", False)

    def missing():
        raise refresh.ImageNotPublished("404")

    monkeypatch.setattr(refresh, "resolve_image_digest", missing)
    assert refresh.main() == 0


def test_seed_entrypoint_validates_requests_and_blocks_bad_inputs() -> None:
    ep = _load_module("seed_entrypoint", "seed_entrypoint.py")
    req = ep.validate_run_request(
        {
            "command": "test",
            "targets": [
                "//projects/home-cluster/platform/nativelink/resources:nativelink_test"
            ],
            "git_ref": "a1b2c3d4e5f6",
        }
    )
    assert req["command"] == "test"
    assert req["single_use"] is True
    assert req["remote_executor"] == "grpc://nativelink.nativelink.svc:50051"

    with pytest.raises(ValueError, match="disallowed bazel command"):
        ep.validate_run_request({"command": "run"})

    with pytest.raises(ValueError, match="invalid git_ref"):
        ep.validate_run_request({"git_ref": "--upload-pack=evil"})

    with pytest.raises(ValueError, match="invalid git_ref"):
        ep.validate_run_request({"git_ref": "main..HEAD"})

    with pytest.raises(ValueError, match="invalid target label"):
        ep.validate_run_request({"targets": [";rm -rf /"]})


def test_seed_entrypoint_execute_run_reports_jvm_reuse(monkeypatch) -> None:
    ep = _load_module("seed_entrypoint", "seed_entrypoint.py")
    seen_cmds: list[list[str]] = []

    def fake_run(cmd, **kwargs):
        seen_cmds.append(cmd)
        if cmd[-2:] == ["info", "server_pid"]:
            return SimpleNamespace(returncode=0, stdout="42\n", stderr="")
        return SimpleNamespace(returncode=0, stdout="PASSED", stderr="")

    monkeypatch.setattr(ep.subprocess, "run", fake_run)
    req = ep.validate_run_request(
        {
            "command": "test",
            "targets": [
                "//projects/home-cluster/platform/nativelink/resources:nativelink_test"
            ],
        }
    )
    res = ep.execute_run(req, seed_pid=42, seed_meta={"revision": "deadbeef"})
    assert res["ok"] is True
    assert res["jvm_reused"] is True
    assert res["seed_server_pid"] == 42
    assert res["child_server_pid"] == 42
    assert res["seed_commit"] == "deadbeef"
    assert "--config=nativelink" in seen_cmds[1]
    assert "--remote_executor=grpc://nativelink.nativelink.svc:50051" in seen_cmds[1]
