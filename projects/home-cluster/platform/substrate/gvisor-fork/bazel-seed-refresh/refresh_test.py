"""Unit tests for the bazel-seed-refresh CronJob, refresher, and seed entrypoint."""

from __future__ import annotations

import base64
import http.server
import importlib.util
import json
import os
import re
import subprocess
import threading
import urllib.error
import urllib.request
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
    assert "fork-78f4530f5f4b" in volumes["cli"]["image"]["reference"]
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
    assert env["NODE_EXTRA_CA_CERTS"] == "/etc/substrate/ca/egress-mitm.crt"
    for name in env:
        assert not any(
            k in name.upper() for k in ("TOKEN", "SECRET", "KEY", "PASSWORD")
        )
    assert container["volumeMounts"] == [
        {"name": "egress-mitm-ca", "mountPath": "/etc/substrate/ca"}
    ]
    assert tpl["volumes"] == [
        {
            "name": "egress-mitm-ca",
            "systemInfo": {
                "dataSources": [
                    {
                        "trustBundle": {
                            "names": ["egress-mitm.ate.dev"],
                            "path": "egress-mitm.crt",
                        }
                    }
                ]
            },
        }
    ]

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
    child_cpu_m = tpl["resources"]["limits"]["cpuMillicores"]
    child_mem_b = tpl["resources"]["limits"]["memoryBytes"]
    # Two seeds + one active child fit simultaneously during blue/green rollover.
    assert 2 * seed_cpu_m + child_cpu_m <= pool_cpu_m
    assert 2 * seed_mem_b + child_mem_b <= pool_mem_b
    # One active seed + two concurrent forked children fit in CPU and memory.
    assert seed_cpu_m + 2 * child_cpu_m <= pool_cpu_m
    assert seed_mem_b + 2 * child_mem_b <= pool_mem_b
    assert pool["spec"]["replicas"] == 2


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
        if args[:2] == ("get", "access-policy"):
            out = json.dumps(
                {
                    "metadata": {"uid": "p-1", "version": "1"},
                    "bindings": [
                        {
                            "role": "editor",
                            "members": [refresh.BRIDGE_EDITOR],
                        }
                    ],
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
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
        if args[:2] == ("get", "access-policy"):
            return SimpleNamespace(
                returncode=1,
                stdout="",
                stderr='atespace "bazel-rbe" has no access policy',
            )
        if args[:2] == ("create", "access-policy"):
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


def test_refresh_prunes_excess_stale_templates_before_warming_new_seed(
    tmp_path: Path, monkeypatch
) -> None:
    refresh = _load_module("refresh", "refresh.py")
    monkeypatch.setattr(refresh, "WORK_DIR", tmp_path)
    monkeypatch.setattr(refresh, "POLL", 0.01)
    monkeypatch.setattr(refresh, "resolve_image_digest", lambda: _DIGEST_B)

    events: list[tuple[str, str]] = []
    alive_stale = {
        "bazel-rbe-111111111111": "u-1",
        "bazel-rbe-222222222222": "u-2",
        "bazel-rbe-333333333333": "u-3",
    }
    created = False

    def fake_ate(*args: str):
        nonlocal created
        if args[:2] == ("get", "atespace"):
            return SimpleNamespace(returncode=0, stdout="{}", stderr="")
        if args[:2] == ("get", "access-policy"):
            out = json.dumps(
                {
                    "metadata": {"uid": "p-1", "version": "1"},
                    "bindings": [
                        {"role": "editor", "members": [refresh.BRIDGE_EDITOR]}
                    ],
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        if args[:2] == ("get", "actor-templates"):
            out = json.dumps(
                {
                    "actorTemplates": [
                        {"metadata": {"name": name, "uid": uid}}
                        for name, uid in alive_stale.items()
                    ]
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        if args[:2] == ("delete", "actor-template"):
            name = args[2]
            events.append(("delete", name))
            alive_stale.pop(name, None)
            return SimpleNamespace(returncode=0, stdout="", stderr="")
        if args[:2] == ("create", "actor-template"):
            # Excess templates must be deleted before creating the new seed so
            # workers have capacity for blue/green rollover.
            assert len(alive_stale) <= 1
            created = True
            events.append(("create", "bazel-rbe-bbbbbbbbbbbb"))
            return SimpleNamespace(returncode=0, stdout="{}", stderr="")
        if args[:2] == ("get", "actor-template"):
            assert created
            out = json.dumps(
                {"metadata": {"name": "bazel-rbe-bbbbbbbbbbbb", "uid": "u-b"}}
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        if args[:2] == ("get", "workers"):
            # u-1 and u-2 run on both workers, u-3 is stuck unscheduled.
            w1_seeds = [
                {
                    "seedActor": {"atespace": "bazel-rbe"},
                    "templateUid": uid,
                    "state": "ACTOR_STATE_RUNNING",
                }
                for name, uid in alive_stale.items()
                if uid in ("u-1", "u-2")
            ]
            w2_seeds = [
                {
                    "seedActor": {"atespace": "bazel-rbe"},
                    "templateUid": uid,
                    "state": "ACTOR_STATE_RUNNING",
                }
                for name, uid in alive_stale.items()
                if uid == "u-2"
            ]
            if created and len(alive_stale) <= 1:
                seed_b = {
                    "seedActor": {"atespace": "bazel-rbe"},
                    "templateUid": "u-b",
                    "state": "ACTOR_STATE_RUNNING",
                }
                w1_seeds.append(seed_b)
                w2_seeds.append(seed_b)
            out = json.dumps(
                {
                    "workers": [
                        {
                            "workerPool": "bazel-rbe",
                            "status": {
                                "state": "WORKER_STATE_ACTIVE",
                                "seeds": w1_seeds,
                            },
                        },
                        {
                            "workerPool": "bazel-rbe",
                            "status": {
                                "state": "WORKER_STATE_ACTIVE",
                                "seeds": w2_seeds,
                            },
                        },
                    ]
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        raise AssertionError(f"unexpected call: {args}")

    monkeypatch.setattr(refresh, "ate", fake_ate)
    assert refresh.main() == 0
    # u-2 was running on both workers so it stayed as the single blue/green
    # fallback; u-1 (partial) and u-3 (unscheduled) were pruned BEFORE create.
    assert events == [
        ("delete", "bazel-rbe-111111111111"),
        ("delete", "bazel-rbe-333333333333"),
        ("create", "bazel-rbe-bbbbbbbbbbbb"),
        ("delete", "bazel-rbe-222222222222"),
    ]


def test_refresh_retires_stale_templates_when_desired_already_running(
    monkeypatch,
) -> None:
    refresh = _load_module("refresh", "refresh.py")
    monkeypatch.setattr(refresh, "resolve_image_digest", lambda: _DIGEST_A)
    deleted: list[str] = []

    def fake_ate(*args: str):
        if args[:2] == ("get", "atespace"):
            return SimpleNamespace(returncode=0, stdout="{}", stderr="")
        if args[:2] == ("get", "access-policy"):
            out = json.dumps(
                {
                    "metadata": {"uid": "p-1", "version": "1"},
                    "bindings": [
                        {"role": "editor", "members": [refresh.BRIDGE_EDITOR]}
                    ],
                }
            )
            return SimpleNamespace(returncode=0, stdout=out, stderr="")
        if args[:2] == ("get", "actor-templates"):
            out = json.dumps(
                {
                    "actorTemplates": [
                        {"metadata": {"name": "bazel-rbe-aaaaaaaaaaaa", "uid": "u-a"}},
                        {"metadata": {"name": "bazel-rbe-111111111111", "uid": "u-1"}},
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
        if args[:2] == ("delete", "actor-template"):
            deleted.append(args[2])
            return SimpleNamespace(returncode=0, stdout="", stderr="")
        raise AssertionError(f"unexpected call: {args}")

    monkeypatch.setattr(refresh, "ate", fake_ate)
    assert refresh.main() == 0
    assert deleted == ["bazel-rbe-111111111111"]


def test_seed_is_running_requires_every_active_worker_in_pool(monkeypatch) -> None:
    refresh = _load_module("refresh", "refresh.py")
    seed_b = {
        "seedActor": {"atespace": "bazel-rbe"},
        "templateUid": "u-b",
        "state": "ACTOR_STATE_RUNNING",
    }
    workers_state = [
        {
            "workerPool": "bazel-rbe",
            "status": {"state": "WORKER_STATE_ACTIVE", "seeds": [seed_b]},
        },
        {
            "workerPool": "bazel-rbe",
            "status": {"state": "WORKER_STATE_ACTIVE", "seeds": []},
        },
    ]
    monkeypatch.setattr(refresh, "pool_workers", lambda: workers_state)
    assert refresh.seed_is_running("u-b") is False

    workers_state[1]["status"]["seeds"] = [seed_b]
    assert refresh.seed_is_running("u-b") is True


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


def test_policy_with_editor_is_additive_and_idempotent() -> None:
    refresh = _load_module("refresh", "refresh.py")
    created, changed = refresh.policy_with_editor(None, refresh.BRIDGE_EDITOR)
    assert changed is True
    assert created == {
        "bindings": [{"role": "editor", "members": [refresh.BRIDGE_EDITOR]}]
    }

    existing = {
        "metadata": {"uid": "pol-1", "version": "3"},
        "bindings": [
            {"role": "owner", "members": ["user:owner-a"]},
            {"role": "editor", "members": ["user:other-editor"]},
        ],
    }
    updated, changed = refresh.policy_with_editor(existing, refresh.BRIDGE_EDITOR)
    assert changed is True
    assert updated["metadata"] == {"uid": "pol-1", "version": "3"}
    assert updated["bindings"] == [
        {"role": "owner", "members": ["user:owner-a"]},
        {
            "role": "editor",
            "members": ["user:other-editor", refresh.BRIDGE_EDITOR],
        },
    ]

    same, changed = refresh.policy_with_editor(updated, refresh.BRIDGE_EDITOR)
    assert changed is False
    assert same == updated


def test_seed_entrypoint_combines_egress_mitm_ca_bundle(tmp_path: Path) -> None:
    ep = _load_module("seed_entrypoint", "seed_entrypoint.py")
    sys_ca = tmp_path / "sys.crt"
    egress_ca = tmp_path / "egress.crt"
    out_ca = tmp_path / "combined.crt"
    sys_ca.write_text("SYS-CERT\n")
    egress_ca.write_text("MITM-CERT\n")

    env = ep.tls_env(sys_ca, egress_ca, out_ca)
    assert env["SSL_CERT_FILE"] == str(out_ca)
    assert env["GIT_SSL_CAINFO"] == str(out_ca)
    assert env["NODE_EXTRA_CA_CERTS"] == str(egress_ca)
    assert out_ca.read_text() == "SYS-CERT\n\nMITM-CERT\n"


def test_seed_entrypoint_validates_jit_request() -> None:
    ep = _load_module("seed_entrypoint", "seed_entrypoint.py")
    valid_jit = base64.b64encode(json.dumps({".runner": "{}"}).encode()).decode()
    req = ep.validate_jit_request(
        {
            "jit_config": valid_jit,
            "runner_name": "gh-bazel-1",
            "nativelink_endpoint": "grpc://nativelink.nativelink.svc:50051",
            "work_dir": "/tmp/runner-work",
        }
    )
    assert req["jit_config"] == valid_jit
    assert req["runner_name"] == "gh-bazel-1"

    with pytest.raises(ValueError, match="non-empty"):
        ep.validate_jit_request({})
    with pytest.raises(ValueError, match="base64-encoded JSON"):
        ep.validate_jit_request({"jit_config": "not-base64!!!"})
    with pytest.raises(ValueError, match="under /tmp/"):
        ep.validate_jit_request({"jit_config": valid_jit, "work_dir": "/etc/evil"})
    with pytest.raises(ValueError, match="invalid runner_name"):
        ep.validate_jit_request({"jit_config": valid_jit, "runner_name": "../bad"})


def test_seed_entrypoint_run_jit_starts_once_and_exits_on_completion(
    tmp_path: Path, monkeypatch
) -> None:
    ep = _load_module("seed_entrypoint", "seed_entrypoint.py")
    runner_dir = tmp_path / "runner"
    runner_bin = runner_dir / "bin" / "Runner.Listener"
    runner_bin.parent.mkdir(parents=True)
    runner_bin.write_text("#!/bin/sh\n")

    monkeypatch.setattr(ep, "RUNNER_DIR", runner_dir)
    monkeypatch.setattr(ep, "RUNNER_BIN", runner_bin)
    monkeypatch.setattr(ep, "EGRESS_MITM_CA", tmp_path / "missing-mitm.crt")

    release = threading.Event()
    exited: list[int] = []
    exit_done = threading.Event()
    spawned: dict[str, object] = {}

    class FakeProc:
        pid = 777

        def wait(self) -> int:
            release.wait(timeout=5)
            return 0

    def fake_popen(cmd, **kwargs):
        spawned["cmd"] = cmd
        spawned["cwd"] = kwargs.get("cwd")
        spawned["env"] = kwargs.get("env")
        return FakeProc()

    def fake_exit(code: int) -> None:
        exited.append(code)
        exit_done.set()

    monkeypatch.setattr(ep.subprocess, "Popen", fake_popen)

    handler = ep.make_handler(
        seed_pid=42,
        seed_meta={"revision": "deadbeef"},
        warm_ms=1234.5,
        exit_fn=fake_exit,
    )
    server = http.server.HTTPServer(("127.0.0.1", 0), handler)
    port = server.server_address[1]
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        jit = base64.b64encode(json.dumps({".runner": "{}"}).encode()).decode()
        body = json.dumps(
            {
                "jit_config": jit,
                "runner_name": "gh-bazel-42",
                "work_dir": str(tmp_path / "work").replace(str(tmp_path), "/tmp"),
            }
        ).encode()
        req = urllib.request.Request(
            f"http://127.0.0.1:{port}/run-jit",
            data=body,
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        with urllib.request.urlopen(req, timeout=5) as resp:
            assert resp.status == 202
            data = json.loads(resp.read().decode())
        assert data["ok"] is True
        assert data["runner_pid"] == 777
        assert data["seed_server_pid"] == 42
        assert spawned["cmd"] == [str(runner_bin), "run", "--jitconfig", jit]
        assert spawned["cwd"] == str(runner_dir)
        assert spawned["env"]["RUNNER_ALLOW_RUNASROOT"] == "1"
        assert spawned["env"]["BAZEL_SEED_SERVER_PID"] == "42"
        assert spawned["env"]["BAZEL_WARM_WORKSPACE"] == "/ws"

        # Second call on the same single-use actor must fail with 409.
        with pytest.raises(urllib.error.HTTPError) as exc_info:
            urllib.request.urlopen(req, timeout=5)
        assert exc_info.value.code == 409

        release.set()
        assert exit_done.wait(timeout=5)
        assert exited == [0]
    finally:
        server.shutdown()
        server.server_close()
